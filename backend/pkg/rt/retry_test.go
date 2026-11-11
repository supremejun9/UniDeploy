package rt

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestMarkNil(t *testing.T) {
	if got := Mark(nil); got != nil {
		t.Fatalf("Mark(nil) 应返回 nil，实际 %v", got)
	}
	marked := Mark(errors.New("boom"))
	var re *RetryableError
	if !errors.As(marked, &re) {
		t.Fatalf("Mark 应产出 *RetryableError，实际 %T", marked)
	}
	if marked.Error() != "boom" {
		t.Fatalf("Error() 应透传原错误文案: %v", marked)
	}
}

func TestRetryableStatus(t *testing.T) {
	cases := map[int]bool{
		http.StatusTooManyRequests:     true,
		http.StatusBadGateway:          true,
		http.StatusServiceUnavailable:  true,
		http.StatusGatewayTimeout:      true,
		http.StatusUnauthorized:        false,
		http.StatusForbidden:           false,
		http.StatusNotFound:            false,
		http.StatusConflict:            false,
		http.StatusInternalServerError: false, // 5xx 中只有网关类可重试，500 立即返回
		http.StatusOK:                  false,
	}
	for code, want := range cases {
		if got := RetryableStatus(code); got != want {
			t.Fatalf("RetryableStatus(%d) = %v, want %v", code, got, want)
		}
	}
}

func TestRetryableTransport(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"context canceled", context.Canceled, false},
		{"context deadline", context.DeadlineExceeded, false},
		{"url.Error canceled", &url.Error{Op: "Get", URL: "http://x", Err: context.Canceled}, false},
		{"url.Error deadline", &url.Error{Op: "Get", URL: "http://x", Err: context.DeadlineExceeded}, false},
		{"url.Error conn refused", &url.Error{Op: "Get", URL: "http://x", Err: fmt.Errorf("dial: %w", errConnectionRefused())}, true},
		{"url.Error 其他（按传输层错误对待）", &url.Error{Op: "Get", URL: "http://x", Err: errors.New("unexpected")}, true},
		{"裸 connection refused 文案", errors.New("dial tcp: connect connection refused"), true},
		{"no such host 文案", errors.New("dial tcp: lookup x: no such host"), true},
		{"i/o timeout 文案", errors.New("read: i/o timeout"), true},
		{"TLS handshake timeout 文案", errors.New("TLS handshake timeout"), true},
		{"EOF 文案", errors.New("unexpected EOF"), true},
		{"业务语义错误", errors.New("401 unauthorized"), false},
		{"handler timeout", http.ErrHandlerTimeout, true},
	}
	for _, tc := range cases {
		if got := RetryableTransport(tc.err); got != tc.want {
			t.Fatalf("%s: RetryableTransport = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func errConnectionRefused() error {
	// 构造真实网络错误类型（*net.OpError），模拟 transport 层错误
	_, err := net.DialTimeout("tcp", "127.0.0.1:1", 50*time.Millisecond)
	return err
}

func TestDoReturnsOnSuccess(t *testing.T) {
	calls := 0
	err := Do(context.Background(), 5, time.Millisecond, func() error {
		calls++
		return nil
	})
	if err != nil || calls != 1 {
		t.Fatalf("首次成功应只调用一次: err=%v calls=%d", err, calls)
	}
}

func TestDoRetriesOnlyMarkedErrors(t *testing.T) {
	// 标记过的可重试错误：重试到成功
	calls := 0
	err := Do(context.Background(), 5, time.Millisecond, func() error {
		calls++
		if calls < 3 {
			return Mark(errors.New("transient"))
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Fatalf("应重试 2 次后成功: err=%v calls=%d", err, calls)
	}

	// 未标记错误：立即返回不重试
	calls = 0
	err = Do(context.Background(), 5, time.Millisecond, func() error {
		calls++
		return errors.New("permanent")
	})
	if err == nil || calls != 1 {
		t.Fatalf("未标记错误应立即返回: err=%v calls=%d", err, calls)
	}
}

func TestDoExhaustsAttempts(t *testing.T) {
	calls := 0
	err := Do(context.Background(), 3, time.Millisecond, func() error {
		calls++
		return Mark(errors.New("always failing"))
	})
	if err == nil {
		t.Fatal("重试耗尽应返回最后错误")
	}
	if calls != 3 {
		t.Fatalf("attempts=3 应恰好调用 3 次，实际 %d", calls)
	}
}

func TestDoHonorsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	err := Do(ctx, 5, 50*time.Millisecond, func() error {
		calls++
		if calls == 1 {
			cancel() // 首次失败后取消：重试等待应被 ctx 打断
		}
		return Mark(errors.New("transient"))
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ctx 取消应返回 context.Canceled，实际 %v", err)
	}
	if calls != 1 {
		t.Fatalf("取消后不应继续调用 fn，实际 %d 次", calls)
	}
}
