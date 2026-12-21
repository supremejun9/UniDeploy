package eventbus

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// NotificationBridge 通知订阅者：把部署/审批事件转写进通知 outbox
// （outbox 表保留给通知），后续可靠派发仍由 OutboxDispatcher 完成。
// 业务写路径不再直接写 outbox，通知成为事件总线的订阅者之一；
// pipeline 事件现状无通知模板，跳过（保持既有通知范围不变）
type NotificationBridge struct {
	outbox *repository.OutboxRepository
}

func NewNotificationBridge(outbox *repository.OutboxRepository) *NotificationBridge {
	return &NotificationBridge{outbox: outbox}
}

func (b *NotificationBridge) Name() string { return "notification" }

// OnEvent 按主题映射转写：approval.requested → 审批申请通知（单级），
// approval.step_requested → 当前步骤审批申请通知（多级链逐级），
// approved/rejected/expired → 审批结果通知，deployment.succeeded/failed →
// 部署终态通知；其余主题忽略
func (b *NotificationBridge) OnEvent(ctx context.Context, evt Event) error {
	// ctx 是分发循环的 15s 限时 ctx；转写只落库（快速），直接沿用
	switch evt.Topic {
	case model.TopicApprovalRequested:
		var payload struct {
			Approvers []string `json:"approvers"`
			MultiStep bool     `json:"multi_step"`
		}
		decodeEventPayload(evt.Payload, &payload)
		if payload.MultiStep {
			// 多级审批链的申请通知由各步 approval.step_requested 承载，
			// 不能把全链审批人并集当成当前待审人提前通知
			return nil
		}
		if err := b.outbox.EnqueueApprovalRequest(ctx, evt.AggregateID, payload.Approvers); err != nil {
			return fmt.Errorf("审批申请通知转写失败: %w", err)
		}
	case model.TopicApprovalStepRequested:
		var payload struct {
			Approvers []string `json:"approvers"`
			Roles     []string `json:"roles"`
		}
		decodeEventPayload(evt.Payload, &payload)
		if err := b.outbox.EnqueueApprovalRequest(ctx, evt.AggregateID, mergeApproverTargets(payload.Approvers, payload.Roles)); err != nil {
			return fmt.Errorf("审批步骤申请通知转写失败: %w", err)
		}
	case model.TopicApprovalApproved, model.TopicApprovalRejected, model.TopicApprovalExpired:
		var payload struct {
			Status  string `json:"status"`
			Comment string `json:"comment"`
		}
		decodeEventPayload(evt.Payload, &payload)
		if payload.Status == "" {
			payload.Status = approvalStatusOfTopic(evt.Topic)
		}
		if err := b.outbox.EnqueueApprovalResult(ctx, evt.AggregateID, payload.Status, payload.Comment); err != nil {
			return fmt.Errorf("审批结果通知转写失败: %w", err)
		}
	case model.TopicDeploymentSucceeded, model.TopicDeploymentFailed, model.TopicDeploymentRolledBack:
		if err := b.outbox.EnqueueDeploymentStatus(ctx, evt.AggregateID); err != nil {
			return fmt.Errorf("部署终态通知转写失败: %w", err)
		}
	}
	return nil
}

// mergeApproverTargets 步骤审批人 = 指名成员 + 角色并集去重（保持顺序）
func mergeApproverTargets(users, roles []string) []string {
	seen := make(map[string]struct{}, len(users)+len(roles))
	out := make([]string, 0, len(users)+len(roles))
	for _, list := range [][]string{users, roles} {
		for _, item := range list {
			if item == "" {
				continue
			}
			if _, dup := seen[item]; dup {
				continue
			}
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	return out
}

func approvalStatusOfTopic(topic string) string {
	switch topic {
	case model.TopicApprovalApproved:
		return model.ApprovalStatusApproved
	case model.TopicApprovalExpired:
		return model.ApprovalStatusExpired
	default:
		return model.ApprovalStatusRejected
	}
}

// decodeEventPayload JSONValue → 结构体（解析失败静默为空值，转写方自行兜底）
func decodeEventPayload(payload model.JSONValue, target any) {
	if payload == nil {
		return
	}
	buf, err := json.Marshal(map[string]any(payload))
	if err != nil {
		return
	}
	_ = json.Unmarshal(buf, target)
}
