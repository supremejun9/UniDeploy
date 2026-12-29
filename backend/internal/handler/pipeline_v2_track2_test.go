package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestExtractArgoCDWebhookMetaAndGitOpsInstantSync(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// 1. §5.5 Guardrail ④: 提取 metadata.labels["unideploy.io/environment-id"] 与 spec.source.repoURL
	argoBody := []byte(`{
		"type": "ApplicationStatusChanged",
		"application": {
			"metadata": {
				"name": "order-dev",
				"labels": {"unideploy.io/environment-id": "env-uuid-dev"}
			},
			"spec": {
				"source": {
					"repoURL": "https://gitlab.example.com/devops/gitops-config.git",
					"path": "envs/dev/order",
					"targetRevision": "main"
				}
			},
			"status": {
				"health": {"status": "Healthy"},
				"sync": {"status": "Synced"}
			}
		}
	}`)
	meta := extractArgoCDWebhookMeta(argoBody)
	if meta.EnvironmentID != "env-uuid-dev" ||
		meta.RepoURL != "https://gitlab.example.com/devops/gitops-config.git" ||
		meta.Path != "envs/dev/order" ||
		meta.TargetRevision != "main" {
		t.Fatalf("extractArgoCDWebhookMeta 提取结果不符: %+v", meta)
	}

	// 2. HasGitOpsEnvPath 路径识别
	if !HasGitOpsEnvPath([]string{"README.md", "envs/uat/payment/kustomization.yaml"}) {
		t.Fatal("标准 envs/<env>/<app>/kustomization.yaml 应命中 GitOps 变更路径")
	}
	if HasGitOpsEnvPath([]string{"services/order/main.go", "envs/README.md"}) {
		t.Fatal("非标准 4 段 envs/<env>/<app>/<file> 路径不应误命中")
	}

	// 3. POST /api/v1/webhooks/gitops 签名校验与即时异步同步触发
	wh := NewWebhookHandler(nil, "argo-secret")
	wh.SetGitWebhookSecret("gitops-secret")
	var syncFired atomic.Int32
	done := make(chan struct{}, 1)
	wh.SetOnGitOpsRepoPush(func(_ context.Context) {
		syncFired.Add(1)
		select {
		case done <- struct{}{}:
		default:
		}
	})

	r := gin.New()
	r.POST("/api/v1/webhooks/gitops", wh.GitOps)

	payload := []byte(`{
		"object_kind": "push",
		"ref": "refs/heads/main",
		"after": "abcdef123456",
		"commits": [{"id": "c1", "modified": ["envs/dev/order-service/kustomization.yaml"]}],
		"project": {"git_http_url": "https://gitlab.example.com/devops/gitops-config.git"}
	}`)
	mac := hmac.New(sha256.New, []byte("gitops-secret"))
	mac.Write(payload)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/gitops", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Signature-256", sig)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("GitOps Webhook status = %d, body = %s", w.Code, w.Body.String())
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("预期异步触发 onGitOpsRepoPush 超时")
	}
	if syncFired.Load() != 1 {
		t.Fatalf("onGitOpsRepoPush 应被触发 1 次，实际 %d", syncFired.Load())
	}
}
