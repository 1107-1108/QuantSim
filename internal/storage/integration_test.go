//go:build integration

// 链路级集成测试：跨 Parquet 读写、SQLite 元数据存储与数据质量检查的真实读写往返。
// 默认 go test ./... 不编译本文件；使用 go test -tags=integration ./storage/ 运行。
package storage

import (
	"FinanceSimulator/datasource"
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/parquet-go/parquet-go"
)

// TestIntegrationParquetRoundtrip 验证两只标的 × 两种周期的 Bar 序列（含 PriceBasis 标记）
// 经 ParquetWrite 落盘后由 ParquetRead 读回，逐字段相等，且 record 级别的
// symbol 与周期配对关系不变。ParquetWrite 固定写入当前目录的 data.parquet，
// 因此用 t.Chdir 把测试隔离进临时目录。
func TestIntegrationParquetRoundtrip(t *testing.T) {
	t.Chdir(t.TempDir())

	base := time.Date(2024, 3, 4, 14, 30, 0, 0, time.UTC)
	aaplDaily := []datasource.Bar{
		{Time: base, Open: 170.1, High: 172.4, Low: 169.8, Close: 171.5, Volume: 52_000_000, AdjClose: 171.5, PriceBasis: datasource.PriceAsTraded},
		{Time: base.AddDate(0, 0, 1), Open: 171.6, High: 173.0, Low: 170.9, Close: 172.6, Volume: 48_000_000, AdjClose: 172.6, PriceBasis: datasource.PriceAsTraded},
	}
	aaplMinute := []datasource.Bar{
		{Time: base, Open: 170.1, High: 170.3, Low: 170.0, Close: 170.2, Volume: 120_000, AdjClose: 170.2, PriceBasis: datasource.PriceSplitAdjusted},
		{Time: base.Add(time.Minute), Open: 170.2, High: 170.5, Low: 170.1, Close: 170.4, Volume: 98_500, AdjClose: 170.4, PriceBasis: datasource.PriceSplitAdjusted},
	}
	msftDaily := []datasource.Bar{
		{Time: base, Open: 410.2, High: 413.8, Low: 409.5, Close: 412.1, Volume: 21_000_000, AdjClose: 412.1, PriceBasis: datasource.PriceAsTraded},
	}
	msftMinute := []datasource.Bar{
		{Time: base, Open: 410.2, High: 410.6, Low: 410.1, Close: 410.5, Volume: 60_000, AdjClose: 410.5, PriceBasis: datasource.PriceSplitAdjusted},
	}

	barsList := [][]datasource.Bar{aaplDaily, aaplMinute, msftDaily, msftMinute}
	timeframes := []datasource.Timeframe{datasource.TF1d, datasource.TF1m, datasource.TF1d, datasource.TF1m}
	symbols := []string{"AAPL", "AAPL", "MSFT", "MSFT"}

	if err := ParquetWrite(barsList, timeframes, symbols); err != nil {
		t.Fatalf("ParquetWrite: %v", err)
	}

	gotBars, err := ParquetRead(barsFile)
	if err != nil {
		t.Fatalf("ParquetRead: %v", err)
	}
	if len(gotBars) != len(barsList) {
		t.Fatalf("ParquetRead returned %d series, want %d", len(gotBars), len(barsList))
	}
	for series := range barsList {
		if len(gotBars[series]) != len(barsList[series]) {
			t.Fatalf("series %d has %d bars, want %d", series, len(gotBars[series]), len(barsList[series]))
		}
		for index := range barsList[series] {
			want, got := barsList[series][index], gotBars[series][index]
			if !want.Time.Equal(got.Time) || want.Open != got.Open || want.High != got.High ||
				want.Low != got.Low || want.Close != got.Close || want.Volume != got.Volume ||
				want.AdjClose != got.AdjClose || want.PriceBasis != got.PriceBasis {
				t.Errorf("series %d bar %d = %+v, want %+v", series, index, got, want)
			}
		}
	}

	records, err := parquet.ReadFile[Record](barsFile)
	if err != nil {
		t.Fatalf("read records: %v", err)
	}
	if len(records) != len(symbols) {
		t.Fatalf("record count = %d, want %d", len(records), len(symbols))
	}
	for index, record := range records {
		if record.Symbol != symbols[index] || record.Tf != timeframes[index] {
			t.Errorf("record %d pairing = (%s, %s), want (%s, %s)",
				index, record.Symbol, record.Tf, symbols[index], timeframes[index])
		}
	}
}

