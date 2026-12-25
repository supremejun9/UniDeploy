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
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/netguard"
	"github.com/unideploy/unideploy/pkg/rt"
)

const dingtalkHTTPTimeout = 10 * time.Second

// DingTalkNotifier 钉钉群机器人（自定义机器人 Webhook）
type DingTalkNotifier struct {
	WebhookURL  string
	Secret      string
	ExternalURL string
	client      *http.Client
}

func NewDingTalkNotifier(webhookURL string, secret string) *DingTalkNotifier {
	return &DingTalkNotifier{
		WebhookURL: webhookURL,
		Secret:     secret,
		client:     netguard.NewClient(dingtalkHTTPTimeout),
	}
}

// sign 计算钉钉加签参数（timestamp\nsecret 的 HMAC-SHA256 base64）
func (d *DingTalkNotifier) sign() (string, string) {
	if d.Secret == "" {
		return "", ""
	}
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(d.Secret))
	if _, err := mac.Write([]byte(ts + "\n" + d.Secret)); err != nil {
		return "", ""
	}
	return ts, url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
}

// Send 按载荷主题发送钉钉通知：
// 编码失败 / 网络错误 / HTTP 非 200 / 业务 errcode 非 0 均返回 error
func (d *DingTalkNotifier) Send(ctx context.Context, payload NotificationPayload) error {
	baseURL := effectiveExternalURL(d.ExternalURL, payload.ExternalURL)
	if payload.Topic == model.OutboxTopicPostDeployWatch || payload.PostDeployWatch != nil {
		if payload.PostDeployWatch == nil {
			return fmt.Errorf("dingtalk 通知缺少发版观察窗告警数据 (topic=%s)", payload.Topic)
		}
		return d.send(ctx, dingTalkPostDeployWatchMsg(*payload.PostDeployWatch, baseURL))
	}
	if payload.Deployment == nil {
		// 流水线审批 / 漂移旁路 / 凭证到期通知无部署记录，按各自维度渲染
		switch {
		case payload.Pipeline != nil:
			msg := attachDingTalkDeepLink(d.pipelineApprovalRequestMsg(payload.Pipeline, payload.Approvers), baseURL, payload)
			return d.send(ctx, msg)
		case payload.Drift != nil:
			msg := attachDingTalkDeepLink(d.driftBypassMsg(payload.Drift, payload.Approvers), baseURL, payload)
			return d.send(ctx, msg)
		case payload.CredentialExpiry != nil:
			msg := attachDingTalkDeepLink(d.credentialExpiryMsg(payload.CredentialExpiry), baseURL, payload)
			return d.send(ctx, msg)
		}
		if payload.Topic == model.OutboxTopicCredentialExpiry {
			return fmt.Errorf("dingtalk 通知缺少凭证到期数据 (topic=%s)", payload.Topic)
		}
		return fmt.Errorf("dingtalk 通知缺少部署记录 (topic=%s)", payload.Topic)
	}
	var msg map[string]any
	switch payload.Topic {
	case model.OutboxTopicApprovalRequest:
		msg = d.approvalRequestMsg(payload.Approvers, payload.Deployment)
	case model.OutboxTopicApprovalResult:
		msg = d.approvalResultMsg(payload.Deployment, payload.Status, payload.Comment)
	case model.OutboxTopicDeploymentStatus:
		msg = d.deploymentStatusMsg(payload.Deployment)
	default:
		return fmt.Errorf("dingtalk 通知未知主题: %s", payload.Topic)
	}
	msg = attachDingTalkDeepLink(msg, baseURL, payload)
	return d.send(ctx, msg)
}

// SendPostDeployWatchAlert 发送发版后 5 分钟稳定观察窗异常高优先级 Markdown 告警（含一键回滚深链）。
func (d *DingTalkNotifier) SendPostDeployWatchAlert(ctx context.Context, notice PostDeployWatchNotice) error {
	msg := dingTalkPostDeployWatchMsg(notice, d.ExternalURL)
	return d.send(ctx, msg)
}

