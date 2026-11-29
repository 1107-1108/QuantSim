//go:build integration

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"FinanceSimulator/backtest"
	"FinanceSimulator/datasource"
	"FinanceSimulator/matcher"
	"FinanceSimulator/portfolio"
	"FinanceSimulator/worker"
)

// L4 端到端 golden 测试:Yahoo 响应 fixture → collectBacktestData(价格还原/拆股/区间过滤)
// → backtest.RunPython(真实 Python worker 子进程)→ 断言手工推算的最终结果。
// 全链路正确性锚点:期望值均为手工推算且为 float64 可精确表示的整数,逐值精确断言。
// 行情 bar 时间均为当日 14:30:00 UTC;Yahoo 响应为拆股调整价口径。

var (
	e2eDay1 = time.Date(2024, 1, 2, 14, 30, 0, 0, time.UTC)
	e2eDay2 = time.Date(2024, 1, 3, 14, 30, 0, 0, time.UTC)
	e2eDay3 = time.Date(2024, 1, 4, 14, 30, 0, 0, time.UTC)
	e2eDay4 = time.Date(2024, 1, 5, 14, 30, 0, 0, time.UTC)
	e2eDay5 = time.Date(2024, 1, 8, 14, 30, 0, 0, time.UTC)
	// 拆股除权日 2024-01-05:取美东当日 08:00(= 13:00 UTC),使事件日期落在 2024-01-05。
	e2eSplitTime = time.Date(2024, 1, 5, 13, 0, 0, 0, time.UTC)
)

const e2eInitialCash = 1000000.0

// 首个 symbol=="AAPL" 的 bar 提交两笔买单,之后永远不再下单。
const e2eGoldenStrategy = `
class Strategy:
    def __init__(self):
        self.submitted = False

    def on_bar(self, bar):
        if not self.submitted and bar["symbol"] == "AAPL":
            self.submitted = True
            return [
                {"symbol": "AAPL", "side": "BUY", "type": "MARKET", "qty": 100},
                {"symbol": "MSFT", "side": "BUY", "type": "MARKET", "qty": 1000},
            ]
        return []
`

// 首根 bar 提交一笔超出持仓的卖单,之后不再下单。
const e2eOversellStrategy = `
class Strategy:
    def __init__(self):
        self.submitted = False

    def on_bar(self, bar):
        if not self.submitted:
            self.submitted = True
            return [{"symbol": "AAPL", "side": "SELL", "type": "MARKET", "qty": 50}]
        return []
`

// e2eYahooFixture 按 main_test.go 的 fixture 构造方式生成单标的 Yahoo 日线响应(拆股调整价口径)。
// events 是拼进 result 对象的额外 JSON 片段(如拆股事件),可为空串。
func e2eYahooFixture(t *testing.T, symbol, timezone string, days []time.Time, ohlc [][4]float64, events string) datasource.YahooResponse {
	t.Helper()
	if len(days) == 0 || len(days) != len(ohlc) {
		t.Fatalf("invalid fixture: %d days for %d ohlc rows", len(days), len(ohlc))
	}
	timestamps := make([]int64, len(days))
	opens := make([]float64, len(days))
	highs := make([]float64, len(days))
	lows := make([]float64, len(days))
	closes := make([]float64, len(days))
	volumes := make([]int64, len(days))
	for i, day := range days {
		timestamps[i] = day.Unix()
		opens[i], highs[i], lows[i], closes[i] = ohlc[i][0], ohlc[i][1], ohlc[i][2], ohlc[i][3]
		volumes[i] = 100
	}
	marshal := func(value any) string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal fixture field: %v", err)
		}
		return string(data)
	}
	meta := fmt.Sprintf(`"symbol":%q`, symbol)
	if timezone != "" {
		meta += fmt.Sprintf(`,"exchangeTimezoneName":%q`, timezone)
	}
	payload := fmt.Sprintf(`{"chart":{"result":[{"meta":{%s},"timestamp":%s,`+
		`"indicators":{"quote":[{"open":%s,"high":%s,"low":%s,"close":%s,"volume":%s}]}%s}]}}`,
		meta, marshal(timestamps), marshal(opens), marshal(highs), marshal(lows), marshal(closes), marshal(volumes), events)
	return mustYahooResponse(t, payload)
}

