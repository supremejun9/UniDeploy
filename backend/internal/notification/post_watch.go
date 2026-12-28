package notification

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// PostDeployWatchNotice 发版变绿后 5 分钟稳定观察窗异常（OOMKilled / CrashLoop / 重启飙升）高优先级告警数据。
type PostDeployWatchNotice struct {
	DeploymentID  string    `json:"deployment_id"`
	AppName       string    `json:"app_name"`
	EnvName       string    `json:"env_name"`
	Namespace     string    `json:"namespace"`
	ImageTag      string    `json:"image_tag"`
	Reason        string    `json:"reason"`
	PodName       string    `json:"pod_name"`
	ContainerName string    `json:"container_name"`
	RestartDelta  int32     `json:"restart_delta"`
	OOMKilled     bool      `json:"oom_killed"`
	CrashLoop     bool      `json:"crash_loop"`
	RollbackURL   string    `json:"rollback_url,omitempty"`
	OccurredAt    time.Time `json:"occurred_at"`
}

// resolvePostWatchRollbackURL 返回回滚深链：优先使用显式 RollbackURL；
// 为空且配置了 ExternalURL 时自动拼装 <ExternalURL>/deployments/<id>?action=rollback。
func resolvePostWatchRollbackURL(baseURL string, n PostDeployWatchNotice) string {
	if explicit := strings.TrimSpace(n.RollbackURL); explicit != "" {
		return explicit
	}
	base := normalizeExternalURL(baseURL)
	if base == "" {
		return ""
	}
	if id := strings.TrimSpace(n.DeploymentID); id != "" {
		return base + "/deployments/" + url.PathEscape(id) + "?action=rollback"
	}
	return base + "/deployments"
}

func postWatchAnomalyTags(n PostDeployWatchNotice) string {
	var tags []string
	if n.OOMKilled {
		tags = append(tags, "OOMKilled(内存溢出)")
	}
	if n.CrashLoop {
		tags = append(tags, "CrashLoopBackOff(循环崩溃)")
	}
	if n.RestartDelta > 0 {
		tags = append(tags, fmt.Sprintf("重启增量 +%d", n.RestartDelta))
	}
	if len(tags) == 0 {
		tags = append(tags, "观察窗异常")
	}
	return strings.Join(tags, " / ")
}

func postWatchOccurredText(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.UTC().Format(time.RFC3339)
}

func postWatchReasonText(reason string) string {
	if trimmed := strings.TrimSpace(reason); trimmed != "" {
		return trimmed
	}
	return "发版后 5 分钟稳定观察窗内检测到容器异常重启或终止"
}

func wecomPostDeployWatchContent(n PostDeployWatchNotice, baseURL string) string {
	rollbackURL := resolvePostWatchRollbackURL(baseURL, n)
	content := fmt.Sprintf(
		"## 【高危告警】发版观察窗异常（建议立即回滚）\n>**应用:** %s\n**环境:** %s（%s）\n**镜像:** %s\n**异常特征:** <font color=\"warning\">%s</font>\n**异常原因:** %s\n**目标 Pod / 容器:** %s / %s\n**发生时间:** %s\n\n发布成功后 5 分钟稳定观察窗内检测到异常，请立即确认影响并决定是否执行回滚。",
		n.AppName,
		n.EnvName,
		n.Namespace,
		n.ImageTag,
		postWatchAnomalyTags(n),
		postWatchReasonText(n.Reason),
		n.PodName,
		n.ContainerName,
		postWatchOccurredText(n.OccurredAt),
	)
	if rollbackURL != "" {
		content += fmt.Sprintf("\n\n[立即前往回滚](%s)", rollbackURL)
	}
	return content
}

func feishuPostDeployWatchCard(n PostDeployWatchNotice, baseURL string) map[string]any {
	rollbackURL := resolvePostWatchRollbackURL(baseURL, n)
	title := fmt.Sprintf("【高危告警】发版观察窗异常 %s @ %s", n.AppName, n.EnvName)
	lines := []string{
		fmt.Sprintf("**应用:** %s  **环境:** %s（%s）", n.AppName, n.EnvName, n.Namespace),
		fmt.Sprintf("**镜像:** %s", n.ImageTag),
		fmt.Sprintf("**异常特征:** %s", postWatchAnomalyTags(n)),
		fmt.Sprintf("**异常原因:** %s", postWatchReasonText(n.Reason)),
		fmt.Sprintf("**Pod / 容器:** %s / %s", n.PodName, n.ContainerName),
		fmt.Sprintf("**发生时间:** %s", postWatchOccurredText(n.OccurredAt)),
		"发布成功后 5 分钟稳定观察窗内检测到异常，请立即评估并执行回滚。",
	}
	card := feishuCard(title, "red", lines)
	if rollbackURL != "" {
		elements, _ := card["elements"].([]any)
		if len(elements) > 0 {
			if first, ok := elements[0].(map[string]any); ok {
				if textObj, ok := first["text"].(map[string]any); ok {
					if content, ok := textObj["content"].(string); ok {
						textObj["content"] = content + fmt.Sprintf("\n[立即前往回滚](%s)", rollbackURL)
					}
				}
			}
		}
		elements = append(elements, map[string]any{
			"tag": "action",
			"actions": []any{
				map[string]any{
					"tag":  "button",
					"text": map[string]any{"tag": "plain_text", "content": "立即前往回滚"},
					"type": "danger",
					"url":  rollbackURL,
				},
			},
		})
		card["elements"] = elements
	}
	return card
}

func dingTalkPostDeployWatchMsg(n PostDeployWatchNotice, baseURL string) map[string]any {
	rollbackURL := resolvePostWatchRollbackURL(baseURL, n)
	title := fmt.Sprintf("【高危告警】发版观察窗异常 - %s @ %s", n.AppName, n.EnvName)
	text := fmt.Sprintf(
		"### 【高危告警】发版观察窗异常（建议立即回滚）\n\n应用 **%s** · 环境 **%s**（%s）\n\n镜像: **%s**\n\n异常特征: **%s**\n\n异常原因: %s\n\nPod / 容器: **%s** / **%s**\n\n发生时间: %s\n\n发布成功后 5 分钟稳定观察窗内检测到异常，请立即评估并执行回滚。",
		n.AppName,
		n.EnvName,
		n.Namespace,
		n.ImageTag,
		postWatchAnomalyTags(n),
		postWatchReasonText(n.Reason),
		n.PodName,
		n.ContainerName,
		postWatchOccurredText(n.OccurredAt),
	)
	if rollbackURL != "" {
		text += fmt.Sprintf("\n\n[立即前往回滚](%s)", rollbackURL)
	}
	return map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]any{
			"title": title,
			"text":  text,
		},
	}
}
