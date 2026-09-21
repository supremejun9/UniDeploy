package jenkins

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// 触发失败错误类别与原因来源
const (
	CategoryParams    = "params"
	CategoryAuth      = "auth"
	CategoryForbidden = "forbidden"
	CategoryNotFound  = "not_found"
	CategoryServer    = "server"
	CategoryNetwork   = "network"
	CategoryUnknown   = "unknown"

	SourceJenkins  = "jenkins"  // 摘要提取自 Jenkins 响应原文
	SourcePlatform = "platform" // 摘要为平台推断（无正文或网络层失败）
)

const (
	// 错误响应正文最多读取 64KB（再读 1 字节用于判定截断）
	maxErrorBodyBytes = 64<<10 + 1
	// 保存到错误摘要的上限 8KB
	maxErrorSummaryBytes = 8 << 10
)

// TriggerError 触发构建失败的结构化错误：保留 Jenkins 响应中的具体拒绝原因。
// 通过 Unwrap 保持 ErrUnauthorized / ErrJobNotFound 等哨兵语义，调用方 errors.Is 判断不受影响。
type TriggerError struct {
	StatusCode int    // HTTP 状态码；网络层失败为 0
	Method     string // 请求方法
	Path       string // 请求路径（不含主机，无凭据）
	Summary    string // 脱敏后的错误原因摘要
	Category   string // params/auth/forbidden/not_found/server/network/unknown
	Source     string // jenkins=原文提取；platform=平台推断
	Truncated  bool   // 响应正文超过读取上限被截断
	cause      error
}

func (e *TriggerError) Error() string {
	if e.StatusCode == 0 {
		return fmt.Sprintf("jenkins 触发构建失败: %s", e.Summary)
	}
	return fmt.Sprintf("jenkins 触发构建: HTTP %d: %s", e.StatusCode, e.Summary)
}

func (e *TriggerError) Unwrap() error { return e.cause }

func classifyStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return CategoryParams
	case http.StatusUnauthorized:
		return CategoryAuth
	case http.StatusForbidden:
		return CategoryForbidden
	case http.StatusNotFound:
		return CategoryNotFound
	}
	if status >= 500 {
		return CategoryServer
	}
	return CategoryUnknown
}

// platformSummary 无正文时按类别给出平台推断的摘要，不冒充 Jenkins 原文
func platformSummary(category string) string {
	switch category {
	case CategoryParams:
		return "Jenkins 拒绝了请求，未返回可识别原因"
	case CategoryAuth:
		return "Jenkins 认证失败"
	case CategoryForbidden:
		return "Jenkins 拒绝访问"
	case CategoryNotFound:
		return "Jenkins 任务不存在"
	case CategoryServer:
		return "Jenkins 服务异常"
	default:
		return "Jenkins 返回了未知错误"
	}
}

var (
	scriptStyleRe = regexp.MustCompile(`(?is)<(script|style)\b[^>]*>.*?</(script|style)>`)
	tagRe         = regexp.MustCompile(`<[^>]*>`)
	spaceRe       = regexp.MustCompile(`\s+`)
	authHeaderRe  = regexp.MustCompile(`(?i)((?:proxy-)?authorization\s*[:=])\s*(?:bearer|basic)?\s*\S+`)
	secretKVRe    = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|credential|api[_-]?key)(\s*[:=]\s*)("[^"]*"|[^\s&"',}\]]+)`)
)

// RedactSensitive 脱敏文本中的凭据：密码/令牌/密钥键值对与 Authorization 头
func RedactSensitive(text string) string {
	out := authHeaderRe.ReplaceAllString(text, `${1} [REDACTED]`)
	out = secretKVRe.ReplaceAllString(out, `${1}${2}[REDACTED]`)
	return out
}

var htmlEntities = strings.NewReplacer(
	"&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'",
)

// extractErrorSummary 从失败响应正文提取可读摘要：
// JSON 取 message/error 字段；HTML 剥离标签仅保留文字；其余按纯文本处理。
// 返回摘要与是否成功提取（决定 Source 归属）。
func extractErrorSummary(contentType string, body []byte) (string, bool) {
	text := strings.TrimSpace(string(body))
	if text == "" {
		return "", false
	}
	trimmed := strings.TrimSpace(strings.ToLower(contentType))
	if strings.Contains(trimmed, "json") || strings.HasPrefix(text, "{") {
		var payload struct {
			Message string `json:"message"`
			Error   string `json:"error"`
		}
		if err := json.Unmarshal([]byte(text), &payload); err == nil {
			msg := strings.TrimSpace(payload.Message)
			if msg == "" {
				msg = strings.TrimSpace(payload.Error)
			}
			if msg != "" {
				return msg, true
			}
			return "", false
		}
	}
	if strings.Contains(trimmed, "html") || strings.HasPrefix(text, "<") {
		stripped := scriptStyleRe.ReplaceAllString(text, " ")
		stripped = tagRe.ReplaceAllString(stripped, " ")
		stripped = spaceRe.ReplaceAllString(htmlEntities.Replace(stripped), " ")
		stripped = strings.TrimSpace(stripped)
		if stripped != "" {
			return stripped, true
		}
		return "", false
	}
	return text, true
}

// newTriggerError 汇总状态码、脱敏摘要、类别与来源构造触发失败错误
func newTriggerError(status int, method, path, contentType string, body []byte, cause error) *TriggerError {
	category := CategoryNetwork
	if status != 0 {
		category = classifyStatus(status)
	}
	summary, extracted := extractErrorSummary(contentType, body)
	source := SourcePlatform
	if extracted {
		source = SourceJenkins
	} else {
		summary = platformSummary(category)
	}
	summary = RedactSensitive(summary)
	truncated := false
	if len(summary) > maxErrorSummaryBytes {
		summary = strings.ToValidUTF8(summary[:maxErrorSummaryBytes], "")
		summary = strings.TrimSpace(summary)
		truncated = true
	}
	return &TriggerError{
		StatusCode: status,
		Method:     method,
		Path:       path,
		Summary:    summary,
		Category:   category,
		Source:     source,
		Truncated:  truncated,
		cause:      cause,
	}
}

// sentinelByStatus 保持既有哨兵错误语义：401/403 → ErrUnauthorized，404 → ErrJobNotFound
func sentinelByStatus(status int) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrUnauthorized
	case http.StatusNotFound:
		return ErrJobNotFound
	}
	return nil
}

// readErrorBody 限量读取失败响应正文并判定截断
func readErrorBody(resp *http.Response) ([]byte, bool) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	if err != nil && len(body) == 0 {
		return nil, false
	}
	if len(body) >= maxErrorBodyBytes {
		return body[:maxErrorBodyBytes-1], true
	}
	return body, false
}