// e2ePythonWorker 在 t.TempDir() 里复制仓库 python-worker 的 main.py/communication.py,
// 写入测试策略 strategy.py,并返回指向该临时 worker 的 Session。
func e2ePythonWorker(t *testing.T, strategy string) *worker.Session {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the end-to-end integration test")
	}
	// go test 的工作目录是包目录(internal/),仓库根为其上一级。
	workerSourceDir, err := filepath.Abs("../python-worker")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"main.py", "communication.py"} {
		code, err := os.ReadFile(filepath.Join(workerSourceDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), code, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "strategy.py"), []byte(strategy), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PYTHONDONTWRITEBYTECODE", "1")
	return &worker.Session{
		PythonPath: python,
		ScriptPath: filepath.Join(dir, "main.py"),
	}
}

// e2eVariantBars 构造变体用例共用的单标的数据集:AAPL 3 根日线(o=c=100/110/120),无拆股。
func e2eVariantBars(t *testing.T) ([]backtest.SymbolBar, []datasource.CorporateAction) {
	t.Helper()
	response := e2eYahooFixture(t, "AAPL", "",
		[]time.Time{e2eDay1, e2eDay2, e2eDay3},
		[][4]float64{{100, 100, 100, 100}, {110, 110, 110, 110}, {120, 120, 120, 120}},
		"")
	start := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	end := time.Date(2024, 1, 9, 0, 0, 0, 0, time.UTC)
	bars, splits, err := collectBacktestData([]datasource.YahooResponse{response}, start, end)
	if err != nil {
		t.Fatalf("collectBacktestData: %v", err)
	}
	return bars, splits
}