func (d *DingTalkNotifier) send(ctx context.Context, payload map[string]any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("dingtalk 通知编码失败: %w", err)
	}
	// Webhook 幂等（重复消息可接受），网络抖动/临时性失败带退避重试；
	// 重试穷尽后错误继续上抛，由调用方决定失败处置
	return rt.Do(ctx, 3, 500*time.Millisecond, func() error {
		return d.post(ctx, body)
	})
}

func (d *DingTalkNotifier) post(ctx context.Context, body []byte) error {
	// SSRF 拦截属配置错误，不进入网络错误重试
	if err := netguard.ValidateURL(d.WebhookURL); err != nil {
		return fmt.Errorf("dingtalk 通知目标被拒绝: %w", err)
	}
	endpoint := d.WebhookURL
	if ts, sign := d.sign(); ts != "" {
		sep := "&"
		if !strings.Contains(endpoint, "?") {
			sep = "?"
		}
		endpoint = fmt.Sprintf("%s%stimestamp=%s&sign=%s", endpoint, sep, ts, sign)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("dingtalk 通知构造请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		// 重定向/拨号层的 SSRF 拦截同样经 url.Error 返回，属配置错误不重试
		if !errors.Is(err, netguard.ErrNotAllowed) && rt.RetryableTransport(err) {
			return rt.Mark(fmt.Errorf("dingtalk 通知网络错误: %w", err))
		}
		return fmt.Errorf("dingtalk 通知网络错误: %w", err)
	}
	defer resp.Body.Close()
	if rt.RetryableStatus(resp.StatusCode) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
		return rt.Mark(fmt.Errorf("dingtalk webhook HTTP %d", resp.StatusCode))
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("dingtalk webhook HTTP %d: %s", resp.StatusCode, truncateBody(data))
	}
	var result struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return fmt.Errorf("dingtalk webhook 响应解析失败: %w", err)
	}
	if result.ErrCode != 0 {
		return fmt.Errorf("dingtalk webhook 拒绝: errcode=%d errmsg=%s", result.ErrCode, result.ErrMsg)
	}
	return nil
}

// truncateBody 截断响应体片段用于错误信息（防超长刷屏）
func truncateBody(data []byte) string {
	const max = 256
	if len(data) > max {
		data = data[:max]
	}
	return string(data)
}

func deploymentSummary(deployment *model.DeploymentRecord) string {
	return fmt.Sprintf("应用 **%s** · 镜像 **%s** · 发起人 **%s**",
		deployment.AppName(), deployment.ImageTag, deployment.Operator)
}

// pipelineApprovalRequestMsg 流水线审批节点申请卡片：文案明确是 DAG 流水线节点
// 审批（而非部署审批），审批人在运行详情页处理
func (d *DingTalkNotifier) pipelineApprovalRequestMsg(n *PipelineApprovalNotice, approvers []string) map[string]any {
	mentions := make([]string, 0, len(approvers))
	for _, name := range approvers {
		mentions = append(mentions, "@"+name)
	}
	text := fmt.Sprintf("### 【审批待处理】流水线节点审批\n\n流水线 **%s** 的节点 **%s** 等待人工审批（运行 %s）。\n\n截止: **%s**\n\n审批人: %s\n\n请前往 UniDeploy 平台流水线运行详情页处理。",
		n.PipelineName, n.NodeName, n.RunID, n.ExpiresAt, strings.Join(mentions, " "))
	return map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]any{
			"title": "【审批待处理】流水线节点审批 - " + n.PipelineName,
			"text":  text,
		},
		"at": map[string]any{
			"isAtAll": false,
		},
	}
}

// driftBypassMsg 漂移旁路写入归因通知（@负责人）
func (d *DingTalkNotifier) driftBypassMsg(n *DriftBypassNotice, owners []string) map[string]any {
	mentions := make([]string, 0, len(owners))
	for _, name := range owners {
		mentions = append(mentions, "@"+name)
	}
	text := fmt.Sprintf("### 【漂移归因】检测到旁路写入\n\n应用 **%s**（环境 %s，命名空间 %s）的集群状态被 %s（%s）于 %s 直写，改动字段: %s。\n\n请负责人 %s 确认：变更保留请到仪表盘「GitOps 漂移」回填 Git；误操作请尽快恢复。",
		n.Application, n.Environment, n.Namespace, n.Manager, n.Operation, n.WriteTime,
		strings.Join(n.Fields, ", "), strings.Join(mentions, " "))
	return map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]any{
			"title": "【漂移归因】旁路写入 - " + n.Application,
			"text":  text,
		},
		"at": map[string]any{
			"isAtAll": false,
		},
	}
}