// TestIntegrationParquetAppendKeepsAllBatches 验证追加语义：分两批写入后读回应包含
// 全部记录，且「读-改-写」不丢旧数据——第一批的 record 在第二次写入后原样保留。
func TestIntegrationParquetAppendKeepsAllBatches(t *testing.T) {
	t.Chdir(t.TempDir())

	stamp := time.Date(2024, 3, 4, 14, 30, 0, 0, time.UTC)
	batchOneBars := [][]datasource.Bar{{
		{Time: stamp, Open: 170.1, High: 172.4, Low: 169.8, Close: 171.5, Volume: 52_000_000, PriceBasis: datasource.PriceAsTraded},
	}}
	batchTwoBars := [][]datasource.Bar{
		{{Time: stamp, Open: 410.2, High: 413.8, Low: 409.5, Close: 412.1, Volume: 21_000_000, PriceBasis: datasource.PriceAsTraded}},
		{{Time: stamp, Open: 170.1, High: 170.3, Low: 170.0, Close: 170.2, Volume: 120_000, PriceBasis: datasource.PriceSplitAdjusted}},
	}

	if err := ParquetWrite(batchOneBars, []datasource.Timeframe{datasource.TF1d}, []string{"AAPL"}); err != nil {
		t.Fatalf("ParquetWrite batch one: %v", err)
	}
	if err := ParquetWrite(batchTwoBars, []datasource.Timeframe{datasource.TF1d, datasource.TF1m}, []string{"MSFT", "AAPL"}); err != nil {
		t.Fatalf("ParquetWrite batch two: %v", err)
	}

	wantBars := append(append([][]datasource.Bar{}, batchOneBars...), batchTwoBars...)
	gotBars, err := ParquetRead(barsFile)
	if err != nil {
		t.Fatalf("ParquetRead: %v", err)
	}
	if !reflect.DeepEqual(gotBars, wantBars) {
		t.Errorf("ParquetRead after two batches = %#v, want %#v", gotBars, wantBars)
	}

	records, err := parquet.ReadFile[Record](barsFile)
	if err != nil {
		t.Fatalf("read records: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("record count = %d, want 3", len(records))
	}
	if records[0].Symbol != "AAPL" || records[0].Tf != datasource.TF1d {
		t.Errorf("first record pairing = (%s, %s), want (AAPL, 1d): old batch lost or rewritten", records[0].Symbol, records[0].Tf)
	}
}

// TestIntegrationMetaStoreChain 验证 SQLite 全链路：OpenMetaStore 在临时目录建库并
// 自动执行迁移后，证券资料、交易日历、公司行为与导入记录四类数据的读写往返。
// 子测试按依赖顺序共享同一个库：公司行为依赖证券资料提供的时区。
func TestIntegrationMetaStoreChain(t *testing.T) {
	store, err := OpenMetaStore(filepath.Join(t.TempDir(), "meta", "app.db"))
	if err != nil {
		t.Fatalf("OpenMetaStore: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close MetaStore: %v", err)
		}
	})
	ctx := context.Background()

	t.Run("SymbolsRoundtrip", func(t *testing.T) {
		delistDate := time.Date(2030, 6, 1, 0, 0, 0, 0, time.UTC)
		stock := datasource.SymbolInfo{
			Symbol:     "AAPL",
			Name:       "Apple Inc.",
			Exchange:   "NASDAQ",
			Currency:   "USD",
			AssetType:  datasource.AssetStock,
			ListDate:   time.Date(1980, 12, 12, 0, 0, 0, 0, time.UTC),
			DelistDate: &delistDate,
			Timezone:   "America/New_York",
			LotSize:    1,
			TickSize:   0.01,
			ISIN:       "US0378331005",
		}
		etf := datasource.SymbolInfo{
			Symbol:    "SPY",
			Name:      "SPDR S&P 500 ETF Trust",
			Exchange:  "NYSE Arca",
			Currency:  "USD",
			AssetType: datasource.AssetETF,
			ListDate:  time.Date(1993, 1, 22, 0, 0, 0, 0, time.UTC),
			Timezone:  "America/New_York",
			LotSize:   1,
			TickSize:  0.01,
			ISIN:      "US78462F1030",
		}
		for _, symbol := range []datasource.SymbolInfo{stock, etf} {
			if err := store.UpsertSymbol(ctx, symbol); err != nil {
				t.Fatalf("UpsertSymbol %s: %v", symbol.Symbol, err)
			}
		}
		symbols, err := store.ListSymbols(ctx)
		if err != nil {
			t.Fatalf("ListSymbols: %v", err)
		}
		if !reflect.DeepEqual(symbols, []datasource.SymbolInfo{stock, etf}) {
			t.Errorf("ListSymbols = %#v, want %#v", symbols, []datasource.SymbolInfo{stock, etf})
		}
	})

	t.Run("TradingDaysRange", func(t *testing.T) {
		start := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
		days := make([]datasource.TradingDay, 0, 5)
		for offset := range 5 {
			day := datasource.TradingDay{
				Date:         start.AddDate(0, 0, offset),
				Exchange:     "NASDAQ",
				IsTradingDay: true,
				Sessions: []datasource.TradeSession{{
					Open:  start.AddDate(0, 0, offset).Add(14*time.Hour + 30*time.Minute),
					Close: start.AddDate(0, 0, offset).Add(21 * time.Hour),
				}},
			}
			if offset == 2 {
				day.IsTradingDay = false
				day.Sessions = nil
				day.HolidayName = "Special Holiday"
			}
			days = append(days, day)
		}
		if err := store.UpsertTradingDays(ctx, days); err != nil {
			t.Fatalf("UpsertTradingDays: %v", err)
		}

		// 完整区间往返：包含假日字段在内的全部记录原样读回。
		all, err := store.ListTradingDays(ctx, start, start.AddDate(0, 0, 5))
		if err != nil {
			t.Fatalf("ListTradingDays full range: %v", err)
		}
		if !reflect.DeepEqual(all, days) {
			t.Errorf("ListTradingDays full range = %#v, want %#v", all, days)
		}

		// [from, to) 含起点不含终点：from=第 2 天、to=第 5 天时返回第 2、3、4 天。
		got, err := store.ListTradingDays(ctx, days[1].Date, days[4].Date)
		if err != nil {
			t.Fatalf("ListTradingDays [from, to): %v", err)
		}
		if !reflect.DeepEqual(got, days[1:4]) {
			t.Errorf("ListTradingDays [from, to) = %#v, want %#v（含起点、不含终点）", got, days[1:4])
		}

		// 起点等于终点时是空区间。
		empty, err := store.ListTradingDays(ctx, days[0].Date, days[0].Date)
		if err != nil {
			t.Fatalf("ListTradingDays empty range: %v", err)
		}
		if len(empty) != 0 {
			t.Errorf("ListTradingDays [t, t) = %#v, want empty", empty)
		}
	})

	t.Run("CorporateActionsUpsert", func(t *testing.T) {
		exDate := time.Date(2024, 2, 9, 0, 0, 0, 0, time.UTC)
		dividend := datasource.CorporateAction{
			Symbol: "AAPL", Type: datasource.ActionDividend, Date: exDate, CashPerShare: 0.24,
		}
		if err := store.UpsertCorporateActions(ctx, "manual", []datasource.CorporateAction{dividend}); err != nil {
			t.Fatalf("UpsertCorporateActions first write: %v", err)
		}
		// 同一（标的, 除息日, 类型）写第二次：更新金额与来源，而不是产生重复记录。
		updatedDividend := dividend
		updatedDividend.CashPerShare = 0.25
		if err := store.UpsertCorporateActions(ctx, "yahoo", []datasource.CorporateAction{updatedDividend}); err != nil {
			t.Fatalf("UpsertCorporateActions second write: %v", err)
		}
		// 落在查询区间之外的拆股，用于验证区间过滤。
		split := datasource.CorporateAction{
			Symbol: "AAPL", Type: datasource.ActionSplit,
			Date: time.Date(2024, 6, 10, 0, 0, 0, 0, time.UTC), SplitRatio: 4,
		}
		if err := store.UpsertCorporateActions(ctx, "yahoo", []datasource.CorporateAction{split}); err != nil {
			t.Fatalf("UpsertCorporateActions split: %v", err)
		}

		got, err := store.ListCorporateActions(ctx, "AAPL",
			time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC),
		)
		if err != nil {
			t.Fatalf("ListCorporateActions: %v", err)
		}
		want := []StoredCorporateAction{{CorporateAction: updatedDividend, Source: "yahoo"}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("ListCorporateActions = %#v, want %#v（同一除息日仅一条更新值，区间外拆股被过滤）", got, want)
		}

		// 缩小区间验证 [from, to) 过滤：from 晚于除息日时只剩拆股。
		narrow, err := store.ListCorporateActions(ctx, "AAPL",
			exDate.AddDate(0, 0, 1),
			time.Date(2024, 12, 31, 0, 0, 0, 0, time.UTC),
		)
		if err != nil {
			t.Fatalf("ListCorporateActions narrow range: %v", err)
		}
		if !reflect.DeepEqual(narrow, []StoredCorporateAction{{CorporateAction: split, Source: "yahoo"}}) {
			t.Errorf("ListCorporateActions narrow range = %#v, want only the split", narrow)
		}
	})

	t.Run("ImportRunLifecycle", func(t *testing.T) {
		from := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
		to := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)

		run, err := store.CreateImportRun(ctx, "AAPL", datasource.TF1d, from, to)
		if err != nil {
			t.Fatalf("CreateImportRun: %v", err)
		}
		if run.Status != ImportRunRunning {
			t.Errorf("CreateImportRun status = %q, want %q", run.Status, ImportRunRunning)
		}
		if parsed, err := uuid.Parse(run.ID); err != nil || parsed.String() != run.ID {
			t.Errorf("CreateImportRun ID = %q, want a valid non-empty UUID (%v)", run.ID, err)
		}

		stored, err := store.GetImportRun(ctx, run.ID)
		if err != nil {
			t.Fatalf("GetImportRun running: %v", err)
		}
		if stored.Status != ImportRunRunning || stored.FinishedAt != nil {
			t.Errorf("stored run = %#v, want running without finish time", stored)
		}
		if stored.Symbol != "AAPL" || stored.Timeframe != datasource.TF1d || !stored.From.Equal(from) || !stored.To.Equal(to) {
			t.Errorf("stored run scope = (%s, %s, %v, %v), want (AAPL, 1d, %v, %v)",
				stored.Symbol, stored.Timeframe, stored.From, stored.To, from, to)
		}

		const completedIssues = `[{"severity":"warning","code":"missing_trading_days"}]`
		if err := store.CompleteImportRun(ctx, run.ID, completedIssues); err != nil {
			t.Fatalf("CompleteImportRun: %v", err)
		}
		completed, err := store.GetImportRun(ctx, run.ID)
		if err != nil {
			t.Fatalf("GetImportRun completed: %v", err)
		}
		if completed.Status != ImportRunCompleted || completed.IssuesJSON != completedIssues ||
			completed.FinishedAt == nil || completed.ErrorMessage != "" {
			t.Errorf("completed run = %#v, want completed with issues JSON, finish time, no error", completed)
		}

		failed, err := store.CreateImportRun(ctx, "MSFT", datasource.TF1m, from, to)
		if err != nil {
			t.Fatalf("CreateImportRun for failure path: %v", err)
		}
		const failureMessage = "source returned 429"
		const failedIssues = `[{"severity":"error","code":"invalid_ohlc"}]`
		if err := store.FailImportRun(ctx, failed.ID, failureMessage, failedIssues); err != nil {
			t.Fatalf("FailImportRun: %v", err)
		}
		storedFailed, err := store.GetImportRun(ctx, failed.ID)
		if err != nil {
			t.Fatalf("GetImportRun failed: %v", err)
		}
		if storedFailed.Status != ImportRunFailed || storedFailed.ErrorMessage != failureMessage ||
			storedFailed.IssuesJSON != failedIssues || storedFailed.FinishedAt == nil {
			t.Errorf("failed run = %#v, want failed with error message, issues JSON, finish time", storedFailed)
		}
	})
}

