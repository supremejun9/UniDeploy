package jenkins

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ParseNotificationPayload 解析 Jenkins Notification 插件的回调 Payload：
//
//	{"job": {"name": "demo"}, "build": {"number": 42, "phase": "STARTED", "status": "SUCCESS"}}
//
// phase 取值：STARTED / COMPLETED / FINIALIZED；status 取值：SUCCESS / FAILURE / ABORTED 等。
func ParseNotificationPayload(body []byte) (jobName string, buildID int, phase string, status string, err error) {
	var payload struct {
		Job *struct {
			Name string `json:"name"`
		} `json:"job"`
		Build *struct {
			Number int    `json:"number"`
			Phase  string `json:"phase"`
			Status string `json:"status"`
		} `json:"build"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", 0, "", "", fmt.Errorf("解析 Jenkins 回调 Payload 失败: %w", err)
	}
	if payload.Job == nil || strings.TrimSpace(payload.Job.Name) == "" {
		return "", 0, "", "", fmt.Errorf("Jenkins 回调缺少 Job 名")
	}
	if payload.Build == nil {
		return "", 0, "", "", fmt.Errorf("Jenkins 回调缺少 Build 信息")
	}
	return payload.Job.Name, payload.Build.Number, strings.ToUpper(payload.Build.Phase), strings.ToUpper(payload.Build.Status), nil
}