func TestBacktestEndToEndGolden(t *testing.T) {
	// Arrange:AAPL(2024-01-05 起 2:1 拆股,Day1-3 为拆前调整价)+ MSFT(无拆股),各 5 根日线。
	days := []time.Time{e2eDay1, e2eDay2, e2eDay3, e2eDay4, e2eDay5}
	aapl := e2eYahooFixture(t, "AAPL", "America/New_York", days,
		[][4]float64{
			{50, 51, 49, 50},
			{55, 56, 54, 55},
			{60, 61, 59, 60},
			{62, 63, 61, 62},
			{64, 65, 63, 64},
		},
		fmt.Sprintf(`,"events":{"splits":{"%[1]d":{"date":%[1]d,"numerator":2,"denominator":1}}}`, e2eSplitTime.Unix()))
	msft := e2eYahooFixture(t, "MSFT", "", days,
		[][4]float64{
			{200, 201, 199, 200},
			{210, 211, 209, 210},
			{220, 221, 219, 220},
			{220, 221, 219, 220},
			{230, 231, 229, 230},
		},
		"")

	start := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	end := time.Date(2024, 1, 9, 0, 0, 0, 0, time.UTC)
	bars, splits, err := collectBacktestData([]datasource.YahooResponse{aapl, msft}, start, end)
	if err != nil {
		t.Fatalf("collectBacktestData: %v", err)
	}
	if len(bars) != 10 {
		t.Fatalf("collectBacktestData returned %d bars, want 10", len(bars))
	}
	if len(splits) != 1 || splits[0].Symbol != "AAPL" || splits[0].SplitRatio != 2 {
		t.Fatalf("collectBacktestData returned splits %+v, want one AAPL 2:1 split", splits)
	}

	account, err := portfolio.NewAccount(e2eInitialCash)
	if err != nil {
		t.Fatal(err)
	}
	session := e2ePythonWorker(t, e2eGoldenStrategy)

	// Act
	result, err := backtest.RunPython(t.Context(), account, bars, session, splits...)
	if err != nil {
		t.Fatalf("RunPython: %v", err)
	}

	// Assert:Day1 信号 T+1 在 Day2 开盘成交;110 = 55×2,证明跨拆股价格还原正确。
	if len(result.Fills) != 2 {
		t.Fatalf("len(Fills) = %d, want 2: %+v", len(result.Fills), result.Fills)
	}
	aaplFill := result.Fills[0]
	if aaplFill.Symbol != "AAPL" || aaplFill.Side != portfolio.SideBuy ||
		aaplFill.Qty != 100 || aaplFill.Price != 110 || !aaplFill.Time.Equal(e2eDay2) {
		t.Errorf("fills[0] = %+v, want AAPL BUY qty 100 price 110 at %v", aaplFill, e2eDay2)
	}
	msftFill := result.Fills[1]
	if msftFill.Symbol != "MSFT" || msftFill.Side != portfolio.SideBuy ||
		msftFill.Qty != 1000 || msftFill.Price != 210 || !msftFill.Time.Equal(e2eDay2) {
		t.Errorf("fills[1] = %+v, want MSFT BUY qty 1000 price 210 at %v", msftFill, e2eDay2)
	}

	// 现金:1,000,000 - 100×110 - 1000×210 = 779,000。
	if got := result.Account.Cash(); got != 779000 {
		t.Errorf("Account.Cash() = %v, want 779000", got)
	}

	// 净值序列:5 个点,逐点精确相等。
	wantEquity := []backtest.EquityPoint{
		{Time: e2eDay1, Value: 1000000},
		{Time: e2eDay2, Value: 1000000},
		{Time: e2eDay3, Value: 1011000},
		{Time: e2eDay4, Value: 1011400},
		// 779,000 + 200×64 + 1000×230 = 1,021,800(Day4 1,011,400 + AAPL 62→64 的 +400 + MSFT 220→230 的 +10,000)。
		{Time: e2eDay5, Value: 1021800},
	}
	if len(result.Equity) != len(wantEquity) {
		t.Fatalf("len(Equity) = %d, want %d: %+v", len(result.Equity), len(wantEquity), result.Equity)
	}
	for i, want := range wantEquity {
		if got := result.Equity[i]; !got.Time.Equal(want.Time) || got.Value != want.Value {
			t.Errorf("Equity[%d] = %+v, want %+v", i, got, want)
		}
	}

	// 拆股 1 变 2、成本减半:AAPL 200 股 @55;MSFT 1000 股 @210。
	if got := result.Account.PositionQty("AAPL"); got != 200 {
		t.Errorf("PositionQty(AAPL) = %v, want 200", got)
	}
	if got := result.Account.AvgCost("AAPL"); got != 55 {
		t.Errorf("AvgCost(AAPL) = %v, want 55", got)
	}
	if got := result.Account.PositionQty("MSFT"); got != 1000 {
		t.Errorf("PositionQty(MSFT) = %v, want 1000", got)
	}
	if got := result.Account.AvgCost("MSFT"); got != 210 {
		t.Errorf("AvgCost(MSFT) = %v, want 210", got)
	}

	if len(result.RejectedOrders) != 0 {
		t.Errorf("RejectedOrders = %+v, want none", result.RejectedOrders)
	}
	if len(result.UnfilledOrders) != 0 {
		t.Errorf("UnfilledOrders = %+v, want none", result.UnfilledOrders)
	}

	if err := portfolio.VerifyConservation(e2eInitialCash, result.Account, result.Ledger); err != nil {
		t.Errorf("VerifyConservation: %v", err)
	}
}

