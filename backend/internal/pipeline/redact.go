package pipeline

import "regexp"

// 节点日志脱敏规则（与 jenkins 链路的 RedactSensitive 同源，独立声明避免包反向依赖）：
// 授权头与常见凭据键值对替换为 [REDACTED]；执行器 WriteLog 的每一行在落库/推送前过滤，
// 防止脚本误打的密码、token、私钥路径凭据进入 log_snapshot 与日志流
var (
	redactAuthHeaderRe = regexp.MustCompile(`(?i)((?:proxy-)?authorization\s*[:=])\s*(?:bearer|basic)?\s*\S+`)
	redactSecretKVRe   = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|credential|api[_-]?key|private[_-]?key)(\s*[:=]\s*)("[^"]*"|[^\s&"',}\]]+)`)
)

// RedactLine 脱敏单行日志中的凭据片段
func RedactLine(line string) string {
	out := redactAuthHeaderRe.ReplaceAllString(line, `${1} [REDACTED]`)
	return redactSecretKVRe.ReplaceAllString(out, `${1}${2}[REDACTED]`)
}
