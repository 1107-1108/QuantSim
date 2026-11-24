//go:build integration

package worker

// 链路级集成测试：默认 go test 不编译本文件，
// 需显式 go test -tags=integration ./worker/ 才运行。
// 覆盖真实 Python worker 子进程的全生命周期与异常注入场景。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 全生命周期：默认 Session{} 串行发 3 根 bar，首根触发两笔订单，之后为空，
// WithWorker 返回 nil 证明进程被回收、连接干净关闭。
func TestIntegrationFullLifecycle(t *testing.T) {
	requireIntegrationPython(t)
	t.Setenv("PYTHONDONTWRITEBYTECODE", "1")

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	session := &Session{}
	bars := []BarMsg{
		integrationBar(1, "AAPL"),
		integrationBar(2, "AAPL"),
		integrationBar(3, "AAPL"),
	}
	responses := make([][]OrderMsg, 0, len(bars))
	err := session.WithWorker(ctx, func(sendBar SendBar) error {
		for _, bar := range bars {
			orders, err := sendBar(bar)
			if err != nil {
				return err
			}
			responses = append(responses, orders)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithWorker: %v", err)
	}
	if len(responses) != len(bars) {
		t.Fatalf("got %d responses, want %d", len(responses), len(bars))
	}

	first := responses[0]
	if len(first) != 2 {
		t.Fatalf("first bar produced %d orders, want 2: %+v", len(first), first)
	}
	assertIntegrationOrder(t, first[0], "AAPL", "BUY", "MARKET", 100)
	assertIntegrationOrder(t, first[1], "MSFT", "BUY", "MARKET", 1000)
	for i, orders := range responses[1:] {
		if len(orders) != 0 {
			t.Errorf("bar %d produced orders after the first signal: %+v", i+2, orders)
		}
	}
}

// 连续会话：同一测试内起两次 WithWorker，都成功则证明无 socket 文件/进程残留。
// 每个新进程都是全新策略实例，首根 bar 应各自返回两笔订单。
func TestIntegrationSequentialSessions(t *testing.T) {
	requireIntegrationPython(t)
	t.Setenv("PYTHONDONTWRITEBYTECODE", "1")

	for i := range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		session := &Session{}
		var orders []OrderMsg
		err := session.WithWorker(ctx, func(sendBar SendBar) error {
			var err error
			orders, err = sendBar(integrationBar(1, "AAPL"))
			return err
		})
		cancel()
		if err != nil {
			t.Fatalf("session %d: WithWorker: %v", i+1, err)
		}
		if len(orders) != 2 {
			t.Fatalf("session %d: got %d orders, want 2 from a fresh worker process", i+1, len(orders))
		}
	}
}

// 单 bar 超时注入：on_bar 里 sleep 30 秒，BarTimeout = 1 秒，
// sendBar 应在约 1 秒内返回超时错误，会话整体返回错误。
func TestIntegrationBarTimeout(t *testing.T) {
	session := useTestPythonWorker(t, `
import time

class Strategy:
    def on_bar(self, bar):
        time.sleep(30)
        return []
`)
	session.BarTimeout = time.Second

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var elapsed time.Duration
	err := session.WithWorker(ctx, func(sendBar SendBar) error {
		barStart := time.Now()
		_, err := sendBar(integrationBar(1, "AAPL"))
		elapsed = time.Since(barStart)
		if err == nil {
			t.Error("sendBar succeeded against a sleeping strategy")
			return nil
		}
		if !isWorkerTimeout(err) {
			t.Errorf("sendBar error = %v, want a timeout", err)
		}
		if msg := strings.ToLower(err.Error()); !strings.Contains(msg, "deadline") && !strings.Contains(msg, "timeout") {
			t.Errorf("sendBar error = %q, want deadline/timeout wording", err)
		}
		return err
	})
	if err == nil {
		t.Fatal("WithWorker succeeded against a sleeping strategy")
	}
	if elapsed >= 5*time.Second {
		t.Errorf("sendBar took %v, want < 5s (BarTimeout = 1s)", elapsed)
	}
}

// 策略异常注入：on_bar 抛 RuntimeError，第一根 bar 的 sendBar 应返回
// "worker error at sequence 1"，WithWorker 返回非 nil 错误。
func TestIntegrationStrategyException(t *testing.T) {
	session := useTestPythonWorker(t, `
class Strategy:
    def on_bar(self, bar):
        raise RuntimeError("integration boom")
`)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	err := session.WithWorker(ctx, func(sendBar SendBar) error {
		_, err := sendBar(integrationBar(1, "AAPL"))
		if err == nil || !strings.Contains(err.Error(), "worker error at sequence 1") {
			t.Errorf("sendBar error = %v, want \"worker error at sequence 1\"", err)
		}
		return err
	})
	if err == nil {
		t.Fatal("WithWorker succeeded with a failing strategy")
	} else if !strings.Contains(err.Error(), "worker error at sequence 1") {
		t.Errorf("WithWorker error = %v, want \"worker error at sequence 1\"", err)
	}
}

// CreateListener 对已存在的 socket 名返回错误。
func TestIntegrationCreateListenerRejectsExistingSocket(t *testing.T) {
	name := fmt.Sprintf("finance-worker-integration-%d.sock", os.Getpid())
	path := filepath.Join("/tmp", name)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	first := &Session{}
	if err := first.CreateListener(name); err != nil {
		t.Fatalf("CreateListener on a free name: %v", err)
	}
	t.Cleanup(func() {
		first.socket.Close()
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	})

	second := &Session{}
	err := second.CreateListener(name)
	if err == nil {
		t.Fatal("CreateListener on an occupied name succeeded")
	}
	if !errors.Is(err, os.ErrExist) {
		t.Errorf("CreateListener error = %v, want an error wrapping os.ErrExist", err)
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Errorf("CreateListener error = %v, want \"already exists\"", err)
	}
}

func integrationBar(seq uint64, symbol string) BarMsg {
	return BarMsg{
		Seq: seq, Symbol: symbol, Ts: 1700000000000 + int64(seq)*60_000,
		Open: 100, High: 110, Low: 99.5, Close: 105.25, Volume: 1234,
		Account: NewAccountSnapshot(1000000),
	}
}

func assertIntegrationOrder(t *testing.T, got OrderMsg, symbol, side, orderType string, qty float64) {
	t.Helper()
	if got.Symbol != symbol {
		t.Errorf("order symbol = %q, want %q", got.Symbol, symbol)
	}
	if got.Side != side {
		t.Errorf("order side = %q, want %q", got.Side, side)
	}
	if got.Type != orderType {
		t.Errorf("order type = %q, want %q", got.Type, orderType)
	}
	if got.Qty != qty {
		t.Errorf("order qty = %v, want %v", got.Qty, qty)
	}
	if got.LimitPrice != 0 {
		t.Errorf("market order limit price = %v, want 0", got.LimitPrice)
	}
}

func requireIntegrationPython(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required for the worker integration test")
	}
}
