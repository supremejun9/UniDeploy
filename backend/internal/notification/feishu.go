package notification

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/netguard"
	"github.com/unideploy/unideploy/pkg/rt"
)

const feishuHTTPTimeout = 10 * time.Second

// FeishuNotifier 飞书群机器人（自定义机器人 Webhook）
type FeishuNotifier struct {
	WebhookURL  string
	Secret      string
	ExternalURL string
	client      *http.Client
}

func NewFeishuNotifier(webhookURL string, secret string) *FeishuNotifier {
	return &FeishuNotifier{
		WebhookURL: webhookURL,
		Secret:     secret,
		client:     netguard.NewClient(feishuHTTPTimeout),
	}
}

// sign 计算飞书加签：HMAC-SHA256(key=timestamp\nsecret, msg="") 再 base64
func (f *FeishuNotifier) sign() (ts string, sign string, err error) {
	if f.Secret == "" {
		return "", "", nil
	}
	ts = strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(ts+"\n"+f.Secret))
	if _, err := mac.Write([]byte{}); err != nil {
		return "", "", fmt.Errorf("feishu 加签失败: %w", err)
	}
	return ts, base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}

// Send 按载荷主题发送飞书通知：
// 编码失败 / 加签失败 / 网络错误 / HTTP 非 200 / 业务 code 非 0 均返回 error
func (f *FeishuNotifier) Send(ctx context.Context, payload NotificationPayload) error {
	baseURL := effectiveExternalURL(f.ExternalURL, payload.ExternalURL)
	if payload.Topic == model.OutboxTopicPostDeployWatch || payload.PostDeployWatch != nil {
		if payload.PostDeployWatch == nil {
			return fmt.Errorf("feishu 通知缺少发版观察窗告警数据 (topic=%s)", payload.Topic)
		}
		return f.send(ctx, feishuPostDeployWatchCard(*payload.PostDeployWatch, baseURL))
	}
	if payload.Deployment == nil {
		// 流水线审批 / 漂移旁路 / 凭证到期通知无部署记录，按各自维度渲染
		switch {
		case payload.Pipeline != nil:
			card := attachFeishuDeepLink(f.pipelineApprovalRequestCard(payload.Pipeline, payload.Approvers), baseURL, payload)
			return f.send(ctx, card)
		case payload.Drift != nil:
			card := attachFeishuDeepLink(f.driftBypassCard(payload.Drift, payload.Approvers), baseURL, payload)
			return f.send(ctx, card)
		case payload.CredentialExpiry != nil:
			card := attachFeishuDeepLink(f.credentialExpiryCard(payload.CredentialExpiry), baseURL, payload)
			return f.send(ctx, card)
		}
		if payload.Topic == model.OutboxTopicCredentialExpiry {
			return fmt.Errorf("feishu 通知缺少凭证到期数据 (topic=%s)", payload.Topic)
		}
		return fmt.Errorf("feishu 通知缺少部署记录 (topic=%s)", payload.Topic)
	}
	var card map[string]any
	switch payload.Topic {
	case model.OutboxTopicApprovalRequest:
		card = f.approvalRequestCard(payload.Approvers, payload.Deployment)
	case model.OutboxTopicApprovalResult:
		card = f.approvalResultCard(payload.Deployment, payload.Status, payload.Comment)
	case model.OutboxTopicDeploymentStatus:
		card = f.deploymentStatusCard(payload.Deployment)
	default:
		return fmt.Errorf("feishu 通知未知主题: %s", payload.Topic)
	}
	card = attachFeishuDeepLink(card, baseURL, payload)
	return f.send(ctx, card)
}

// SendPostDeployWatchAlert 发送发版后 5 分钟稳定观察窗异常高优先级卡片告警（红色标题 + 一键回滚按钮）。
func (f *FeishuNotifier) SendPostDeployWatchAlert(ctx context.Context, notice PostDeployWatchNotice) error {
	card := feishuPostDeployWatchCard(notice, f.ExternalURL)
	return f.send(ctx, card)
}

func (f *FeishuNotifier) send(ctx context.Context, card map[string]any) error {
	payload := map[string]any{
		"msg_type": "interactive",
		"card":     card,
	}
	ts, sign, err := f.sign()
	if err != nil {
		return err
	}
	if sign != "" {
		payload["timestamp"] = ts
		payload["sign"] = sign
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("feishu 通知编码失败: %w", err)
	}
	// Webhook 幂等（重复消息可接受），网络抖动/临时性失败带退避重试；
	// 重试穷尽后错误继续上抛，由调用方决定失败处置
	return rt.Do(ctx, 3, 500*time.Millisecond, func() error {
		return f.post(ctx, body)
	})
}

