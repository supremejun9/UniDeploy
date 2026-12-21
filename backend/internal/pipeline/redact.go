package pipeline

import "github.com/unideploy/unideploy/pkg/redact"

// RedactLine 脱敏单行日志中的凭据片段。
// 规则收敛到 pkg/redact：pipeline 日志、原生构建容器日志与 WS 实时流共用同一套
// 过滤（此前各自维护出现旁路——容器原始日志与 WS 帧未经 RedactLine 直接外发）
func RedactLine(line string) string {
	return redact.Line(line)
}