// TestIntegrationQualityChainAcrossStores 跨 Parquet 与 SQLite 的质检链路：
// 行情写入 Parquet 后读回、交易日历与拆股记录写入 SQLite 后读回，
// ValidateMarketData 必须报出连续开市日缺口与拆股比例偏离两类问题，严重级别正确。
func TestIntegrationQualityChainAcrossStores(t *testing.T) {
	t.Chdir(t.TempDir())
	store := openTestMetaStore(t)
	ctx := context.Background()

	const symbol = "AAPL"
	if err := store.UpsertSymbol(ctx, datasource.SymbolInfo{Symbol: symbol, Timezone: "America/New_York"}); err != nil {
		t.Fatalf("UpsertSymbol: %v", err)
	}

	start := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	calendar := make([]datasource.TradingDay, 0, 14)
	for offset := range 14 {
		calendar = append(calendar, datasource.TradingDay{
			Date:         start.AddDate(0, 0, offset),
			Exchange:     "NASDAQ",
			IsTradingDay: true,
		})
	}
	if err := store.UpsertTradingDays(ctx, calendar); err != nil {
		t.Fatalf("UpsertTradingDays: %v", err)
	}

	splitDate := start.AddDate(0, 0, 13)
	split := datasource.CorporateAction{
		Symbol: symbol, Type: datasource.ActionSplit, Date: splitDate, SplitRatio: 2,
	}
	if err := store.UpsertCorporateActions(ctx, "manual", []datasource.CorporateAction{split}); err != nil {
		t.Fatalf("UpsertCorporateActions: %v", err)
	}

	// 只有首尾两天有行情：中间 12 个开市日连续缺失，超过 5 天阈值；
	// 拆股日收盘 40 对前收盘 100，实际比例 0.4 相对预期 0.5 偏离 20%，超过 15% 阈值。
	bars := []datasource.Bar{
		{Time: start, Open: 100, High: 101, Low: 99, Close: 100, Volume: 1_000_000, PriceBasis: datasource.PriceAsTraded},
		{Time: splitDate, Open: 40, High: 41, Low: 39, Close: 40, Volume: 5_000_000, PriceBasis: datasource.PriceAsTraded},
	}
	if err := ParquetWrite([][]datasource.Bar{bars}, []datasource.Timeframe{datasource.TF1d}, []string{symbol}); err != nil {
		t.Fatalf("ParquetWrite: %v", err)
	}

	readBars, err := ParquetRead(barsFile)
	if err != nil {
		t.Fatalf("ParquetRead: %v", err)
	}
	if len(readBars) != 1 || len(readBars[0]) != len(bars) {
		t.Fatalf("ParquetRead = %#v, want one series of %d bars", readBars, len(bars))
	}
	storedCalendar, err := store.ListTradingDays(ctx, start, splitDate.AddDate(0, 0, 1))
	if err != nil {
		t.Fatalf("ListTradingDays: %v", err)
	}
	if len(storedCalendar) != len(calendar) {
		t.Fatalf("ListTradingDays returned %d days, want %d", len(storedCalendar), len(calendar))
	}
	storedActions, err := store.ListCorporateActions(ctx, symbol, start, splitDate.AddDate(0, 0, 1))
	if err != nil {
		t.Fatalf("ListCorporateActions: %v", err)
	}
	if len(storedActions) != 1 {
		t.Fatalf("ListCorporateActions returned %d actions, want 1", len(storedActions))
	}

	actions := make([]datasource.CorporateAction, 0, len(storedActions))
	for _, stored := range storedActions {
		actions = append(actions, stored.CorporateAction)
	}
	issues := ValidateMarketData(readBars[0], actions, storedCalendar)

	if !containsQualityIssue(issues, QualityIssueMissingTradingDays, QualitySeverityWarning) {
		t.Errorf("issues = %#v, want a missing trading days warning", issues)
	}
	if !containsQualityIssue(issues, QualityIssueSplitPriceMismatch, QualitySeverityWarning) {
		t.Errorf("issues = %#v, want a split price mismatch warning", issues)
	}
	if len(issues) != 2 {
		t.Errorf("issues = %#v, want exactly the two expected warnings", issues)
	}
}