func (f *FeishuNotifier) post(ctx context.Context, body []byte) error {
	// SSRF 拦截属配置错误，不进入网络错误重试
	if err := netguard.ValidateURL(f.WebhookURL); err != nil {
		return fmt.Errorf("feishu 通知目标被拒绝: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("feishu 通知构造请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		// 重定向/拨号层的 SSRF 拦截同样经 url.Error 返回，属配置错误不重试
		if !errors.Is(err, netguard.ErrNotAllowed) && rt.RetryableTransport(err) {
			return rt.Mark(fmt.Errorf("feishu 通知网络错误: %w", err))
		}
		return fmt.Errorf("feishu 通知网络错误: %w", err)
	}
	defer resp.Body.Close()
	if rt.RetryableStatus(resp.StatusCode) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
		return rt.Mark(fmt.Errorf("feishu webhook HTTP %d", resp.StatusCode))
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("feishu webhook HTTP %d: %s", resp.StatusCode, truncateBody(data))
	}
	var result struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return fmt.Errorf("feishu webhook 响应解析失败: %w", err)
	}
	if result.Code != 0 {
		return fmt.Errorf("feishu webhook 拒绝: code=%d msg=%s", result.Code, result.Msg)
	}
	return nil
}

// feishuCard 构造飞书消息卡片
func feishuCard(headerTitle string, headerColor string, lines []string) map[string]any {
	elements := make([]any, 0, 1)
	markdown := ""
	for _, line := range lines {
		markdown += line + "\n"
	}
	elements = append(elements, map[string]any{
		"tag": "div",
		"text": map[string]any{
			"tag":     "lark_md",
			"content": strings.TrimRight(markdown, "\n"),
		},
	})
	return map[string]any{
		"header": map[string]any{
			"title": map[string]any{
				"tag":     "plain_text",
				"content": headerTitle,
			},
			"template": headerColor,
		},
		"elements": elements,
	}
}

// approvalRequestCard 审批申请卡片
func (f *FeishuNotifier) approvalRequestCard(approvers []string, deployment *model.DeploymentRecord) map[string]any {
	mentions := make([]string, 0, len(approvers))
	for _, name := range approvers {
		mentions = append(mentions, "<at id="+name+"></at>")
	}
	return feishuCard(
		"【审批待处理】申请部署 "+deployment.AppName()+" @ "+deployment.EnvName(),
		"orange",
		[]string{
			fmt.Sprintf("**应用:** %s  **镜像:** %s", deployment.AppName(), deployment.ImageTag),
			fmt.Sprintf("**环境:** %s  **发起人:** %s", deployment.EnvName(), deployment.Operator),
			"**审批人:** " + strings.Join(mentions, " "),
			"请前往 UniDeploy 平台「待审批」处理。",
		},
	)
}

// pipelineApprovalRequestCard 流水线审批节点申请卡片：文案明确是 DAG 流水线
// 节点审批（而非部署审批），审批人在运行详情页处理
func (f *FeishuNotifier) pipelineApprovalRequestCard(n *PipelineApprovalNotice, approvers []string) map[string]any {
	mentions := make([]string, 0, len(approvers))
	for _, name := range approvers {
		mentions = append(mentions, "<at id="+name+"></at>")
	}
	return feishuCard(
		"【审批待处理】流水线节点审批 "+n.PipelineName,
		"orange",
		[]string{
			fmt.Sprintf("**流水线:** %s  **节点:** %s", n.PipelineName, n.NodeName),
			fmt.Sprintf("**运行:** %s  **截止:** %s", n.RunID, n.ExpiresAt),
			"**审批人:** " + strings.Join(mentions, " "),
			"请前往 UniDeploy 平台流水线运行详情页处理。",
		},
	)
}

