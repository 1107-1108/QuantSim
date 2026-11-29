//go:build integration

package worker

// 取消传播与资源清理集成测试：验证会话中途取消与预先取消时，
// WithWorker 及时返回（无挂死）且无 socket/进程残留。
// 默认 go test 不编译本文件，需显式 go test -tags=integration ./worker/ 才运行。

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// cancelTestFastStrategy 是一个立即返回空订单的普通快速策略。
const cancelTestFastStrategy = `
class Strategy:
    def on_bar(self, bar):
        return []
`

const cancelTestMaxElapsed = 5 * time.Second

// 会话中途取消：先发 1 根成功，cancel 后再发第 2 根必须返回取消类错误；
// WithWorker 整体必须在 5 秒内返回（实际远小于），证明无挂死。
func TestIntegrationWithWorkerCancelMidSession(t *testing.T) {
	requireIntegrationPython(t)
	session := useTestPythonWorker(t, cancelTestFastStrategy)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var firstOrders []OrderMsg
	var secondErr error
	start := time.Now()
	err := session.WithWorker(ctx, func(sendBar SendBar) error {
		var err error
		firstOrders, err = sendBar(integrationBar(1, "AAPL"))
		if err != nil {
			t.Errorf("first sendBar: %v", err)
			return err
		}
		cancel()
		_, secondErr = sendBar(integrationBar(2, "AAPL"))
		return secondErr
	})
	elapsed := time.Since(start)

	if len(firstOrders) != 0 {
		t.Errorf("first bar produced %d orders, want none from the empty strategy", len(firstOrders))
	}
	if !errors.Is(secondErr, context.Canceled) {
		t.Errorf("second sendBar error = %v, want context.Canceled", secondErr)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("WithWorker error = %v, want context.Canceled", err)
	}
	if elapsed >= cancelTestMaxElapsed {
		t.Errorf("WithWorker took %v to return after cancellation, want < %v", elapsed, cancelTestMaxElapsed)
	}
}

// 取消后无残留：取消第一个会话并确认 socket 与进程都已清理后，
// 立刻用新 Session 起第二次 WithWorker 发 1 根 bar，必须成功。
func TestIntegrationNoResidueAfterCancelledSession(t *testing.T) {
	requireIntegrationPython(t)

	first := useTestPythonWorker(t, cancelTestFastStrategy)
	ctx, cancel := context.WithCancel(t.Context())
	err := first.WithWorker(ctx, func(sendBar SendBar) error {
		if _, err := sendBar(integrationBar(1, "AAPL")); err != nil {
			return err
		}
		cancel()
		_, err := sendBar(integrationBar(2, "AAPL"))
		return err
	})
	cancel()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("first WithWorker error = %v, want context.Canceled", err)
	}
	assertTestSocketCleanedUp(t, first.ScriptPath)
	assertTestPythonExited(t, first.ScriptPath)

	second := useTestPythonWorker(t, cancelTestFastStrategy)
	freshCtx, freshCancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer freshCancel()
	var orders []OrderMsg
	err = second.WithWorker(freshCtx, func(sendBar SendBar) error {
		var err error
		orders, err = sendBar(integrationBar(1, "AAPL"))
		return err
	})
	if err != nil {
		t.Fatalf("second WithWorker after a cancelled session: %v", err)
	}
	if len(orders) != 0 {
		t.Errorf("second session got %d orders, want none from the empty strategy", len(orders))
	}
}

// 预先取消：ctx 先取消再调 WithWorker，必须立即返回取消类错误，
// 且不得启动 Python 进程（worker.pid 是策略模块导入时写下的）。
func TestIntegrationWithWorkerPreCancelledContext(t *testing.T) {
	requireIntegrationPython(t)
	session := useTestPythonWorker(t, cancelTestFastStrategy)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	start := time.Now()
	err := session.WithWorker(ctx, func(SendBar) error {
		t.Error("run callback was invoked with a pre-cancelled context")
		return nil
	})
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("WithWorker error = %v, want context.Canceled", err)
	}
	if elapsed >= cancelTestMaxElapsed {
		t.Errorf("WithWorker took %v with a pre-cancelled context, want < %v", elapsed, cancelTestMaxElapsed)
	}
	pidFile := filepath.Join(filepath.Dir(session.ScriptPath), "worker.pid")
	if _, statErr := os.Lstat(pidFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("worker.pid probe = %v, want not-exist: Python process must not start with a pre-cancelled context", statErr)
	}
}
