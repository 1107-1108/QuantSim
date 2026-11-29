//go:build integration

package main

// 性能基准(测试计划 Week 3 任务 1):
//   - TestPerformanceBaselineDaily15Y:15 年日线 × 2 标的完整回测的耗时基线,预算 < 60 秒
//   - TestWorkerRoundTripLatencyBudget:Go↔Python worker 单 bar 通信往返延迟,预算 P99 < 50 毫秒(本地)
// 行情与时间均由确定性算术公式生成,无随机源、无外网;临时 worker 复用 e2ePythonWorker 的搭建模式。

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"FinanceSimulator/backtest"
	"FinanceSimulator/datasource"
	"FinanceSimulator/portfolio"
	"FinanceSimulator/worker"
)

const (
	perfYears              = 15
	perfTradingDaysPerYear = 252
	perfRoundTripSamples   = 500
	perfInitialCash        = 1_000_000.0
	perfBasePrice          = 100.0

	// 性能预算(本地):全流程 < 60 秒;单 bar 往返 P99 < 50 毫秒。
	perfBacktestBudget = 60 * time.Second
	perfP99Budget      = 50 * time.Millisecond
)

// 首根 AAA bar 买 100 股,之后一律返回 []。
const perfBuyOnceStrategy = `
class Strategy:
    def __init__(self):
        self.submitted = False

    def on_bar(self, bar):
        if not self.submitted and bar["symbol"] == "AAA":
            self.submitted = True
            return [{"symbol": "AAA", "side": "BUY", "type": "MARKET", "qty": 100}]
        return []
`

// 永远不下单,用于纯通信往返测量。
const perfNoopStrategy = `
class Strategy:
    def on_bar(self, bar):
        return []
`

// perfClose 用确定性算术公式生成围绕基准价的微波动(双周期锯齿,约 +0%~+2%),无随机源。
func perfClose(base float64, dayIndex int) float64 {
	saw := float64(dayIndex%23) * 0.09       // 0 .. 1.98
	drift := float64((dayIndex/23)%7) * 0.05 // 0 .. 0.30
	return base + saw - drift
}

// perfTradingDays 从 2010-01-04 起按工作日递增取 count 天(不模拟真实交易日历)。
func perfTradingDays(count int) []time.Time {
	days := make([]time.Time, 0, count)
	for day := time.Date(2010, 1, 4, 14, 30, 0, 0, time.UTC); len(days) < count; day = day.AddDate(0, 0, 1) {
		if day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
			continue
		}
		days = append(days, day)
	}
	return days
}

// perfDailyBars 生成 AAA/BBB 两标的交错日线:同一时间点每标的各一根,平 OHLC,时间严格非递减。
func perfDailyBars(days []time.Time) []backtest.SymbolBar {
	bars := make([]backtest.SymbolBar, 0, 2*len(days))
	for i, day := range days {
		for _, spec := range []struct {
			symbol string
			phase  int
		}{
			{symbol: "AAA", phase: 0},
			{symbol: "BBB", phase: 11}, // 相位错开,避免两标的序列完全相同
		} {
			close := perfClose(perfBasePrice, i+spec.phase)
			bars = append(bars, backtest.SymbolBar{
				Symbol: spec.symbol,
				Bar: datasource.Bar{
					Time:   day,
					Open:   close,
					High:   close,
					Low:    close,
					Close:  close,
					Volume: 1000,
				},
			})
		}
	}
	return bars
}

// perfPercentile 取已升序样本的最近秩分位数(p 为 0-100 的整数百分位)。
func perfPercentile(sorted []time.Duration, p int) time.Duration {
	rank := (p*len(sorted) + 99) / 100 // ceil(p% × n),1 基秩
	return sorted[rank-1]
}

func TestPerformanceBaselineDaily15Y(t *testing.T) {
	// Arrange:15×252=3780 根/标的,合计 7560 根 SymbolBar。
	days := perfTradingDays(perfYears * perfTradingDaysPerYear)
	bars := perfDailyBars(days)
	account, err := portfolio.NewAccount(perfInitialCash)
	if err != nil {
		t.Fatal(err)
	}
	session := e2ePythonWorker(t, perfBuyOnceStrategy)

	// Act
	start := time.Now()
	result, err := backtest.RunPython(t.Context(), account, bars, session)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("RunPython: %v", err)
	}

	// Assert
	throughput := float64(len(bars)) / elapsed.Seconds()
	t.Logf("15-year daily 2-symbol backtest: elapsed=%v bars=%d throughput=%.0f bars/s",
		elapsed, len(bars), throughput)
	if elapsed >= perfBacktestBudget {
		t.Fatalf("backtest elapsed %v exceeds budget %v", elapsed, perfBacktestBudget)
	}
	if len(result.Fills) != 1 {
		t.Fatalf("len(Fills) = %d, want 1: %+v", len(result.Fills), result.Fills)
	}
	fill := result.Fills[0]
	if fill.Symbol != "AAA" || fill.Side != portfolio.SideBuy || fill.Qty != 100 {
		t.Fatalf("Fills[0] = %+v, want AAA BUY qty 100", fill)
	}
}

func TestWorkerRoundTripLatencyBudget(t *testing.T) {
	// Arrange:同一类临时 worker,noop 策略;串行发 500 根 bar 测单程往返。
	session := e2ePythonWorker(t, perfNoopStrategy)
	latencies := make([]time.Duration, 0, perfRoundTripSamples)
	firstDay := time.Date(2010, 1, 4, 14, 30, 0, 0, time.UTC)

	err := session.WithWorker(t.Context(), func(sendBar worker.SendBar) error {
		for i := 0; i < perfRoundTripSamples; i++ {
			close := perfClose(perfBasePrice, i)
			msg := worker.BarMsg{
				Seq:     uint64(i + 1),
				Symbol:  "AAA",
				Ts:      firstDay.AddDate(0, 0, i).UnixMilli(),
				Open:    close,
				High:    close,
				Low:     close,
				Close:   close,
				Volume:  1000,
				Account: worker.NewAccountSnapshot(perfInitialCash),
			}
			start := time.Now()
			orders, err := sendBar(msg)
			latencies = append(latencies, time.Since(start))
			if err != nil {
				return fmt.Errorf("send bar %d: %w", i+1, err)
			}
			if len(orders) != 0 {
				return fmt.Errorf("bar %d returned orders %+v, want none", i+1, orders)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithWorker: %v", err)
	}

	// Assert
	slices.Sort(latencies)
	p50 := perfPercentile(latencies, 50)
	p95 := perfPercentile(latencies, 95)
	p99 := perfPercentile(latencies, 99)
	maxLatency := latencies[len(latencies)-1]
	t.Logf("worker round-trip latency over %d bars: P50=%v P95=%v P99=%v Max=%v",
		len(latencies), p50, p95, p99, maxLatency)
	if p99 >= perfP99Budget {
		t.Fatalf("round-trip P99 %v exceeds budget %v", p99, perfP99Budget)
	}
}
