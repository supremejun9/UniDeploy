package argocd

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"

	"github.com/unideploy/unideploy/internal/model"
)

// WebhookEvent 是 ArgoCD Webhook 的解析结果。
// 支持两种 Payload 形态：
//  1. 事件包装形式: {"type": "ApplicationStatusChanged", "application": { ...Application 对象... }}
//  2. Application 对象直接作为请求体
//
// Application 对象中至少包含 metadata.name 与 status.health.status / status.sync.status。
type WebhookEvent struct {
	Type        string
	Application string
	Health      string
	Sync        string
}

type webhookPayload struct {
	Type        string            `json:"type"`
	Application *webhookAppRef    `json:"application"`
	AppName     string            `json:"app_name"`
	App         *webhookAppRef    `json:"app"`
	Health      *webhookStatus    `json:"health"`
	Sync        *webhookStatus    `json:"sync"`
	Status      *webhookAppStatus `json:"status"`
	Metadata    *struct {
		Name string `json:"name"`
	} `json:"metadata"`
}

type webhookAppRef struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Status *webhookAppStatus `json:"status"`
}

type webhookAppStatus struct {
	Health *webhookStatus `json:"health"`
	Sync   *webhookStatus `json:"sync"`
}

type webhookStatus struct {
	Status string `json:"status"`
}

// ParseWebhookPayload 解析 ArgoCD Webhook 请求体，提取应用名称与健康/同步状态。
func ParseWebhookPayload(body []byte) (*WebhookEvent, error) {
	var payload webhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("解析 Webhook Payload 失败: %w", err)
	}

	event := &WebhookEvent{Type: payload.Type}
	switch {
	case payload.Application != nil:
		event.Application = payload.Application.Metadata.Name
		if payload.Application.Status != nil {
			event.Health = statusOf(payload.Application.Status.Health)
			event.Sync = statusOf(payload.Application.Status.Sync)
		}
	case payload.App != nil:
		event.Application = payload.App.Metadata.Name
		if payload.App.Status != nil {
			event.Health = statusOf(payload.App.Status.Health)
			event.Sync = statusOf(payload.App.Status.Sync)
		}
	case payload.Metadata != nil:
		event.Application = payload.Metadata.Name
		if payload.Status != nil {
			event.Health = statusOf(payload.Status.Health)
			event.Sync = statusOf(payload.Status.Sync)
		}
	default:
		// 顶层直接携带 status 的扁平结构
		if payload.Status != nil || (payload.Health != nil && payload.Sync != nil) {
			health := statusOf(payload.Health)
			sync := statusOf(payload.Sync)
			if health != "" {
				event.Health = health
			}
			event.Sync = sync
		}
		if payload.AppName != "" {
			event.Application = payload.AppName
		}
	}

	if event.Application == "" {
		return nil, fmt.Errorf("Webhook Payload 缺少 Application 名称")
	}
	if event.Health == "" {
		event.Health = "Unknown"
	}
	if event.Sync == "" {
		event.Sync = "Unknown"
	}
	return event, nil
}

func statusOf(s *webhookStatus) string {
	if s == nil {
		return ""
	}
	return s.Status
}

// ValidateWebhookToken 校验 X-ArgoCD-Webhook-Token 请求头
func ValidateWebhookToken(header string, expected string) bool {
	if expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(header), []byte(expected)) == 1
}

// IsTerminalArgoStatus 返回该 ArgoCD 状态组合对应的部署终态：
// Healthy+Synced → success，Degraded → failed；非终态返回空字符串。
// 终态判定唯一权威为 model.IsTerminal，此处仅做部署状态映射
func IsTerminalArgoStatus(health string, sync string) string {
	if !model.IsTerminal(health, sync) {
		return ""
	}
	if health == model.ArgoHealthDegraded {
		return model.DeploymentStatusFailed
	}
	return model.DeploymentStatusSuccess
}
