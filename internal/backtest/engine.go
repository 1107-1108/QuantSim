package backtest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"FinanceSimulator/datasource"
	"FinanceSimulator/matcher"
	"FinanceSimulator/portfolio"
)

// Next Bar Open Execution

// SymbolBar 将一根行情与其所属标的绑定。
type SymbolBar struct {
	Symbol string
	Bar    datasource.Bar
}

// StrategyFunc 根据一根已收盘的行情和本时间点全部成交后的共享账户返回订单。
// 策略可为任意参与回测的标的下单。新订单最早在订单所属标的下一根 bar 成交。
type StrategyFunc func(context.Context, SymbolBar, portfolio.Account) ([]matcher.Order, error)

// EquityPoint 记录一个行情时间点收盘时的组合净值。
type EquityPoint struct {
	Time  time.Time
	Value float64
}

// OrderRejection 记录撮合时因资金或持仓不足而被拒绝的订单。
type OrderRejection struct {
	Order  matcher.Order
	Time   time.Time
	Reason error
}

// Result 包含最终账户、成交、账本和组合净值。
type Result struct {
	Account        portfolio.Account
	Fills          []portfolio.Fill        // 成交记录，包括成交价、数量和时间。
	Ledger         []portfolio.LedgerEntry // 记账明细，包括成交后的现金和已实现盈亏。
	Equity         []EquityPoint
	RejectedOrders []OrderRejection
	UnfilledOrders []matcher.Order // 回测结束时仍在等待所属标的下一根行情的订单。
}

