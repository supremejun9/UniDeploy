package redact

import (
	"regexp"
	"strings"
)

// 日志脱敏规则：授权头、URL 内嵌凭证、常见凭据键值对（含 access_token / webhook_url /
// private_key 变体）替换为 [REDACTED]；PEM 私钥块整体摘除。
// pipeline 日志、原生构建容器日志与 WS 实时流统一经此过滤
var (
	authHeaderRe = regexp.MustCompile(`(?i)((?:proxy-)?authorization\s*[:=])\s*(?:bearer|basic)?\s*\S+`)
	// https://user:pass@host → scheme://[REDACTED]@[REDACTED]（git clone URL 内嵌 token 是本平台最常见泄漏面）
	urlCredsRe = regexp.MustCompile(`(?i)([a-z][a-z0-9+.\-]*://)([^\s/@:$]+):([^\s/@]+)@`)
	// 键名允许任意前缀（DB_PASSWORD / ACCESS_TOKEN 等）：\b 在下划线前无词边界，
	// 只匹配裸词根会漏掉最常见的环境变量形态；脱敏方向宁可误伤
	secretKVRe = regexp.MustCompile(`(?i)\b[\w-]*(password|passwd|secret|token|credential|api[_-]?key|private[_-]?key|webhook[_-]?url)(\s*[:=]\s*)("[^"]*"|\[REDACTED\]|[^\s&"',}\]]+)`)
	pemBlockRe = regexp.MustCompile(`(?is)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)
	pemLineRe  = regexp.MustCompile(`(?i)-----(?:BEGIN|END) [A-Z ]*PRIVATE KEY-----`)
)

// Line 脱敏单行日志中的凭据片段；对已脱敏输出幂等（重复过滤不二次改写）
func Line(line string) string {
	out := authHeaderRe.ReplaceAllString(line, "${1} [REDACTED]")
	out = urlCredsRe.ReplaceAllString(out, "${1}[REDACTED]:[REDACTED]@")
	out = secretKVRe.ReplaceAllString(out, "${1}${2}[REDACTED]")
	return pemLineRe.ReplaceAllString(out, "[REDACTED PRIVATE KEY]")
}

// Text 脱敏整段文本：先整体摘除 PEM 私钥块（Base64 主体逐行匹配易误伤哈希/摘要，
// 只在整段文本上做块级匹配），再逐行应用单行规则
func Text(text string) string {
	out := pemBlockRe.ReplaceAllString(text, "[REDACTED PRIVATE KEY BLOCK]")
	if !strings.Contains(out, "\n") {
		return Line(out)
	}
	lines := strings.Split(out, "\n")
	for i := range lines {
		lines[i] = Line(lines[i])
	}
	return strings.Join(lines, "\n")
}
