// Package rt 提供对外部调用（ArgoCD/Jenkins/IM Webhook 等）的带退避重试。
// 仅对「可安全重试」的错误重试：网络传输错误、HTTP 429/502/503/504；
// 4xx 语义错误（401/403/404/409 等）立即返回，避免重复副作用。
package rt

import (
	"context"
	"errors"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// RetryableError 标记可重试的错误（transport 层错误与临时性 HTTP 状态码）
type RetryableError struct {
	Err error
}

func (e *RetryableError) Error() string { return e.Err.Error() }
func (e *RetryableError) Unwrap() error { return e.Err }

// Mark 将错误标记为可重试
func Mark(err error) error {
	if err == nil {
		return nil
	}
	return &RetryableError{Err: err}
}

// RetryableTransport 判断传输层错误是否值得重试：
// 连接拒绝/超时/EOF 等网络问题可重试；context 取消不重试（调用方主动放弃）
func RetryableTransport(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		// url.Error 包裹的 net 错误（超时/连接失败等）
		if errors.Is(ue.Err, context.Canceled) || errors.Is(ue.Err, context.DeadlineExceeded) {
			return false
		}
		return true
	}
	if errors.Is(err, http.ErrHandlerTimeout) {
		return true
	}
	msg := err.Error()
	for _, kw := range []string{"connection refused", "connection reset", "broken pipe", "EOF", "no such host", "i/o timeout", "TLS handshake timeout"} {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return false
}

// RetryableStatus HTTP 状态码是否临时性（可重试）
func RetryableStatus(code int) bool {
	return code == http.StatusTooManyRequests ||
		code == http.StatusBadGateway ||
		code == http.StatusServiceUnavailable ||
		code == http.StatusGatewayTimeout
}

// Do 指数退避重试：attempts 次尝试，baseDelay 起步每次翻倍并加抖动。
// 仅对 *RetryableError 重试；其余错误立即返回。
func Do(ctx context.Context, attempts int, baseDelay time.Duration, fn func() error) error {
	var err error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			delay := baseDelay << (i - 1)
			if delay > 8*time.Second {
				delay = 8 * time.Second
			}
			// ±20% 抖动，避免重试风暴
			delay = delay/2 + time.Duration(rand.Int63n(int64(delay)))
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		err = fn()
		if err == nil {
			return nil
		}
		var re *RetryableError
		if !errors.As(err, &re) {
			return err
		}
	}
	return err
}
