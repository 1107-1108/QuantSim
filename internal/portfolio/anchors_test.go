package portfolio

import (
	"reflect"
	"testing"
	"time"

	"FinanceSimulator/datasource"
)

// 本文件是「真实历史公司行为」回归锚点:用公开历史事实(除息日、拆股比例、
// 拆股前后价格量级)冻结记账内核的端到端行为,防止重构悄悄改变语义。
//
// 与 corporate_test.go 的分工:那里验证机制在任意输入下的通用正确性,
// 这里锁定真实历史事件必须复现的具体数字(全字段断言:数量、每股成本、
// 成本基础守恒、现金守恒、FIFO 元数据保持、账本条目类型与字段)。

// splitAnchor 描述一次拆股锚点的全部输入与期望结果。
type splitAnchor struct {
	symbol        string
	actionType    datasource.CorporateActionType
	splitDate     time.Time // 除息日
	buyQty        float64   // 拆股前持仓数量
	buyPrice      float64   // 拆股前每股价格量级
	ratio         float64
	wantQty       float64 // 拆股后数量
	wantCostShare float64 // 拆股后每股成本
}

// assertSplitAnchorSemantics 校验拆股锚点的完整语义:
// 数量与每股成本按比例重写、成本基础与现金严格守恒、FIFO 元数据保持、
// 恰好产生一条 SPLIT_ADJUSTMENT 且不产生 REALIZED_PNL、原账户不被改动。
func assertSplitAnchorSemantics(t *testing.T, anchor splitAnchor) {
	t.Helper()

	// Arrange:除息日前 30 天按拆股前价格建仓(零佣金)。
	const initialCash = 100_000.0
	buyTime := anchor.splitDate.AddDate(0, 0, -30)
	account, err := NewAccount(initialCash)
	if err != nil {
		t.Fatalf("NewAccount: %v", err)
	}
	holding, buyEntries, err := ApplyFill(account, Fill{
		Seq: 1, Symbol: anchor.symbol, Side: SideBuy,
		Qty: anchor.buyQty, Price: anchor.buyPrice, Time: buyTime,
	})
	if err != nil {
		t.Fatalf("build position: %v", err)
	}
	wantCostBasis := anchor.buyQty * anchor.buyPrice
	wantCash := initialCash - wantCostBasis
	before := snapshotAccount(holding)

	// Act
	next, entries, err := ApplyCorporateAction(holding, datasource.CorporateAction{
		Symbol:     anchor.symbol,
		Type:       anchor.actionType,
		SplitRatio: anchor.ratio,
		Date:       anchor.splitDate,
	})

	// Assert:成本基础与现金严格守恒(所选数值均为可精确表示的二进制浮点数,用 ==)。
	if err != nil {
		t.Fatalf("ApplyCorporateAction: %v", err)
	}
	if got := next.PositionQty(anchor.symbol); got != anchor.wantQty {
		t.Errorf("PositionQty(%s) = %v, want %v", anchor.symbol, got, anchor.wantQty)
	}
	if got := next.CostBasis(anchor.symbol); got != wantCostBasis {
		t.Errorf("CostBasis(%s) = %v, want %v(拆股不得改变成本基础)", anchor.symbol, got, wantCostBasis)
	}
	if got := next.Cash(); got != wantCash {
		t.Errorf("Cash = %v, want %v(拆股不得改变现金)", got, wantCash)
	}

	// Assert:每个 lot 的数量与每股成本按比例重写,FIFO 元数据原样保留。
	lots := next.positions[anchor.symbol]
	if len(lots) != 1 {
		t.Fatalf("len(lots) = %d, want 1", len(lots))
	}
	if lot := lots[0]; lot.Qty != anchor.wantQty || lot.CostPerShare != anchor.wantCostShare {
		t.Errorf("split lot = %+v, want Qty %v and CostPerShare %v", lot, anchor.wantQty, anchor.wantCostShare)
	} else if lot.OpenSeq != 1 || !lot.OpenTime.Equal(buyTime) {
		t.Errorf("split changed FIFO metadata of lot: %+v", lot)
	}

	// Assert:恰好一条 SPLIT_ADJUSTMENT 条目,绝不产生 REALIZED_PNL。
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1(no REALIZED_PNL on split)", len(entries))
	}
	entry := entries[0]
	if entry.Type != EntrySplitAdjustment {
		t.Errorf("entry.Type = %v, want SPLIT_ADJUSTMENT(no REALIZED_PNL on split)", entry.Type)
	}
	if entry.Symbol != anchor.symbol || entry.Qty != anchor.wantQty || entry.Amount != anchor.ratio || !entry.Time.Equal(anchor.splitDate) {
		t.Errorf("split entry = %+v, want symbol %s qty %v amount %v time %v",
			entry, anchor.symbol, anchor.wantQty, anchor.ratio, anchor.splitDate)
	}
	if entry.CashAfter != wantCash {
		t.Errorf("entry.CashAfter = %v, want %v", entry.CashAfter, wantCash)
	}

	// Assert:不可变性与守恒恒等式。
	if !reflect.DeepEqual(before, holding) {
		t.Error("split changed the input account, violating immutability")
	}
	if err := VerifyConservation(initialCash, next, append(buyEntries, entries...)); err != nil {
		t.Errorf("conservation broken after split: %v", err)
	}
}

