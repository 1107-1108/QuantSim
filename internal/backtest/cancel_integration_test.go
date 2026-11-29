//go:build integration

package backtest

// 取消传播集成测试：验证 context 取消能从策略回调及时传导到 Run 返回，
// 且回测确实中途停止而不是跑完全部行情。
// 默认 go test 不编译本文件，需显式 go test -tags=integration ./backtest/ 才运行。

import (
	"context"
	"errors"
	"testing"
	"time"

	"FinanceSimulator/datasource"
	"FinanceSimulator/matcher"
	"FinanceSimulator/portfolio"
)

const (
	cancelTestTotalBars  = 100
	cancelTestCancelAt   = 5
	cancelTestMaxElapsed = 5 * time.Second
)

// 取消传播：Go 回调策略（不启 Python）跑 100 根单标的 bar，策略在第 5 根
// 取消传入的 ctx。Run 必须返回 context.Canceled，且返回前处理的净值点数
// 少于全部 bar 天数，证明确实中途停止而非跑完。
func TestIntegrationRunStopsWhenStrategyCancelsContext(t *testing.T) {
	bars := makeCancelTestBars()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	processed := 0
	onBar := func(ctx context.Context, _ SymbolBar, _ portfolio.Account) ([]matcher.Order, error) {
		processed++
		if processed == cancelTestCancelAt {
			cancel()
		}
		return nil, nil
	}

	start := time.Now()
	result, err := Run(ctx, newCancelTestAccount(t), bars, onBar)
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
	// 单标的一根 bar 对应一个净值点：策略调用次数即返回前已处理的净值点数。
	if processed != cancelTestCancelAt {
		t.Errorf("processed %d bars, want exactly %d (cancel at bar %d)", processed, cancelTestCancelAt, cancelTestCancelAt)
	}
	if processed >= len(bars) {
		t.Errorf("processed %d bars, want < %d total bars (run must stop midway)", processed, len(bars))
	}
	if len(result.Equity) != 0 || len(result.Fills) != 0 {
		t.Errorf("cancelled run returned partial results: equity=%d fills=%d, want none", len(result.Equity), len(result.Fills))
	}
	if elapsed >= cancelTestMaxElapsed {
		t.Errorf("Run took %v to observe cancellation, want < %v", elapsed, cancelTestMaxElapsed)
	}
}

// 预先取消：ctx 先取消再调 Run，必须立即返回取消类错误且不调策略。
func TestIntegrationRunWithPreCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	called := false
	onBar := func(context.Context, SymbolBar, portfolio.Account) ([]matcher.Order, error) {
		called = true
		return nil, nil
	}

	start := time.Now()
	_, err := Run(ctx, newCancelTestAccount(t), makeCancelTestBars(), onBar)
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
	if called {
		t.Error("strategy was called with a pre-cancelled context")
	}
	if elapsed >= cancelTestMaxElapsed {
		t.Errorf("Run took %v with a pre-cancelled context, want < %v", elapsed, cancelTestMaxElapsed)
	}
}

func makeCancelTestBars() []SymbolBar {
	base := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	bars := make([]SymbolBar, 0, cancelTestTotalBars)
	for i := range cancelTestTotalBars {
		bars = append(bars, SymbolBar{Symbol: "AAPL", Bar: datasource.Bar{
			Time: base.Add(time.Duration(i) * 24 * time.Hour),
			Open: 100, High: 101, Low: 99, Close: 100, Volume: 1000,
		}})
	}
	return bars
}

func newCancelTestAccount(t *testing.T) portfolio.Account {
	t.Helper()
	account, err := portfolio.NewAccount(100000)
	if err != nil {
		t.Fatal(err)
	}
	return account
}
