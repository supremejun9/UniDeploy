package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// 应用层心跳：客户端文本帧 {"type":"ping"} → 服务端回 {"type":"pong"}，
// 使浏览器端不依赖不可见的底层 Pong 帧也能判别终端链路存活
func TestWSTerminalApplicationPingPong(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		term := newWSTerminal(conn)
		defer term.endSession()
		_, _ = term.Read(make([]byte, 256))
	}))
	defer srv.Close()

	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"ping"}`)); err != nil {
		t.Fatalf("write ping: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	msgType, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read pong: %v", err)
	}
	if msgType != websocket.TextMessage || string(data) != `{"type":"pong"}` {
		t.Fatalf("期望文本 pong，实际 type=%d data=%q", msgType, data)
	}
}