// Run 用同一个账户按时间推进多标的回测，撮合零费用市价单。
// 行情按时间非递减排列，同一标的在同一时间点最多一根 bar，价格采用成交时原价。
// 同时可撮合的订单按提交顺序处理，策略按同一时间点的行情输入顺序调用。
// 初始持仓需要在第一个时间点有收盘价。之后无新行情的持仓沿用上一次收盘价。
// corporateActions 是回测区间内且尚未计入初始账户的公司行为事件，Date 表示生效时间。
// 拆股会换算持仓、挂单和缓存价格；现金分红在除息日只增加账户现金。
func Run(ctx context.Context, account portfolio.Account, bars []SymbolBar, onBar StrategyFunc, corporateActions ...datasource.CorporateAction) (Result, error) {
	// 开始前先看调用方是否已经取消，避免做无用功。
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	// 没有策略就没法回测，直接报错。
	if onBar == nil {
		return Result{}, fmt.Errorf("backtest requires a strategy")
	}
	result := Result{Account: account}
	// 没有行情时返回只有初始账户的空结果，不算错误。
	if len(bars) == 0 {
		return result, nil
	}

	// lastFillSeq 记录已经用到的最大成交序号，之后每笔成交在它基础上加一。
	var lastFillSeq uint64
	for _, symbol := range account.PositionSymbols() {
		for _, lot := range account.OpenLots(symbol) {
			// 初始持仓的建仓时间不能晚于第一根行情，否则输入自相矛盾。
			if lot.OpenTime.After(bars[0].Bar.Time) {
				return Result{}, fmt.Errorf("initial %s position was opened after the first bar", symbol)
			}
			// 初始持仓自带的序号要保留，新成交从最大值继续递增。
			lastFillSeq = max(lastFillSeq, lot.OpenSeq)
		}
	}
	// universe 收集本次回测涉及的所有标的，后面用来校验订单和公司行为。
	universe := make(map[string]struct{})
	for _, item := range bars {
		universe[item.Symbol] = struct{}{}
	}
	// 克隆一份公司行为列表再处理，避免改动调用方传入的切片。
	corporateActions = slices.Clone(corporateActions)
	for _, action := range corporateActions {
		// 公司行为必须属于参与回测的标的，并且有生效时间。
		if _, ok := universe[action.Symbol]; !ok || action.Date.IsZero() {
			return Result{}, fmt.Errorf("corporate action requires a backtest symbol and effective time: %q at %s", action.Symbol, action.Date)
		}
		// 目前只支持拆股、反向拆股和现金分红三种。
		switch action.Type {
		case datasource.ActionSplit, datasource.ActionReverseSplit, datasource.ActionDividend:
		default:
			return Result{}, fmt.Errorf("unsupported backtest corporate action: %q", action.Type)
		}
	}
	// 按生效时间排序，这样主循环只要看第一条就知道该不该生效。
	slices.SortStableFunc(corporateActions, func(a, b datasource.CorporateAction) int { return a.Date.Compare(b.Date) })
	marks := make(map[string]float64, len(universe))              // 每个标的最近一次收盘价，用来给持仓估值
	openingBars := make(map[string]datasource.Bar, len(universe)) // 本轮时间点的行情，撮合时用
	pending := make(map[string][]matcher.Order, len(universe))    // 等待标的下一根 bar 的订单
	var ready []matcher.Order                                     // 本轮可以撮合的订单
	var nextOrderID uint64                                        // 订单编号计数器，全局递增

	// 主循环：每一轮处理同一个时间点的所有行情。
	for start := 0; start < len(bars); {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		timestamp := bars[start].Bar.Time
		// 时间不能为零值，且必须比上一轮的时间晚，保证行情按顺序推进。
		if timestamp.IsZero() || (start > 0 && !timestamp.After(bars[start-1].Bar.Time)) {
			return Result{}, fmt.Errorf("bar %d: timestamps must be nonzero and ordered", start+1)
		}

		// 公司行为生效后，账户要先切到新口径，再用本轮开盘价撮合。
		// 拆股会换算持仓、挂单和缓存价格；分红只增加现金。
		for len(corporateActions) > 0 && !corporateActions[0].Date.After(timestamp) {
			action := corporateActions[0]
			corporateActions = corporateActions[1:] // 取出最前面一条并从列表移除
			var err error
			if action.Type == datasource.ActionDividend {
				err = applyDividend(&result, action)
			} else {
				err = applySplit(&result, action, pending, marks)
			}
			if err != nil {
				return Result{}, err
			}
		}

		// 先收齐同一时间点的行情。本轮只能撮合此前提交且所属标的已有新 bar 的订单。
		clear(openingBars)
		ready = ready[:0]
		end := start
		for end < len(bars) && bars[end].Bar.Time.Equal(timestamp) {
			item := bars[end]
			if err := validateSymbolBar(item, openingBars); err != nil {
				return Result{}, fmt.Errorf("bar %d: %w", end+1, err)
			}
			openingBars[item.Symbol] = item.Bar
			marks[item.Symbol] = item.Bar.Close // 用最新收盘价更新估值价
			// 这个标的出现了新 bar，它等待中的订单本轮就可以成交了（T+1）。
			ready = append(ready, pending[item.Symbol]...)
			delete(pending, item.Symbol)
			end++
		}

		// 多个标的竞争同一笔现金时，先处理较早提交的订单。
		slices.SortFunc(ready, compareOrderIDs)
		for _, order := range ready {
			// 用该标的本轮 bar 撮合，零费用模型表示不计手续费和滑点。
			fill, _, err := matcher.Match(order, openingBars[order.Symbol], matcher.CostModel{})
			if err != nil {
				return Result{}, fmt.Errorf("%s: match order %d: %w", timestamp, order.ID, err)
			}
			// 序号用满是几乎不可能的情况，但要有明确报错而不是悄悄溢出。
			if lastFillSeq == math.MaxUint64 {
				return Result{}, fmt.Errorf("%s: fill sequence exhausted", timestamp)
			}
			// 成交序号由事件循环统一递增分配，保证回放顺序确定。
			fill.Seq = lastFillSeq + 1
			// 把成交记到账上，得到新账户和账本条目（账户不可变，旧状态不变）。
			next, entries, err := portfolio.ApplyFill(result.Account, *fill)
			// 现金不够或卖出超过持仓属于业务上的拒单：记录下来，跳过这笔继续跑。
			if errors.Is(err, portfolio.ErrNegativeCash) || errors.Is(err, portfolio.ErrOversell) {
				result.RejectedOrders = append(result.RejectedOrders, OrderRejection{Order: order, Time: timestamp, Reason: err})
				continue
			}
			// 其他错误说明上游有 bug，直接终止回测。
			if err != nil {
				return Result{}, fmt.Errorf("%s: book order %d: %w", timestamp, order.ID, err)
			}
			lastFillSeq = fill.Seq
			result.Account = next
			result.Fills = append(result.Fills, *fill)
			result.Ledger = append(result.Ledger, entries...)
		}

		// 同一时间点的开盘订单全部处理后，各标的策略调用看到同一份账户状态。
		equity, err := result.Account.Equity(marks)
		if err != nil {
			return Result{}, fmt.Errorf("%s: value account: %w", timestamp, err)
		}
		// 按行情输入顺序逐个调用策略，收集新订单。
		for index := start; index < end; index++ {
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
			orders, err := onBar(ctx, bars[index], result.Account)
			if err != nil {
				return Result{}, fmt.Errorf("bar %d: strategy: %w", index+1, err)
			}
			for _, order := range orders {
				// 先检查订单字段本身合法。
				if err := matcher.ValidateOrder(order); err != nil {
					return Result{}, fmt.Errorf("bar %d: %w", index+1, err)
				}
				// 回测只接受有输入行情标的的市价单，否则永远等不到成交机会。
				if _, ok := universe[order.Symbol]; !ok || order.Type != matcher.MarketOrder {
					return Result{}, fmt.Errorf("bar %d: backtest accepts only market orders for symbols with input bars", index+1)
				}
				// 分配递增订单号，编号顺序就是提交顺序。
				nextOrderID++
				order.ID = nextOrderID
				// 放进等待区，等该标的下一根 bar 再撮合。
				pending[order.Symbol] = append(pending[order.Symbol], order)
			}
		}
		// 记录这个时间点的净值（撮合后、策略下单前）。
		result.Equity = append(result.Equity, EquityPoint{Time: timestamp, Value: equity})
		start = end // 推进到下一个时间点
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	// 回测结束时还在等待区里的订单，就是没来得及成交的订单。
	for _, orders := range pending {
		result.UnfilledOrders = append(result.UnfilledOrders, orders...)
	}
	// map 遍历顺序是随机的，排序后输出才确定。
	slices.SortFunc(result.UnfilledOrders, compareOrderIDs)
	return result, nil
}

// applySplit 拆股（含反向拆股）生效：持仓、挂单、缓存价格一起按比例换算。
func applySplit(result *Result, split datasource.CorporateAction, pending map[string][]matcher.Order, marks map[string]float64) error {
	// 账户侧换算：每个持仓批次的数量乘比例、每股成本除以比例，返回新账户和账本条目。
	next, entries, err := portfolio.ApplyCorporateAction(result.Account, split)
	if err != nil {
		return fmt.Errorf("%s: apply split for %s: %w", split.Date, split.Symbol, err)
	}

	orders := pending[split.Symbol]
	for i := range orders {
		// MVP 只支持市价单，跨拆股的旧挂单只需按比例调整数量。
		orders[i].Qty *= split.SplitRatio
		// 换算后重新检查订单是否仍然合法。
		if err := matcher.ValidateOrder(orders[i]); err != nil {
			return fmt.Errorf("%s: adjust order %d for %s split: %w", split.Date, orders[i].ID, split.Symbol, err)
		}
	}
	if previousClose, ok := marks[split.Symbol]; ok {
		// 拆股日若暂时没有新行情，用换算后的旧收盘价估值。
		mark := previousClose / split.SplitRatio
		// 换算结果必须仍然是正常价格。
		if !(mark > 0) || math.IsInf(mark, 0) {
			return fmt.Errorf("%s: invalid post-split mark for %s", split.Date, split.Symbol)
		}
		marks[split.Symbol] = mark
	}
	result.Account = next
	result.Ledger = append(result.Ledger, entries...)
	return nil
}

// applyDividend 把除息分红计入账户现金；分红不调整持仓、挂单和价格口径。
func applyDividend(result *Result, dividend datasource.CorporateAction) error {
	// 现金分红 = 每股分红 × 持有数量，返回新账户和一条账本记录。
	next, entries, err := portfolio.ApplyCorporateAction(result.Account, dividend)
	if err != nil {
		return fmt.Errorf("%s: apply dividend for %s: %w", dividend.Date, dividend.Symbol, err)
	}
	result.Account = next
	result.Ledger = append(result.Ledger, entries...)
	return nil
}

// validateSymbolBar 检查一根输入行情是否合法。
func validateSymbolBar(item SymbolBar, openingBars map[string]datasource.Bar) error {
	// 标的名字去空格后不能为空。
	if strings.TrimSpace(item.Symbol) == "" {
		return fmt.Errorf("symbol is required")
	}
	// 同一个时间点同一个标的只能有一根 bar。
	if _, ok := openingBars[item.Symbol]; ok {
		return fmt.Errorf("duplicate bar for %s at %s", item.Symbol, item.Bar.Time)
	}
	// 行情本身要合法（成交时原价口径，开高低价格为正且有限）。
	if err := matcher.ValidateBar(item.Bar); err != nil {
		return fmt.Errorf("%s: %w", item.Symbol, err)
	}
	// 收盘价要拿来估值，所以额外要求为正且有限。
	if !(item.Bar.Close > 0) || math.IsInf(item.Bar.Close, 0) {
		return fmt.Errorf("%s: close must be positive and finite", item.Symbol)
	}
	return nil
}

// compareOrderIDs 按订单编号从小到大排序。
func compareOrderIDs(a, b matcher.Order) int {
	return cmp.Compare(a.ID, b.ID)
}
