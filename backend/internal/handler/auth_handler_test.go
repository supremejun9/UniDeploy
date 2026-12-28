package handler

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/config"
)

func boolPtr(v bool) *bool { return &v }

// TestAuthHandlerCookieSecure 验证 Contract P0-2：
// 1) 未配置 COOKIE_SECURE 时，明文 HTTP Compose（即使 APP_MODE=release）不下发 Secure Cookie，避免 401 登录死循环；
// 2) 通过 TLS / X-Forwarded-Proto: https / FRONTEND_URL=https:// 访问时自动下发 Secure=true；
// 3) 显式 COOKIE_SECURE=true/false 优先覆盖动态判定。
func TestAuthHandlerCookieSecure(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name           string
		cookieSecure   *bool
		frontendURL    string
		forwardedProto string
		withTLS        bool
		wantSecure     bool
	}{
		{
			name:        "release plain-HTTP compose defaults Secure=false",
			frontendURL: "http://10.10.1.25:8080",
			wantSecure:  false,
		},
		{
			name:           "HTTPS via X-Forwarded-Proto gets Secure=true",
			frontendURL:    "http://localhost:5173",
			forwardedProto: "https",
			wantSecure:     true,
		},
		{
			name:           "HTTPS via X-Forwarded-Proto chain gets Secure=true",
			frontendURL:    "http://localhost:5173",
			forwardedProto: "https, http",
			wantSecure:     true,
		},
		{
			name:        "HTTPS via FRONTEND_URL gets Secure=true",
			frontendURL: "https://unideploy.uat.bitv-ex.com",
			wantSecure:  true,
		},
		{
			name:        "direct TLS connection gets Secure=true",
			frontendURL: "http://localhost:5173",
			withTLS:     true,
			wantSecure:  true,
		},
		{
			name:         "explicit COOKIE_SECURE=true overrides plain HTTP",
			cookieSecure: boolPtr(true),
			frontendURL:  "http://10.10.1.25:8080",
			wantSecure:   true,
		},
		{
			name:           "explicit COOKIE_SECURE=false overrides HTTPS",
			cookieSecure:   boolPtr(false),
			frontendURL:    "https://unideploy.uat.bitv-ex.com",
			forwardedProto: "https",
			withTLS:        true,
			wantSecure:     false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				Server: config.ServerConfig{
					Mode:         "release",
					CookieSecure: tc.cookieSecure,
				},
				JWT:    config.JWTConfig{TTL: time.Hour},
				OAuth2: config.OAuth2Config{FrontendURL: tc.frontendURL},
			}
			h := NewAuthHandler(cfg, nil)

			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/login", nil)
			if tc.forwardedProto != "" {
				req.Header.Set("X-Forwarded-Proto", tc.forwardedProto)
			}
			if tc.withTLS {
				req.TLS = &tls.ConnectionState{}
			}
			c.Request = req

			h.setSessionCookie(c, "jwt-token-sample")
			cookies := w.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("expected 1 Set-Cookie, got %d", len(cookies))
			}
			if cookies[0].Secure != tc.wantSecure {
				t.Fatalf("setSessionCookie Secure = %v, want %v", cookies[0].Secure, tc.wantSecure)
			}
			if !cookies[0].HttpOnly {
				t.Fatalf("session cookie must always be HttpOnly")
			}

			// clearSessionCookie 必须保持同一 Secure 口径
			w2 := httptest.NewRecorder()
			c2, _ := gin.CreateTestContext(w2)
			c2.Request = req
			h.clearSessionCookie(c2)
			cookies2 := w2.Result().Cookies()
			if len(cookies2) != 1 || cookies2[0].Secure != tc.wantSecure {
				t.Fatalf("clearSessionCookie Secure mismatch: %+v want %v", cookies2, tc.wantSecure)
			}
		})
	}
}
