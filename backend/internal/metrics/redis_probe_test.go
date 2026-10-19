package metrics

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// stubPinger 预设 Ping 结果的探测桩：err 非 nil 模拟 Redis 不可达
type stubPinger struct{ err error }

func (s *stubPinger) Ping(context.Context) error { return s.err }

// waitForGauge 轮询等待指标到达期望值（探测在后台 goroutine，需让出调度）
func waitForGauge(t *testing.T, want float64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if testutil.ToFloat64(RedisUp) == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("RedisUp 未收敛到 %v，实际 %v", want, testutil.ToFloat64(RedisUp))
}

// TestStartRedisProbeUp Redis 可达 → 指标为 1
func TestStartRedisProbeUp(t *testing.T) {
	p := &stubPinger{}
	stop := StartRedisProbe(context.Background(), p, 5*time.Millisecond)
	defer stop()
	waitForGauge(t, 1)
}

// TestStartRedisProbeFlapDown 可达后故障 → 翻转为 0；恢复 → 翻转回 1
func TestStartRedisProbeFlapDown(t *testing.T) {
	p := &stubPinger{}
	stop := StartRedisProbe(context.Background(), p, 5*time.Millisecond)
	defer stop()
	waitForGauge(t, 1)

	p.err = context.DeadlineExceeded
	waitForGauge(t, 0)

	p.err = nil
	waitForGauge(t, 1)
}

// TestStartRedisProbeNotConfigured 未配置 Redis（nil pinger）→
// 指标为 1（视为「不需要」，不参与告警）且立即返回不探测
func TestStartRedisProbeNotConfigured(t *testing.T) {
	stop := StartRedisProbe(context.Background(), nil, time.Hour)
	defer stop()
	waitForGauge(t, 1)
}

// TestStartRedisProbeInitialDown 启动即不可达：首次探测静默（无日志），
// 但指标必须如实反映为 0（真实故障，供告警）
func TestStartRedisProbeInitialDown(t *testing.T) {
	p := &stubPinger{}
	p.err = context.DeadlineExceeded
	stop := StartRedisProbe(context.Background(), p, 5*time.Millisecond)
	defer stop()
	waitForGauge(t, 0)
}