// driftBypassCard 漂移旁路写入归因卡片（@负责人）
func (f *FeishuNotifier) driftBypassCard(n *DriftBypassNotice, owners []string) map[string]any {
	mentions := make([]string, 0, len(owners))
	for _, name := range owners {
		mentions = append(mentions, "<at id="+name+"></at>")
	}
	return feishuCard(
		"【漂移归因】旁路写入 "+n.Application,
		"red",
		[]string{
			fmt.Sprintf("**应用:** %s  **环境:** %s", n.Application, n.Environment),
			fmt.Sprintf("**命名空间:** %s  **平台应用:** %s", n.Namespace, n.PlatformApp),
			fmt.Sprintf("**嫌疑写入者:** %s（%s）  **写入时间:** %s", n.Manager, n.Operation, n.WriteTime),
			"**改动字段:** " + strings.Join(n.Fields, ", "),
			"**负责人:** " + strings.Join(mentions, " "),
			"请确认：变更保留请到仪表盘「GitOps 漂移」回填 Git；误操作请尽快恢复。",
		},
	)
}

// approvalResultCard 审批结果
func (f *FeishuNotifier) approvalResultCard(deployment *model.DeploymentRecord, status string, comment string) map[string]any {
	title := "【审批结果】部署申请已通过"
	color := "green"
	if status == string(model.ApprovalStatusExpired) {
		title = "【审批结果】审批已超时"
		color = "red"
	} else if status == string(model.ApprovalStatusRejected) || deployment.Status == model.DeploymentStatusRejected {
		title = "【审批结果】部署申请被拒绝"
		color = "red"
	}
	lines := []string{
		fmt.Sprintf("**应用:** %s  **镜像:** %s", deployment.AppName(), deployment.ImageTag),
		fmt.Sprintf("**环境:** %s  **发起人:** %s", deployment.EnvName(), deployment.Operator),
	}
	if comment != "" {
		lines = append(lines, "**审批意见:** "+comment)
	}
	return feishuCard(title+" "+deployment.AppName(), color, lines)
}

// deploymentStatusCard 部署终态通知
func (f *FeishuNotifier) deploymentStatusCard(deployment *model.DeploymentRecord) map[string]any {
	title := "【部署通知】"
	color := "blue"
	switch deployment.Status {
	case model.DeploymentStatusSuccess:
		title += "部署成功"
		color = "green"
	case model.DeploymentStatusFailed:
		title += "部署失败"
		color = "red"
	case model.DeploymentStatusRollback:
		title += "已回滚"
		color = "orange"
	case model.DeploymentStatusRejected:
		title += "部署申请被拒绝"
		color = "grey"
	}
	return feishuCard(title+" "+deployment.AppName(), color, []string{
		fmt.Sprintf("**应用:** %s  **镜像:** %s", deployment.AppName(), deployment.ImageTag),
		fmt.Sprintf("**环境:** %s  **发起人:** %s", deployment.EnvName(), deployment.Operator),
	})
}

// credentialExpiryCard 基础设施凭证到期预警卡片
func (f *FeishuNotifier) credentialExpiryCard(n *CredentialExpiryNotice) map[string]any {
	title := "【凭证预警】凭证即将到期 " + n.Name
	color := "orange"
	statusLine := fmt.Sprintf("**状态:** 剩余 %d 天", n.DaysRemaining)
	if n.Expired {
		title = "【凭证预警】凭证已过期 " + n.Name
		color = "red"
		statusLine = "**状态:** 已过期"
	}
	return feishuCard(title, color, []string{
		fmt.Sprintf("**资源类型:** %s  **名称:** %s", n.ResourceType, n.Name),
		fmt.Sprintf("**到期时间:** %s", n.ExpiresAt),
		statusLine,
		"请及时前往 UniDeploy 平台「系统设置」更新凭证，避免影响发布与拉取。",
	})
}

func attachFeishuDeepLink(card map[string]any, baseURL string, payload NotificationPayload) map[string]any {
	label, link := resolveDeepLink(baseURL, payload)
	if link == "" {
		return card
	}
	return appendFeishuCardLink(card, label, link)
}

func appendFeishuCardLink(card map[string]any, label, link string) map[string]any {
	if card == nil || link == "" {
		return card
	}
	elements, _ := card["elements"].([]any)
	if len(elements) > 0 {
		if first, ok := elements[0].(map[string]any); ok {
			if textObj, ok := first["text"].(map[string]any); ok {
				if content, ok := textObj["content"].(string); ok {
					textObj["content"] = content + fmt.Sprintf("\n[%s](%s)", label, link)
				}
			}
		}
	}
	elements = append(elements, map[string]any{
		"tag": "action",
		"actions": []any{
			map[string]any{
				"tag":  "button",
				"text": map[string]any{"tag": "plain_text", "content": label},
				"type": "primary",
				"url":  link,
			},
		},
	})
	card["elements"] = elements
	return card
}
