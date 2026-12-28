package notification

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/netguard"
)

const wecomHTTPTimeout = 10 * time.Second

// WecomNotifier 企业微信群机器人（Markdown 消息）
type WecomNotifier struct {
	WebhookURL  string
	ExternalURL string
	client      *http.Client
}

func NewWecomNotifier(webhookURL string) *WecomNotifier {
	return &WecomNotifier{
		WebhookURL: webhookURL,
		client:     netguard.NewClient(wecomHTTPTimeout),
	}
}

// Send 按载荷主题发送企业微信通知：
// 编码失败 / 网络错误 / HTTP 非 200 / 业务 errcode 非 0 均返回 error
func (w *WecomNotifier) Send(ctx context.Context, payload NotificationPayload) error {
	baseURL := effectiveExternalURL(w.ExternalURL, payload.ExternalURL)
	if payload.Topic == model.OutboxTopicPostDeployWatch || payload.PostDeployWatch != nil {
		if payload.PostDeployWatch == nil {
			return fmt.Errorf("wecom 通知缺少发版观察窗告警数据 (topic=%s)", payload.Topic)
		}
		return w.send(ctx, wecomPostDeployWatchContent(*payload.PostDeployWatch, baseURL), payload.Approvers)
	}
	if payload.Deployment == nil {
		// 流水线审批 / 漂移旁路 / 凭证到期通知无部署记录，按各自维度渲染
		switch {
		case payload.Pipeline != nil:
			content := appendMarkdownDeepLink(w.pipelineApprovalRequestContent(payload.Pipeline), baseURL, payload)
			return w.send(ctx, content, payload.Approvers)
		case payload.Drift != nil:
			content := appendMarkdownDeepLink(w.driftBypassContent(payload.Drift), baseURL, payload)
			return w.send(ctx, content, payload.Approvers)
		case payload.CredentialExpiry != nil:
			content := appendMarkdownDeepLink(w.credentialExpiryContent(payload.CredentialExpiry), baseURL, payload)
			return w.send(ctx, content, payload.Approvers)
		}
		if payload.Topic == model.OutboxTopicCredentialExpiry {
			return fmt.Errorf("wecom 通知缺少凭证到期数据 (topic=%s)", payload.Topic)
		}
		return fmt.Errorf("wecom 通知缺少部署记录 (topic=%s)", payload.Topic)
	}
	var content string
	var mentioned []string
	switch payload.Topic {
	case model.OutboxTopicApprovalRequest:
		content = fmt.Sprintf("## 【审批待处理】申请部署\n>%s\n\n请前往 UniDeploy 平台「待审批」处理。",
			w.wecomSummary(payload.Deployment))
		mentioned = payload.Approvers
	case model.OutboxTopicApprovalResult:
		content = w.approvalResultContent(payload.Deployment, payload.Status, payload.Comment)
	case model.OutboxTopicDeploymentStatus:
		content = w.deploymentStatusContent(payload.Deployment)
	default:
		return fmt.Errorf("wecom 通知未知主题: %s", payload.Topic)
	}
	content = appendMarkdownDeepLink(content, baseURL, payload)
	return w.send(ctx, content, mentioned)
}

// SendPostDeployWatchAlert 发送发版后 5 分钟稳定观察窗异常高优先级告警（含回滚深链）。
func (w *WecomNotifier) SendPostDeployWatchAlert(ctx context.Context, notice PostDeployWatchNotice) error {
	content := wecomPostDeployWatchContent(notice, w.ExternalURL)
	return w.send(ctx, content, nil)
}

