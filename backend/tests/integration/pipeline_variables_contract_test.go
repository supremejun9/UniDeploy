package integration

// 流水线全局变量 HTTP 契约（P1-3）：upsert 请求 variables 字段透传持久化，
// 响应回显；字段缺省保留存量（向后兼容），空 key 400

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestPipelineVariablesContract(t *testing.T) {
	server := newTestServer(t)
	appID := createAppAs(t, server, adminTok, fmt.Sprintf("var-contract-%d", time.Now().UnixNano()))

	// 携带 variables 创建
	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+appID+"/pipeline", adminTok, map[string]any{
		"provider": "dag",
		"variables": map[string]string{
			"IMAGE_REF":   "harbor.local/app:v1",
			"DEPLOY_HOST": "192.168.1.10",
		},
	}), http.StatusCreated, 0)
	var pipeline struct {
		ID        string            `json:"id"`
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal(env.Data, &pipeline); err != nil {
		t.Fatalf("响应解析失败: %v", err)
	}
	if pipeline.Variables["IMAGE_REF"] != "harbor.local/app:v1" {
		t.Fatalf("variables 未持久化回显: %v", pipeline.Variables)
	}

	// 不带 variables 更新（旧客户端形态）：存量保留
	env = requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+appID+"/pipeline", adminTok, map[string]any{
		"provider": "dag",
	}), http.StatusOK, 0)
	var kept struct {
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal(env.Data, &kept); err != nil {
		t.Fatalf("响应解析失败: %v", err)
	}
	if kept.Variables["IMAGE_REF"] != "harbor.local/app:v1" {
		t.Fatalf("缺省 variables 误清空存量: %v", kept.Variables)
	}

	// 空 key 400
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+appID+"/pipeline", adminTok, map[string]any{
		"provider":  "dag",
		"variables": map[string]string{"": "x"},
	}), http.StatusBadRequest, 40001)
}
