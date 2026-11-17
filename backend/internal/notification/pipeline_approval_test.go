package notification

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// pipelineApprovalNotice 流水线审批通知测试数据
func pipelineApprovalNotice() *PipelineApprovalNotice {
	return &PipelineApprovalNotice{
		PipelineName: "user-service",
		RunID:        "run-123",
		NodeName:     "approval-1",
		ExpiresAt:    "2026-01-02 15:04:05",
	}
}

// TestPipelineApprovalRequest 三渠道对流水线审批申请的渲染：文案明确是
// 流水线节点审批（区别于部署审批），携带节点/运行/截止/审批人信息
func TestPipelineApprovalRequest(t *testing.T) {
	notice := pipelineApprovalNotice()

	t.Run("dingtalk", func(t *testing.T) {
		var payload map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &payload)
			_, _ = w.Write([]byte(`{"errcode":0}`))
		}))
		defer server.Close()

		notifier := NewDingTalkNotifier(server.URL, "")
		if err := notifier.Send(context.Background(), NotificationPayload{
			Topic:     "pipeline_approval_request",
			Approvers: []string{"lisi"},
			Pipeline:  notice,
		}); err != nil {
			t.Fatalf("发送应成功: %v", err)
		}
		markdown := payload["markdown"].(map[string]any)
		title, _ := markdown["title"].(string)
		text, _ := markdown["text"].(string)
		if !strings.Contains(title, "流水线节点审批") || !strings.Contains(title, "user-service") {
			t.Fatalf("标题应含流水线节点审批与应用名: %s", title)
		}
		for _, keyword := range []string{"approval-1", "run-123", "2026-01-02 15:04:05", "@lisi"} {
			if !strings.Contains(text, keyword) {
				t.Fatalf("内容缺少 %q: %s", keyword, text)
			}
		}
	})

	t.Run("feishu", func(t *testing.T) {
		var payload map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &payload)
			_, _ = w.Write([]byte(`{"code":0}`))
		}))
		defer server.Close()

		notifier := NewFeishuNotifier(server.URL, "")
		if err := notifier.Send(context.Background(), NotificationPayload{
			Topic:     "pipeline_approval_request",
			Approvers: []string{"lisi"},
			Pipeline:  notice,
		}); err != nil {
			t.Fatalf("发送应成功: %v", err)
		}
		card := payload["card"].(map[string]any)
		text := card["elements"].([]any)[0].(map[string]any)["text"].(map[string]any)["content"].(string)
		for _, keyword := range []string{"流水线", "approval-1", "run-123", "lisi"} {
			if !strings.Contains(text, keyword) {
				t.Fatalf("内容缺少 %q: %s", keyword, text)
			}
		}
	})

	t.Run("wecom", func(t *testing.T) {
		var payload map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &payload)
			_, _ = w.Write([]byte(`{"errcode":0}`))
		}))
		defer server.Close()

		notifier := NewWecomNotifier(server.URL)
		if err := notifier.Send(context.Background(), NotificationPayload{
			Topic:     "pipeline_approval_request",
			Approvers: []string{"lisi"},
			Pipeline:  notice,
		}); err != nil {
			t.Fatalf("发送应成功: %v", err)
		}
		markdown := payload["markdown"].(map[string]any)
		content, _ := markdown["content"].(string)
		for _, keyword := range []string{"流水线节点审批", "approval-1", "run-123", "<@lisi>"} {
			if !strings.Contains(content, keyword) {
				t.Fatalf("内容缺少 %q: %s", keyword, content)
			}
		}
	})
}

// TestPipelineApprovalRequestMissingData 流水线通知缺数据必须报错（不可静默发出空消息）
func TestPipelineApprovalRequestMissingData(t *testing.T) {
	notifier := NewDingTalkNotifier("http://unused.example.com", "")
	if err := notifier.Send(context.Background(), NotificationPayload{Topic: "pipeline_approval_request"}); err == nil {
		t.Fatal("缺 Pipeline 数据应报错")
	}
	notifier2 := NewWecomNotifier("http://unused.example.com")
	if err := notifier2.Send(context.Background(), NotificationPayload{Topic: "pipeline_approval_request"}); err == nil {
		t.Fatal("缺 Pipeline 数据应报错")
	}
	notifier3 := NewFeishuNotifier("http://unused.example.com", "")
	if err := notifier3.Send(context.Background(), NotificationPayload{Topic: "pipeline_approval_request"}); err == nil {
		t.Fatal("缺 Pipeline 数据应报错")
	}
}
