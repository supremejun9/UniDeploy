package eventbus

import (
	"context"
	"fmt"

	"github.com/unideploy/unideploy/internal/model"
)

// EnsurePoller 部署轮询拉起入口（由 *service.DeploymentService 实现，经
// 小接口注入避免本包直接依赖 service）
type EnsurePoller interface {
	EnsurePolling(ctx context.Context, deploymentID string) error
}

// DeploymentPollSubscriber 部署轮询订阅者（D8 轮询收敛 leader 单点）：
// 多副本下请求副本经 SetPollingGate 不本地拉起部署轮询，由 leader 消费
// 部署事件幂等拉起——分发循环仅 leader 启动，订阅天然单点。事件链路延迟
// 最多让终态收敛慢一拍，正确性由条件写 UpdateStatusIfActive 兜底
type DeploymentPollSubscriber struct {
	deploys EnsurePoller
}

func NewDeploymentPollSubscriber(deploys EnsurePoller) *DeploymentPollSubscriber {
	return &DeploymentPollSubscriber{deploys: deploys}
}

func (s *DeploymentPollSubscriber) Name() string { return "deployment-poll" }

// OnEvent 在途部署事件（created/rolled_back）→ 幂等拉起轮询；创建即审批的
// 记录亦经此入口在审批通过执行时补齐轮询。拉起失败返回 error 触发整条
// 事件退避重试（轮询丢失会让记录悬挂，重试是正确性手段而非优化）
func (s *DeploymentPollSubscriber) OnEvent(ctx context.Context, evt Event) error {
	switch evt.Topic {
	case model.TopicDeploymentCreated, model.TopicDeploymentStarted, model.TopicDeploymentRolledBack, model.TopicDeploymentSynced:
	default:
		return nil
	}
	deploymentID, _ := evt.Payload["deployment_id"].(string)
	if deploymentID == "" {
		// payload 异常不触发重试：记录本体已落库，轮询由 RecoverActiveDeployments 兜底
		return nil
	}
	if err := s.deploys.EnsurePolling(ctx, deploymentID); err != nil {
		return fmt.Errorf("部署轮询拉起失败: %w", err)
	}
	return nil
}