func (w *WecomNotifier) send(ctx context.Context, content string, mentioned []string) error {
	// 企业微信 markdown 支持 <@userid> 提醒成员；用户名与企微 userid 一致时生效
	for _, name := range mentioned {
		content += fmt.Sprintf("\n<@%s>", name)
	}
	payload := map[string]any{
		"msgtype":  "markdown",
		"markdown": map[string]any{"content": content},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("wecom 通知编码失败: %w", err)
	}
	if err := netguard.ValidateURL(w.WebhookURL); err != nil {
		return fmt.Errorf("wecom 通知目标被拒绝: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("wecom 通知构造请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return fmt.Errorf("wecom 通知网络错误: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("wecom webhook HTTP %d: %s", resp.StatusCode, truncateBody(data))
	}
	var result struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return fmt.Errorf("wecom webhook 响应解析失败: %w", err)
	}
	if result.ErrCode != 0 {
		return fmt.Errorf("wecom webhook 拒绝: errcode=%d errmsg=%s", result.ErrCode, result.ErrMsg)
	}
	return nil
}

// pipelineApprovalRequestContent 流水线审批节点申请通知：文案明确是 DAG 流水线
// 节点审批（而非部署审批），审批人在运行详情页处理
func (w *WecomNotifier) pipelineApprovalRequestContent(n *PipelineApprovalNotice) string {
	return fmt.Sprintf("## 【审批待处理】流水线节点审批\n>**流水线:** %s\n**节点:** %s\n**运行:** %s\n**截止:** %s\n\n请前往 UniDeploy 平台流水线运行详情页处理。",
		n.PipelineName, n.NodeName, n.RunID, n.ExpiresAt)
}

// driftBypassContent 漂移旁路写入归因通知：点出嫌疑写入者与改动字段，
// 引导负责人走回填或恢复；owners 非空时由 send 追加 <@userid> 提醒
func (w *WecomNotifier) driftBypassContent(n *DriftBypassNotice) string {
	platform := n.PlatformApp
	if platform == "" {
		platform = "未登记（请确认归属或完成接管登记）"
	}
	fields := strings.Join(n.Fields, ", ")
	if fields == "" {
		fields = "—"
	}
	return fmt.Sprintf("## 【漂移归因】检测到旁路写入\n>**应用:** %s\n**环境:** %s\n**命名空间:** %s\n**平台应用:** %s\n**嫌疑写入者:** %s（%s）\n**写入时间:** %s\n**改动字段:** %s\n\n集群状态已偏离 Git 期望配置，请应用负责人确认：变更保留请到仪表盘「GitOps 漂移」回填 Git；误操作请尽快恢复。",
		n.Application, n.Environment, n.Namespace, platform, n.Manager, n.Operation, n.WriteTime, fields)
}

func (w *WecomNotifier) wecomSummary(deployment *model.DeploymentRecord) string {
	return fmt.Sprintf("**应用:** %s\n**镜像:** %s\n**环境:** %s\n**发起人:** %s",
		deployment.AppName(), deployment.ImageTag,
		deployment.EnvName(), deployment.Operator)
}

// approvalResultContent 审批结果
func (w *WecomNotifier) approvalResultContent(deployment *model.DeploymentRecord, status string, comment string) string {
	title := "【审批结果】部署申请已通过"
	if status == string(model.ApprovalStatusExpired) {
		title = "【审批结果】审批已超时"
	} else if status == string(model.ApprovalStatusRejected) || deployment.Status == model.DeploymentStatusRejected {
		title = "【审批结果】部署申请被拒绝"
	}
	content := fmt.Sprintf("## %s\n>%s", title, w.wecomSummary(deployment))
	if strings.TrimSpace(comment) != "" {
		content += fmt.Sprintf("\n**审批意见:** %s", comment)
	}
	return content
}

// deploymentStatusContent 部署终态
func (w *WecomNotifier) deploymentStatusContent(deployment *model.DeploymentRecord) string {
	title := "【部署通知】"
	switch deployment.Status {
	case model.DeploymentStatusSuccess:
		title += "部署成功"
	case model.DeploymentStatusFailed:
		title += "部署失败"
	case model.DeploymentStatusRollback:
		title += "已回滚"
	case model.DeploymentStatusRejected:
		title += "部署申请被拒绝"
	default:
		title += "状态更新"
	}
	return fmt.Sprintf("## %s\n>%s", title, w.wecomSummary(deployment))
}

// credentialExpiryContent 基础设施凭证到期预警
func (w *WecomNotifier) credentialExpiryContent(n *CredentialExpiryNotice) string {
	title := "【凭证预警】凭证即将到期"
	statusLine := fmt.Sprintf("剩余 **%d** 天", n.DaysRemaining)
	if n.Expired {
		title = "【凭证预警】凭证已过期"
		statusLine = "已过期"
	}
	return fmt.Sprintf("## %s\n>**资源类型:** %s\n**名称:** %s\n**到期时间:** %s\n**状态:** %s\n\n请及时前往 UniDeploy 平台「系统设置」更新凭证，避免影响发布与拉取。",
		title, n.ResourceType, n.Name, n.ExpiresAt, statusLine)
}
