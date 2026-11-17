package webhook

import (
	"net/http"
	"testing"
	"time"
)

func TestReplayGuardSeen(t *testing.T) {
	t.Run("首次放行二次拦截", func(t *testing.T) {
		g := NewReplayGuard(time.Hour)
		if g.Seen("d-1") {
			t.Fatal("首次投递不应判定为重放")
		}
		if !g.Seen("d-1") {
			t.Fatal("窗口内二次投递应判定为重放")
		}
	})

	t.Run("空投递ID恒放行", func(t *testing.T) {
		g := NewReplayGuard(time.Hour)
		for i := 0; i < 3; i++ {
			if g.Seen("") {
				t.Fatal("无投递头不应启用重放防护")
			}
		}
	})

	t.Run("TTL过期后放行", func(t *testing.T) {
		g := NewReplayGuard(10 * time.Millisecond)
		g.Seen("d-2")
		if !g.Seen("d-2") {
			t.Fatal("TTL 内应拦截")
		}
		time.Sleep(15 * time.Millisecond)
		if g.Seen("d-2") {
			t.Fatal("TTL 过期后应放行（投递方合法重投递）")
		}
	})

	t.Run("不同投递ID互不影响", func(t *testing.T) {
		g := NewReplayGuard(time.Hour)
		g.Seen("d-a")
		if g.Seen("d-b") {
			t.Fatal("不同投递 ID 不应误伤")
		}
	})

	t.Run("超限触发过期清扫", func(t *testing.T) {
		g := NewReplayGuard(5 * time.Millisecond)
		g.maxKeys = 8
		for i := 0; i < 8; i++ {
			g.Seen(string(rune('a' + i)))
		}
		time.Sleep(10 * time.Millisecond) // 全部过期
		// 第 9 个 key 触发清扫；旧 key 过期后应可再次登记
		g.Seen("new-key")
		if g.Seen("a") {
			t.Fatal("过期清扫后旧 key 应已释放")
		}
	})

	t.Run("并发安全", func(t *testing.T) {
		g := NewReplayGuard(time.Hour)
		done := make(chan struct{})
		for i := 0; i < 16; i++ {
			go func(n int) {
				defer func() { done <- struct{}{} }()
				for j := 0; j < 100; j++ {
					g.Seen(string(rune('a'+n%26)) + time.Now().Format("150405"))
				}
			}(i)
		}
		for i := 0; i < 16; i++ {
			<-done
		}
	})
}

func TestDeliveryID(t *testing.T) {
	h := http.Header{}
	h.Set("X-GitHub-Delivery", "gh-uuid-1")
	if got := DeliveryID(h); got != "gh-uuid-1" {
		t.Fatalf("GitHub 投递头提取失败: %s", got)
	}

	h2 := http.Header{}
	h2.Set("X-Gitlab-Event-UUID", "gl-uuid-1")
	if got := DeliveryID(h2); got != "gl-uuid-1" {
		t.Fatalf("GitLab 投递头提取失败: %s", got)
	}

	h3 := http.Header{}
	h3.Set("X-UniDeploy-Delivery", "ud-1")
	if got := DeliveryID(h3); got != "ud-1" {
		t.Fatalf("自研投递头提取失败: %s", got)
	}

	if got := DeliveryID(http.Header{}); got != "" {
		t.Fatalf("无投递头应返回空串: %s", got)
	}
}
