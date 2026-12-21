package handler

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

// P2-11: csvSafeCell 防止 CSV 公式注入，且与标准 csv.Writer 协作不产生双重引号损坏
func TestCSVSafeCellAndStandardEncoding(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"=CMD|' /C calc'!A0", "'=CMD|' /C calc'!A0"},
		{"+1+1", "'+1+1"},
		{"-2+3", "'-2+3"},
		{"@SUM(1+1)", "'@SUM(1+1)"},
		{"\tindented", "'\tindented"},
		{"\rcarriage", "'\rcarriage"},
		{`alice, "admin"`, `alice, "admin"`},
		{"normal", "normal"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := csvSafeCell(tc.in); got != tc.want {
			t.Errorf("csvSafeCell(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{csvSafeCell(`a, "b"`), csvSafeCell(`=1+1`)})
	w.Flush()
	recs, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatalf("标准 csv.Reader 解析失败: %v", err)
	}
	if len(recs) != 1 || recs[0][0] != `a, "b"` || recs[0][1] != `'=1+1` {
		t.Fatalf("CSV 往返内容异常（应无双重引号且已防公式注入）: %#v", recs)
	}
}

// P2-12: wsTerminal.Read 缓冲超出 len(p) 的帧尾字节，避免终端大段粘贴静默截断
func TestWSTerminalReadBuffersLargePaste(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.BinaryMessage, payload)
		_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("WebSocket 连接失败: %v", err)
	}
	defer conn.Close()

	term := newWSTerminal(conn)
	defer term.endSession()

	// 故意用 8 字节小缓冲分多次读取，验证不丢任何尾部字节
	var got []byte
	buf := make([]byte, 8)
	for len(got) < len(payload) {
		n, rerr := term.Read(buf)
		if rerr != nil {
			t.Fatalf("读取中途提前出错（已读 %d/%d 字节）: %v", len(got), len(payload), rerr)
		}
		got = append(got, buf[:n]...)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("粘贴内容被截断或损坏: got=%q want=%q", got, payload)
	}
}
