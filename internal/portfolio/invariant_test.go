package portfolio

import (
	"fmt"
	"math/rand"
	"reflect"
	"testing"
	"time"

	"FinanceSimulator/datasource"
)

// 本文件是随机序列 property test:对确定性种子生成的混合操作序列,
// 每一步校验「输入账户不被改动」(不可变性)与「测试侧持仓模型与真实状态一致」,
// 序列结束校验账本守恒恒等式。
//
// 与 ledger_test.go 既有随机测试的分工:那里是单标的、固定 100 步、
// 逐步守恒;这里是多标的(AAA/BBB)、200 步、多种子表驱动、含每步
// 持仓模型交叉校验,并在序列结尾做整体验守恒。

const (
	invariantSteps       = 200
	invariantInitialCash = 1_000_000.0
)

var (
	invariantSymbols     = []string{"AAA", "BBB"}
	invariantSplitRatios = []float64{0.2, 0.5, 2, 3, 4}
	invariantBaseTime    = time.Date(2024, 1, 2, 9, 30, 0, 0, time.UTC)
)

// invariantOp 一个可复现的随机操作:description 用于失败定位,apply 执行状态转换。
type invariantOp struct {
	kind        string // buy / sell / split / dividend
	symbol      string
	qty         float64 // buy/sell 的数量
	ratio       float64 // split 的比例
	description string
	apply       func(Account) (Account, []LedgerEntry, error)
}

// TestRandomOperationSequencesPreserveConservationAndImmutability 用三组确定性种子
// 各驱动 200 步随机混合操作,校验不可变性、持仓模型一致性与账本守恒。
func TestRandomOperationSequencesPreserveConservationAndImmutability(t *testing.T) {
	for _, seed := range []int64{42, 7, 2024} {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			runInvariantSequence(t, seed)
		})
	}
}

func runInvariantSequence(t *testing.T, seed int64) {
	t.Helper()
	random := rand.New(rand.NewSource(seed))

	account, err := NewAccount(invariantInitialCash)
	if err != nil {
		t.Fatalf("NewAccount: %v", err)
	}
	// 测试侧预期持仓模型:只依据操作输入推导,不读账户内部状态。
	expectedQty := map[string]float64{invariantSymbols[0]: 0, invariantSymbols[1]: 0}
	var entries []LedgerEntry
	var fillSeq uint64

	for step := 0; step < invariantSteps; step++ {
		source := account
		before := snapshotAccount(source)
		symbol := invariantSymbols[random.Intn(len(invariantSymbols))]
		eventTime := invariantBaseTime.Add(time.Duration(step) * time.Hour)

		fillSeq++
		op := generateInvariantOp(random, symbol, source.Cash(), source.PositionQty(symbol), fillSeq, eventTime)

		next, newEntries, err := op.apply(source)
		if err != nil {
			t.Fatalf("step %d %s: unexpected error: %v", step, op.description, err)
		}

		// 不变量 1(每步):不可变性——状态转换后传入的原账户必须逐位不变。
		if !reflect.DeepEqual(before, source) {
			t.Fatalf("step %d %s: source account mutated by state transition", step, op.description)
		}

		// 不变量 2(每步):预期持仓模型与真实状态一致。
		updateExpectedQty(expectedQty, op)
		if got, want := next.PositionQty(op.symbol), expectedQty[op.symbol]; !almostEqual(got, want) {
			t.Fatalf("step %d %s: PositionQty(%s) = %v, expected model says %v",
				step, op.description, op.symbol, got, want)
		}

		account = next
		entries = append(entries, newEntries...)
	}

	// 不变量 3(序列结束):现金 + 持仓成本基础 = 初始现金 + 累计分红 + 累计已实现盈亏。
	if err := VerifyConservation(invariantInitialCash, account, entries); err != nil {
		t.Fatalf("conservation broken after %d steps (seed %d): %v", invariantSteps, seed, err)
	}
}