func TestBacktestEndToEndOversellRejected(t *testing.T) {
	// Arrange
	bars, splits := e2eVariantBars(t)
	account, err := portfolio.NewAccount(e2eInitialCash)
	if err != nil {
		t.Fatal(err)
	}
	session := e2ePythonWorker(t, e2eOversellStrategy)

	// Act
	result, err := backtest.RunPython(t.Context(), account, bars, session, splits...)
	if err != nil {
		t.Fatalf("RunPython: %v", err)
	}

	// Assert:空仓卖出在 Day2 撮合时被拒,账户不受影响。
	if len(result.Fills) != 0 {
		t.Errorf("Fills = %+v, want none", result.Fills)
	}
	if len(result.RejectedOrders) != 1 {
		t.Fatalf("len(RejectedOrders) = %d, want 1: %+v", len(result.RejectedOrders), result.RejectedOrders)
	}
	rejection := result.RejectedOrders[0]
	if rejection.Order.Symbol != "AAPL" || rejection.Order.Side != portfolio.SideSell ||
		rejection.Order.Type != matcher.MarketOrder || rejection.Order.Qty != 50 ||
		!rejection.Time.Equal(e2eDay2) {
		t.Errorf("RejectedOrders[0] = %+v, want SELL AAPL MARKET qty 50 rejected at %v", rejection, e2eDay2)
	}
	if !errors.Is(rejection.Reason, portfolio.ErrOversell) {
		t.Errorf("RejectedOrders[0].Reason = %v, want ErrOversell", rejection.Reason)
	}
	if got := result.Account.Cash(); got != e2eInitialCash {
		t.Errorf("Account.Cash() = %v, want %v", got, e2eInitialCash)
	}
	if len(result.UnfilledOrders) != 0 {
		t.Errorf("UnfilledOrders = %+v, want none", result.UnfilledOrders)
	}
}

func TestBacktestEndToEndOrderLeftUnfilled(t *testing.T) {
	// Arrange:只在 ts==Day3 的 bar 上下单,订单等不到 Day4 行情,回测结束时仍未成交。
	strategy := fmt.Sprintf(`
class Strategy:
    def on_bar(self, bar):
        if bar["ts"] == %d:
            return [{"symbol": "AAPL", "side": "BUY", "type": "MARKET", "qty": 10}]
        return []
`, e2eDay3.UnixMilli())
	bars, splits := e2eVariantBars(t)
	account, err := portfolio.NewAccount(e2eInitialCash)
	if err != nil {
		t.Fatal(err)
	}
	session := e2ePythonWorker(t, strategy)

	// Act
	result, err := backtest.RunPython(t.Context(), account, bars, session, splits...)
	if err != nil {
		t.Fatalf("RunPython: %v", err)
	}

	// Assert
	if len(result.Fills) != 0 {
		t.Errorf("Fills = %+v, want none", result.Fills)
	}
	if len(result.UnfilledOrders) != 1 {
		t.Fatalf("len(UnfilledOrders) = %d, want 1: %+v", len(result.UnfilledOrders), result.UnfilledOrders)
	}
	order := result.UnfilledOrders[0]
	if order.Symbol != "AAPL" || order.Side != portfolio.SideBuy ||
		order.Type != matcher.MarketOrder || order.Qty != 10 {
		t.Errorf("UnfilledOrders[0] = %+v, want BUY AAPL MARKET qty 10", order)
	}
	if got := result.Account.Cash(); got != e2eInitialCash {
		t.Errorf("Account.Cash() = %v, want %v", got, e2eInitialCash)
	}
	if len(result.RejectedOrders) != 0 {
		t.Errorf("RejectedOrders = %+v, want none", result.RejectedOrders)
	}
}

func TestBacktestEndToEndNoBarsInRange(t *testing.T) {
	// Arrange:fixture 的 bar 全在 2020 年,回测区间在 2024 年。
	days2020 := []time.Time{
		time.Date(2020, 1, 2, 14, 30, 0, 0, time.UTC),
		time.Date(2020, 1, 3, 14, 30, 0, 0, time.UTC),
		time.Date(2020, 1, 6, 14, 30, 0, 0, time.UTC),
	}
	response := e2eYahooFixture(t, "AAPL", "", days2020,
		[][4]float64{{100, 100, 100, 100}, {110, 110, 110, 110}, {120, 120, 120, 120}},
		"")
	start := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	end := time.Date(2024, 1, 9, 0, 0, 0, 0, time.UTC)

	// Act
	bars, splits, err := collectBacktestData([]datasource.YahooResponse{response}, start, end)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "在指定回测区间没有行情") {
		t.Fatalf("collectBacktestData error = %v, want it to contain %q", err, "在指定回测区间没有行情")
	}
	if bars != nil || splits != nil {
		t.Errorf("bars, splits = %+v, %+v, want nil, nil on error", bars, splits)
	}
}

