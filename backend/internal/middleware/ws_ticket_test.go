package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/pkg/jwtx"
)

func newTestTicketStore(ttl time.Duration) *memoryTicketStore {
	return newMemoryTicketStoreWithTTL(ttl)
}

// TestWSTicketConsumeOnce 票据一次性语义：首次消费成功，二次消费必须失败
func TestWSTicketConsumeOnce(t *testing.T) {
	store := newTestTicketStore(time.Minute)
	ticket, err := store.Issue("u-1", "alice", "admin", 3, "")
	if err != nil {
		t.Fatalf("签发票据失败: %v", err)
	}

	userID, username, role, version, _, ok := store.Consume(ticket)
	if !ok {
		t.Fatal("首次消费有效票据应成功")
	}
	if userID != "u-1" || username != "alice" || role != "admin" || version != 3 {
		t.Fatalf("消费返回的用户信息不正确: %s %s %s v=%d", userID, username, role, version)
	}

	if _, _, _, _, _, ok := store.Consume(ticket); ok {
		t.Fatal("同一票据二次消费应失败（一次性语义）")
	}
}

// TestWSTicketVersionRoundtrip token_version 往返（A4）：
// 消费端拿到签发时刻的版本用于回查；版本 0（users.token_version 默认值）
// 是合法版本，不得与「缺 v」混为一谈
func TestWSTicketVersionRoundtrip(t *testing.T) {
	store := newTestTicketStore(time.Minute)
	for _, v := range []int{0, 1, 42} {
		ticket, err := store.Issue("u-1", "alice", "admin", v, "")
		if err != nil {
			t.Fatalf("签发票据失败 v=%d: %v", v, err)
		}
		gotID, _, _, gotV, _, ok := store.Consume(ticket)
		if !ok {
			t.Fatalf("v=%d 票据消费应成功", v)
		}
		if gotID != "u-1" || gotV != v {
			t.Fatalf("version 往返不符: 期望 v=%d 实际 u=%s v=%d", v, gotID, gotV)
		}
	}
}

// TestWSTicketLegacyPayloadWithoutVersionFailClosed 旧格式票据（负载缺 v）：
// 60s TTL 下仅为滚动升级窗口内的遗留负载，fail-closed 拒绝，
// 不得默认为当前合法版本绕过消费端回查
func TestWSTicketLegacyPayloadWithoutVersionFailClosed(t *testing.T) {
	store := newTestTicketStore(time.Minute)
	// 直接注入旧格式负载（Version=nil，模拟升级前写入的票据）
	store.mu.Lock()
	store.tickets["legacy-ticket"] = memoryTicketEntry{
		payload: wsTicketPayload{UserID: "u-1", Username: "alice", Role: "admin"},
		expiry:  time.Now().Add(time.Minute),
	}
	store.mu.Unlock()

	if _, _, _, _, _, ok := store.Consume("legacy-ticket"); ok {
		t.Fatal("缺 v 的旧格式票据应 fail-closed 拒绝")
	}
}

// TestWSTicketExpired 过期票据必须拒绝
func TestWSTicketExpired(t *testing.T) {
	store := newTestTicketStore(10 * time.Millisecond)
	ticket, err := store.Issue("u-1", "alice", "admin", 3, "")
	if err != nil {
		t.Fatalf("签发票据失败: %v", err)
	}

	time.Sleep(30 * time.Millisecond)
	if _, _, _, _, _, ok := store.Consume(ticket); ok {
		t.Fatal("过期票据消费应失败")
	}
}

// TestWSTicketUnknown 未知票据必须拒绝
func TestWSTicketUnknown(t *testing.T) {
	store := newTestTicketStore(time.Minute)
	if _, _, _, _, _, ok := store.Consume("not-exist"); ok {
		t.Fatal("未知票据消费应失败")
	}
}

