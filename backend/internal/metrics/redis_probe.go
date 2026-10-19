package metrics

import (
	"context"
	"time"

	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// RedisPinger 最小探测接口，测试注入 stub
type RedisPinger interface {
	Ping(ctx context.Context) error
}

// PingFunc 函数适配器：go-redis 的 Client.Ping 返回 *redis.StatusCmd 而非 error，
// 不直接满足 RedisPinger；调用侧以 PingFunc 包装 .Err() 结果注入
type PingFunc func(ctx context.Context) error

// Ping 实现 RedisPinger
func (f PingFunc) Ping(ctx context.Context) error { return f(ctx) }

// StartRedisProbe 周期探测 Redis 连通性并刷新 RedisUp 指标（1=正常，0=异常）。
// 每个副本独立运行（非 leader-only）：任一副本与 Redis 的连通性都值得暴露。
// 日志语义：仅状态翻转时记录（1→0 Warn / 0→1 Info 带 downtime）；
// 首次探测静默（无论成败）——启动窗口 Redis 可能尚未就绪，属正常现象。
// ctx 取消即退出；返回的 stop 供测试同步收尾。
// pinger 为 nil 或 interval 非法时视为「未配置 Redis」：指标置 1（不参与告警）并立即返回
func StartRedisProbe(ctx context.Context, pinger RedisPinger, interval time.Duration) (stop func()) {
	SetRedisUp(true)
	if pinger == nil || interval <= 0 {
		return func() {}
	}
	probeCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		prevUp := true
		downSince := time.Time{}
		first := true
		probe := func() {
			pingCtx, pingCancel := context.WithTimeout(probeCtx, 3*time.Second)
			err := pinger.Ping(pingCtx)
			pingCancel()
			up := err == nil
			SetRedisUp(up)
			if first {
				// 首次探测静默（成败均不记）：与启动置 1 的差异（down）由下一轮
				// 翻转判定补记，避免启动竞态误报
				first = false
				prevUp = up
				if !up {
					downSince = time.Now()
				}
				return
			}
			if up == prevUp {
				return
			}
			now := time.Now()
			if up {
				logger.L.Info("redis recovered",
					zap.Duration("downtime", now.Sub(downSince)))
			} else {
				downSince = now
				logger.L.Warn("redis down", zap.Error(err))
			}
			prevUp = up
		}
		probe()
		for {
			select {
			case <-probeCtx.Done():
				return
			case <-ticker.C:
				probe()
			}
		}
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
}
