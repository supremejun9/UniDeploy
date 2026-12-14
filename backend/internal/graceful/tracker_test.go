package graceful

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"
)

// startTrackerServer 起一个挂了 tracker 的真实 http.Server（随机端口）；
// handlerDelay 非零时 handler 睡眠对应时长（制造可观测的 Active 窗口）
func startTrackerServer(t *testing.T, handlerDelay time.Duration) (*http.Server, *ConnTracker, string) {
	t.Helper()
	tracker := NewConnTracker()
	srv := &http.Server{ConnState: tracker.ConnState}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if handlerDelay > 0 {
			time.Sleep(handlerDelay)
		}
		w.WriteHeader(http.StatusOK)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return srv, tracker, ln.Addr().String()
}

// 复现发现 36 机制：未发送请求的 StateNew 连接若不断开，Shutdown 等满超时；
// CloseNew 后 Shutdown 应亚秒完成。负载持续建连撞上 Shutdown 即间歇性停顿
func TestShutdownNotStalledByNewConnections(t *testing.T) {
	srv, tracker, addr := startTrackerServer(t, 0)

	// 三条静默连接：已 accept、未发送任何请求字节（StateNew）
	conns := make([]net.Conn, 0, 3)
	for i := 0; i < 3; i++ {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer c.Close()
		conns = append(conns, c)
	}
	waitForState(t, tracker, 3, 0)

	if n := tracker.CloseNew(); n != 3 {
		t.Fatalf("CloseNew = %d, want 3", n)
	}

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Shutdown took %v, want < 1s", elapsed)
	}
}

// 对照组：不 CloseNew 时同样的静默连接确实会让 Shutdown 等满超时——
// 证明上面的修复路径确实命中根因，而非用例无效
func TestShutdownStallsWithoutCloseNew(t *testing.T) {
	srv, tracker, addr := startTrackerServer(t, 0)

	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	waitForState(t, tracker, 1, 0)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := srv.Shutdown(ctx); err == nil {
		t.Fatal("Shutdown expected deadline exceeded, got nil")
	}
	if elapsed := time.Since(start); elapsed < 400*time.Millisecond {
		t.Fatalf("Shutdown returned in %v, expected to block until deadline", elapsed)
	}
}

// CloseNew 只断 StateNew，不动在途（Active）与已排空（Idle）连接；
// 在途请求应能正常完成、优雅排空零失败（E5-1 判据不回退）
func TestCloseNewPreservesActiveAndIdle(t *testing.T) {
	srv, tracker, addr := startTrackerServer(t, 300*time.Millisecond)

	done := make(chan error, 1)
	go func() {
		resp, err := http.Get("http://" + addr + "/")
		if err == nil {
			_ = resp.Body.Close()
		}
		done <- err
	}()
	waitForState(t, tracker, 0, 1) // 在途请求 conn 进入 Active

	if n := tracker.CloseNew(); n != 0 {
		t.Fatalf("CloseNew = %d, want 0（不得断开在途连接）", n)
	}
	if err := <-done; err != nil {
		t.Fatalf("in-flight request failed: %v", err)
	}
	waitForIdle(t, tracker, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

// waitForState 等待 tracker 出现指定 (new, active) 组合（连接状态异步回调，
// 直接断言有竞态）
func waitForState(t *testing.T, tracker *ConnTracker, newN, activeN int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		n, a, _ := tracker.Counts()
		if n == newN && a == activeN {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	n2, a2, _ := tracker.Counts()
	t.Fatalf("conn states (new=%d active=%d) not reached, got (new=%d active=%d)", newN, activeN, n2, a2)
}

func waitForIdle(t *testing.T, tracker *ConnTracker, idleN int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, _, i := tracker.Counts()
		if i == idleN {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	n, a, i := tracker.Counts()
	t.Fatalf("idle=%d not reached, got (new=%d active=%d idle=%d)", idleN, n, a, i)
}