// generateInvariantOp 生成一个保证可应用的操作:
// 买入总价不超现金(零佣金),卖出数量不超当前持仓(禁止超卖),
// 拆股与分红对零持仓是合法的 no-op。
func generateInvariantOp(random *rand.Rand, symbol string, cash, held float64, seq uint64, eventTime time.Time) invariantOp {
	switch pickInvariantOpKind(random, cash, held) {
	case "buy":
		maxPrice := int(cash)
		if maxPrice > 500 {
			maxPrice = 500
		}
		price := float64(1 + random.Intn(maxPrice))
		maxQty := int(cash / price)
		if maxQty > 100 {
			maxQty = 100
		}
		qty := float64(1 + random.Intn(maxQty))
		fill := Fill{Seq: seq, Symbol: symbol, Side: SideBuy, Qty: qty, Price: price, Time: eventTime}
		return invariantOp{
			kind:        "buy",
			symbol:      symbol,
			qty:         qty,
			description: fmt.Sprintf("BUY %s qty=%v price=%v seq=%d", symbol, qty, price, seq),
			apply: func(account Account) (Account, []LedgerEntry, error) {
				return ApplyFill(account, fill)
			},
		}
	case "sell":
		qty := held * (float64(1+random.Intn(100)) / 100)
		price := float64(1 + random.Intn(500))
		fill := Fill{Seq: seq, Symbol: symbol, Side: SideSell, Qty: qty, Price: price, Time: eventTime}
		return invariantOp{
			kind:        "sell",
			symbol:      symbol,
			qty:         qty,
			description: fmt.Sprintf("SELL %s qty=%v price=%v seq=%d", symbol, qty, price, seq),
			apply: func(account Account) (Account, []LedgerEntry, error) {
				return ApplyFill(account, fill)
			},
		}
	case "split":
		ratio := invariantSplitRatios[random.Intn(len(invariantSplitRatios))]
		actionType := datasource.ActionSplit
		if ratio < 1 {
			actionType = datasource.ActionReverseSplit
		}
		action := datasource.CorporateAction{Symbol: symbol, Type: actionType, SplitRatio: ratio, Date: eventTime}
		return invariantOp{
			kind:        "split",
			symbol:      symbol,
			ratio:       ratio,
			description: fmt.Sprintf("SPLIT %s ratio=%v", symbol, ratio),
			apply: func(account Account) (Account, []LedgerEntry, error) {
				return ApplyCorporateAction(account, action)
			},
		}
	default: // dividend:每股 0.01~5.00,零持仓时按设计为 no-op(无条目、状态不变)
		amount := float64(1+random.Intn(500)) / 100
		action := datasource.CorporateAction{Symbol: symbol, Type: datasource.ActionDividend, CashPerShare: amount, Date: eventTime}
		return invariantOp{
			kind:        "dividend",
			symbol:      symbol,
			description: fmt.Sprintf("DIVIDEND %s cashPerShare=%v", symbol, amount),
			apply: func(account Account) (Account, []LedgerEntry, error) {
				return ApplyCorporateAction(account, action)
			},
		}
	}
}

// pickInvariantOpKind 按权重随机选操作类型,并跳过当前不可应用的类型
// (现金不足 1 时不可买、零持仓时不可卖);split/dividend 永远可应用,因此必然终止。
func pickInvariantOpKind(random *rand.Rand, cash, held float64) string {
	pool := []string{"buy", "buy", "sell", "sell", "split", "dividend"}
	for {
		switch kind := pool[random.Intn(len(pool))]; {
		case kind == "buy" && cash < 1:
		case kind == "sell" && held <= 0:
		default:
			return kind
		}
	}
}

// updateExpectedQty 按操作语义推进测试侧持仓模型(分红不影响持仓)。
func updateExpectedQty(expectedQty map[string]float64, op invariantOp) {
	switch op.kind {
	case "buy":
		expectedQty[op.symbol] += op.qty
	case "sell":
		expectedQty[op.symbol] -= op.qty
	case "split":
		expectedQty[op.symbol] *= op.ratio
	}
}