// TestSplitAnchorAAPL20200831FourForOne 锚定 Apple 2020-08-31 的 4:1 拆股
// (公开历史事实:除权日 2020-08-31,1 拆 4。用例价格 400/100 为便于口算的合成取整,
// 非当日真实价格量级——真实为拆前约 $500、拆后约 $125)。
func TestSplitAnchorAAPL20200831FourForOne(t *testing.T) {
	assertSplitAnchorSemantics(t, splitAnchor{
		symbol:        "AAPL",
		actionType:    datasource.ActionSplit,
		splitDate:     time.Date(2020, 8, 31, 0, 0, 0, 0, time.UTC),
		buyQty:        10,
		buyPrice:      400,
		ratio:         4,
		wantQty:       40,
		wantCostShare: 100,
	})
}

// TestSplitAnchorTSLA20220825ThreeForOne 锚定 Tesla 2022-08-25 的 3:1 拆股
// (公开历史事实:TSLA 除息日 2022-08-25,1 拆 3;拆股前股价约 $900,拆股后约 $300)。
func TestSplitAnchorTSLA20220825ThreeForOne(t *testing.T) {
	assertSplitAnchorSemantics(t, splitAnchor{
		symbol:        "TSLA",
		actionType:    datasource.ActionSplit,
		splitDate:     time.Date(2022, 8, 25, 0, 0, 0, 0, time.UTC),
		buyQty:        5,
		buyPrice:      900,
		ratio:         3,
		wantQty:       15,
		wantCostShare: 300,
	})
}

// TestReverseSplitAnchorPreservesFractionalSharesAndCostBasis 锚定合成反向拆股:
// 3 股按 0.5 比例并股为 1.5 股——碎股保留是设计语义(不强制现金结算),
// 每股成本翻倍、总成本基础 30 严格不变。
func TestReverseSplitAnchorPreservesFractionalSharesAndCostBasis(t *testing.T) {
	assertSplitAnchorSemantics(t, splitAnchor{
		symbol:        "SYNTH",
		actionType:    datasource.ActionReverseSplit,
		splitDate:     time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC),
		buyQty:        3,
		buyPrice:      10,
		ratio:         0.5,
		wantQty:       1.5,
		wantCostShare: 20,
	})
}

// TestDividendAnchorAAPL20230512Quarterly24Cents 锚定 Apple 季度现金分红
// $0.24/股(公开历史事实:AAPL 自 2023 年 5 月起季度分红上调至 $0.24/股,
// 此处除息日取 2023-05-12):除息日持有 100 股 → 现金 +$24.00,持仓不变。
func TestDividendAnchorAAPL20230512Quarterly24Cents(t *testing.T) {
	// Arrange:除息日前持有 100 股,建仓成本 150/股,剩余现金 5000。
	const initialCash = 20_000.0
	buyTime := time.Date(2023, 5, 1, 0, 0, 0, 0, time.UTC)
	exDate := time.Date(2023, 5, 12, 0, 0, 0, 0, time.UTC)
	account, err := NewAccount(initialCash)
	if err != nil {
		t.Fatalf("NewAccount: %v", err)
	}
	holding, buyEntries, err := ApplyFill(account, Fill{
		Seq: 1, Symbol: "AAPL", Side: SideBuy, Qty: 100, Price: 150, Time: buyTime,
	})
	if err != nil {
		t.Fatalf("build position: %v", err)
	}
	before := snapshotAccount(holding)

	// Act
	next, entries, err := ApplyCorporateAction(holding, datasource.CorporateAction{
		Symbol:       "AAPL",
		Type:         datasource.ActionDividend,
		Date:         exDate,
		CashPerShare: 0.24,
	})

	// Assert:现金增加 100 × $0.24 ≈ $24.00。
	// 0.24 不能被二进制浮点精确表示,100×0.24 的舍入结果约为 24.000000000000004,
	// 因此现金与条目金额用 almostEqual 而非 == 断言。
	if err != nil {
		t.Fatalf("ApplyCorporateAction: %v", err)
	}
	if want := 5_000 + 100*0.24; !almostEqual(next.Cash(), want) {
		t.Errorf("Cash = %v, want %v(持仓 100 股 × $0.24)", next.Cash(), want)
	}

	// Assert:持仓数量与成本基础完全不受分红影响。
	if got := next.PositionQty("AAPL"); got != 100 {
		t.Errorf("PositionQty = %v, want 100(分红不得改变持仓)", got)
	}
	if got := next.CostBasis("AAPL"); got != 15_000 {
		t.Errorf("CostBasis = %v, want 15000(分红不得改变成本基础)", got)
	}
	if !reflect.DeepEqual(next.OpenLots("AAPL"), holding.OpenLots("AAPL")) {
		t.Error("dividend changed open lots, want position untouched")
	}

	// Assert:恰好一条 DIVIDEND 条目,金额与除息日正确。
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	entry := entries[0]
	if entry.Type != EntryDividend || entry.Symbol != "AAPL" || entry.Qty != 100 || !entry.Time.Equal(exDate) {
		t.Errorf("dividend entry = %+v, want DIVIDEND AAPL qty 100 at %v", entry, exDate)
	}
	if !almostEqual(entry.Amount, 0.24) {
		t.Errorf("entry.Amount = %v, want 0.24", entry.Amount)
	}
	if !almostEqual(entry.CashAfter, next.Cash()) {
		t.Errorf("entry.CashAfter = %v, want %v(事件后现金)", entry.CashAfter, next.Cash())
	}

	// Assert:不可变性与守恒恒等式。
	if !reflect.DeepEqual(before, holding) {
		t.Error("dividend changed the input account, violating immutability")
	}
	if err := VerifyConservation(initialCash, next, append(buyEntries, entries...)); err != nil {
		t.Errorf("conservation broken after dividend: %v", err)
	}
}