// permissiveWSValidator 接受 u-9@任意版本 的回查器（返回服务端权威用户名/角色）
func permissiveWSValidator() UserValidator {
	return fakeUserValidator(func(_ context.Context, userID string, _ int) (string, string, error) {
		if userID == "u-9" {
			return "bob", "ops", nil
		}
		return "", "", errRevoked
	})
}

// setupAuthWSRouter 构造仅挂 AuthWS 的测试路由，返回路由与共享票据 store
func setupAuthWSRouter(t *testing.T, validator UserValidator) (*gin.Engine, *memoryTicketStore) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	jwtMgr := jwtx.NewManager("ws-ticket-test-secret", "unideploy", time.Hour)
	store := newTestTicketStore(time.Minute)
	r := gin.New()
	r.GET("/ws", AuthWS(jwtMgr, validator, store), func(c *gin.Context) {
		u := GetUser(c)
		c.JSON(http.StatusOK, gin.H{"user_id": u.ID, "username": u.Username, "role": u.Role})
	})
	return r, store
}

type wsErrorEnvelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// TestAuthWSInvalidTicketStandardJSON 票据无效/过期时必须返回标准 JSON 错误
// （HTTP 401 + body 含 code 与 message），不得挂断或返回空白响应。
// validator 传 nil：无效票据在任何 validator 状态下都应先被拒
func TestAuthWSInvalidTicketStandardJSON(t *testing.T) {
	r, _ := setupAuthWSRouter(t, nil)

	for name, ticket := range map[string]string{
		"未知票据":   "never-issued",
		"非法内容票据": "!!!broken@@",
	} {
		w := httptest.NewRecorder()
		q := url.Values{}
		q.Set("ticket", ticket)
		req := httptest.NewRequest(http.MethodGet, "/ws?"+q.Encode(), nil)
		r.ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s: 应返回 401，实际 %d", name, w.Code)
		}
		var body wsErrorEnvelope
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: 响应应为标准 JSON: %v body=%s", name, err, w.Body.String())
		}
		if body.Code == 0 {
			t.Fatalf("%s: JSON 错误响应应包含非零 code: %s", name, w.Body.String())
		}
		if body.Message == "" {
			t.Fatalf("%s: JSON 错误响应应包含 message: %s", name, w.Body.String())
		}
	}
}

// TestAuthWSValidTicket 有效票据放行并注入回查到的用户上下文；重放同一票据被拒绝
func TestAuthWSValidTicket(t *testing.T) {
	r, store := setupAuthWSRouter(t, permissiveWSValidator())
	ticket, err := store.Issue("u-9", "bob", "ops", 2, "")
	if err != nil {
		t.Fatalf("签发票据失败: %v", err)
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ws?ticket="+ticket, nil)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("有效票据应放行，实际 %d body=%s", w.Code, w.Body.String())
	}
	var user map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &user); err != nil {
		t.Fatalf("响应 JSON 解析失败: %v", err)
	}
	if user["user_id"] != "u-9" || user["username"] != "bob" || user["role"] != "ops" {
		t.Fatalf("用户上下文注入不正确: %v", user)
	}

	// 重放：一次性票据已消费，必须 401 且返回标准 JSON 错误
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/ws?ticket="+ticket, nil))
	if w2.Code != http.StatusUnauthorized {
		t.Fatalf("票据重放应返回 401，实际 %d", w2.Code)
	}
	var body wsErrorEnvelope
	if err := json.Unmarshal(w2.Body.Bytes(), &body); err != nil || body.Code == 0 || body.Message == "" {
		t.Fatalf("票据重放应返回标准 JSON 错误: body=%s", w2.Body.String())
	}
}

// TestAuthWSMissingCredential 无任何凭证时返回标准 JSON 401
func TestAuthWSMissingCredential(t *testing.T) {
	r, _ := setupAuthWSRouter(t, permissiveWSValidator())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ws", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("缺少凭证应返回 401，实际 %d", w.Code)
	}
	var body wsErrorEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Code == 0 || body.Message == "" {
		t.Fatalf("缺少凭证应返回标准 JSON 错误: body=%s", w.Body.String())
	}
}
