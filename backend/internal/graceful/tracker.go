package graceful

import (
	"net"
	"net/http"
	"sync"
)

// ConnTracker 跟踪 http.Server 连接生命周期。http.Server.Shutdown 只关闭
// listener 与 idle 连接：StateNew（已 accept、尚未读到请求）的连接会阻塞
// Shutdown 直至超时——探针/客户端持续建连时正好撞上，就表现为间歇性吃满
// 优雅关闭超时（E5 演练发现 36 的间歇性 10s 停顿，SSE 之外的最吻合根因）。
// 关闭序列须先 CloseNew 断开这类连接再 Shutdown。
type ConnTracker struct {
	mu    sync.Mutex
	conns map[net.Conn]http.ConnState
}

func NewConnTracker() *ConnTracker {
	return &ConnTracker{conns: make(map[net.Conn]http.ConnState)}
}

// ConnState 注册为 http.Server.ConnState 回调
func (t *ConnTracker) ConnState(c net.Conn, s http.ConnState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch s {
	case http.StateNew, http.StateActive, http.StateIdle:
		t.conns[c] = s
	default:
		// Hijacked（WebSocket/终端升级）与 Closed：生命周期已脱离 Shutdown 管辖
		delete(t.conns, c)
	}
}

// Counts 返回 (new, active, idle) 三态连接数（关闭日志定位用）
func (t *ConnTracker) Counts() (newN, activeN, idleN int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range t.conns {
		switch s {
		case http.StateNew:
			newN++
		case http.StateActive:
			activeN++
		case http.StateIdle:
			idleN++
		}
	}
	return
}

// CloseNew 主动断开尚未读到请求的连接，返回断开数。StateNew 连接没有在途
// 请求，断开无副作用（客户端重试即落到其他副本）；对端已关的连接 Close 报错忽略
func (t *ConnTracker) CloseNew() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for c, s := range t.conns {
		if s == http.StateNew {
			_ = c.Close()
			delete(t.conns, c)
			n++
		}
	}
	return n
}