// approvalRequestMsg 审批申请卡片（markdown，文本 @ 审批人）
func (d *DingTalkNotifier) approvalRequestMsg(approvers []string, deployment *model.DeploymentRecord) map[string]any {
	mentions := make([]string, 0, len(approvers))
	for _, name := range approvers {
		mentions = append(mentions, "@"+name)
	}
	// 手机号才能真正 @，此处用文本 @ 用户名提醒
	text := fmt.Sprintf("### 【审批待处理】申请部署\n\n%s\n\n环境: **%s**\n\n审批人: %s\n\n请前往 UniDeploy 平台「待审批」处理。",
		deploymentSummary(deployment),
		deployment.EnvName(),
		strings.Join(mentions, " "),
	)
	return map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]any{
			"title": "【审批待处理】部署申请 - " + deployment.AppName() + " @ " + deployment.EnvName(),
			"text":  text,
		},
		"at": map[string]any{
			"isAtAll": false,
		},
	}
}

// approvalResultMsg 审批结果（发给发起人所在群）
func (d *DingTalkNotifier) approvalResultMsg(deployment *model.DeploymentRecord, status string, comment string) map[string]any {
	title := "【审批结果】部署申请已通过"
	if status == string(model.ApprovalStatusExpired) {
		title = "【审批结果】审批已超时"
	} else if status == string(model.ApprovalStatusRejected) || deployment.Status == model.DeploymentStatusRejected {
		title = "【审批结果】部署申请被拒绝"
	}
	text := fmt.Sprintf("### %s\n\n%s", title, deploymentSummary(deployment))
	if comment != "" {
		text += fmt.Sprintf("\n\n审批意见: %s", comment)
	}
	return map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]any{
			"title": title + " - " + deployment.AppName(),
			"text":  text,
		},
	}
}

// deploymentStatusMsg 部署终态通知
func (d *DingTalkNotifier) deploymentStatusMsg(deployment *model.DeploymentRecord) map[string]any {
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
		title += "部署状态更新"
	}
	text := fmt.Sprintf("### %s\n\n%s", title, deploymentSummary(deployment))
	return map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]any{
			"title": title + " - " + deployment.AppName(),
			"text":  text,
		},
	}
}

// credentialExpiryMsg 基础设施凭证到期预警通知
func (d *DingTalkNotifier) credentialExpiryMsg(n *CredentialExpiryNotice) map[string]any {
	title := "【凭证预警】凭证即将到期"
	statusLine := fmt.Sprintf("剩余 **%d** 天", n.DaysRemaining)
	if n.Expired {
		title = "【凭证预警】凭证已过期"
		statusLine = "**已过期**"
	}
	text := fmt.Sprintf("### %s\n\n资源类型: **%s** · 名称: **%s**\n\n到期时间: **%s**\n\n状态: %s\n\n请及时前往 UniDeploy 平台「系统设置」更新凭证，避免影响发布与拉取。",
		title, n.ResourceType, n.Name, n.ExpiresAt, statusLine)
	return map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]any{
			"title": title + " - " + n.Name,
			"text":  text,
		},
	}
}

func attachDingTalkDeepLink(msg map[string]any, baseURL string, payload NotificationPayload) map[string]any {
	label, link := resolveDeepLink(baseURL, payload)
	if link == "" || msg == nil {
		return msg
	}
	if md, ok := msg["markdown"].(map[string]any); ok {
		if text, ok := md["text"].(string); ok {
			md["text"] = text + fmt.Sprintf("\n\n[%s](%s)", label, link)
		}
	}
	return msg
}