// MSFT 缺 Day3 行情（缺口）:Day2 的 MSFT 订单必须等到 MSFT 的下一根 bar(Day4)才成交,
// 成交时间在 Day4 而非 Day3 即缺口等待语义证据。AAPL 行情完整用于对照时间轴。
func TestBacktestEndToEndOrderWaitsAcrossDataGap(t *testing.T) {
	// Arrange:AAPL Day1-4(o=c=100/110/120/130);MSFT Day1/2/4(o=c=200/210/230,Day3 缺口)。
	strategy := fmt.Sprintf(`
class Strategy:
    def __init__(self):
        self.submitted = False

    def on_bar(self, bar):
        if not self.submitted and bar["symbol"] == "MSFT" and bar["ts"] == %d:
            self.submitted = True
            return [{"symbol": "MSFT", "side": "BUY", "type": "MARKET", "qty": 10}]
        return []
`, e2eDay2.UnixMilli())
	aapl := e2eYahooFixture(t, "AAPL", "",
		[]time.Time{e2eDay1, e2eDay2, e2eDay3, e2eDay4},
		[][4]float64{{100, 100, 100, 100}, {110, 110, 110, 110}, {120, 120, 120, 120}, {130, 130, 130, 130}},
		"")
	msft := e2eYahooFixture(t, "MSFT", "",
		[]time.Time{e2eDay1, e2eDay2, e2eDay4},
		[][4]float64{{200, 200, 200, 200}, {210, 210, 210, 210}, {230, 230, 230, 230}},
		"")

	start := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	end := time.Date(2024, 1, 9, 0, 0, 0, 0, time.UTC)
	bars, splits, err := collectBacktestData([]datasource.YahooResponse{aapl, msft}, start, end)
	if err != nil {
		t.Fatalf("collectBacktestData: %v", err)
	}
	if len(bars) != 7 {
		t.Fatalf("collectBacktestData returned %d bars, want 7 (AAPL 4 + MSFT 3)", len(bars))
	}

	account, err := portfolio.NewAccount(e2eInitialCash)
	if err != nil {
		t.Fatal(err)
	}
	session := e2ePythonWorker(t, strategy)

	// Act
	result, err := backtest.RunPython(t.Context(), account, bars, session, splits...)
	if err != nil {
		t.Fatalf("RunPython: %v", err)
	}

	// Assert:订单在 Day2 提交,跨缺口在 Day4 开盘 230 成交。
	if len(result.Fills) != 1 {
		t.Fatalf("len(Fills) = %d, want 1: %+v", len(result.Fills), result.Fills)
	}
	fill := result.Fills[0]
	if fill.Symbol != "MSFT" || fill.Side != portfolio.SideBuy ||
		fill.Qty != 10 || fill.Price != 230 || !fill.Time.Equal(e2eDay4) {
		t.Errorf("Fills[0] = %+v, want MSFT BUY qty 10 price 230 at %v", fill, e2eDay4)
	}

	// 现金:1,000,000 - 10×230 = 997,700。
	if got := result.Account.Cash(); got != 997700 {
		t.Errorf("Account.Cash() = %v, want 997700", got)
	}

	// 净值序列 4 个点全为 1e6(Day4 = 997,700 + 10×230)。
	wantEquity := []backtest.EquityPoint{
		{Time: e2eDay1, Value: 1000000},
		{Time: e2eDay2, Value: 1000000},
		{Time: e2eDay3, Value: 1000000},
		{Time: e2eDay4, Value: 1000000},
	}
	if len(result.Equity) != len(wantEquity) {
		t.Fatalf("len(Equity) = %d, want %d: %+v", len(result.Equity), len(wantEquity), result.Equity)
	}
	for i, want := range wantEquity {
		if got := result.Equity[i]; !got.Time.Equal(want.Time) || got.Value != want.Value {
			t.Errorf("Equity[%d] = %+v, want %+v", i, got, want)
		}
	}

	if len(result.RejectedOrders) != 0 {
		t.Errorf("RejectedOrders = %+v, want none", result.RejectedOrders)
	}
	if len(result.UnfilledOrders) != 0 {
		t.Errorf("UnfilledOrders = %+v, want none", result.UnfilledOrders)
	}
}
