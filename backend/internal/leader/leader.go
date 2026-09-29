// Package leader 后台任务选主（R08 多副本）：
// backend 水平扩副本后，恢复与周期性后台任务必须收敛到单副本执行，
// 否则出现重复轮询/重复清理。基于 k8s.io/client-go/tools/leaderelection
// 的 K8s Lease 选主；锁接口（resourcelock.Interface）由调用方注入，
// 非 K8s 环境可注入假锁（集成测试）。
package leader

import (
	"context"
	"sync/atomic"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientset "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// LeaseName K8s Lease 资源名
const LeaseName = "unideploy-backend-leader"

// 生产参数：LeaseDuration/RenewDeadline/RetryPeriod = 15s/10s/2s
const (
	DefaultLeaseDuration = 15 * time.Second
	DefaultRenewDeadline = 10 * time.Second
	DefaultRetryPeriod   = 2 * time.Second
)

// Options 选主参数；测试可注入等比缩短的值加速接管验证
type Options struct {
	Namespace     string
	Identity      string
	LeaseDuration time.Duration
	RenewDeadline time.Duration
	RetryPeriod   time.Duration
}

func (o Options) withDefaults() Options {
	if o.LeaseDuration <= 0 {
		o.LeaseDuration = DefaultLeaseDuration
	}
	if o.RenewDeadline <= 0 {
		o.RenewDeadline = DefaultRenewDeadline
	}
	if o.RetryPeriod <= 0 {
		o.RetryPeriod = DefaultRetryPeriod
	}
	return o
}

// NewLeaseLock 生产用 K8s Lease 锁（coordination.k8s.io/v1 Lease）
func NewLeaseLock(cs clientset.Interface, namespace, identity string) resourcelock.Interface {
	return &resourcelock.LeaseLock{
		LeaseMeta: metav1.ObjectMeta{Namespace: namespace, Name: LeaseName},
		Client:    cs.CoordinationV1(),
		LockConfig: resourcelock.ResourceLockConfig{
			Identity:      identity,
			EventRecorder: nil, // 选主事件不落 K8s Event，日志已足够
		},
	}
}

// State 本副本 leadership 状态观测（D8）：onStarted 置 true、onStopped 置 false，
// 供请求路径读侧判断（如部署轮询准入：非 leader 副本不本地拉起）。
// 独立于 onStarted/onStopped 回调，避免任务装配与状态观测相互耦合
type State struct{ v atomic.Bool }

func (s *State) IsLeader() bool { return s.v.Load() }

func (s *State) Set(v bool) { s.v.Store(v) }

// Run 阻塞运行选主直到 ctx 取消：
//   - onStarted 在获得 leadership 后调用，入参 ctx 在失去 leadership 时被取消
//     （leader-only 后台任务以该 ctx 派生，取消即停止）；
//   - onStopped 在失去 leadership 后调用（含 ctx 取消触发释放的场景）。
//
// lock 由调用方注入：生产为 K8s LeaseLock，测试注入内存假锁。
func Run(ctx context.Context, lock resourcelock.Interface, opts Options, onStarted func(ctx context.Context), onStopped func()) {
	opts = opts.withDefaults()
	le, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Lock:            lock,
		LeaseDuration:   opts.LeaseDuration,
		RenewDeadline:   opts.RenewDeadline,
		RetryPeriod:     opts.RetryPeriod,
		ReleaseOnCancel: true, // 主动退出时立即释放 lease，副本接管不等满 LeaseDuration
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: onStarted,
			OnStoppedLeading: onStopped,
		},
	})
	if err != nil {
		logger.L.Error("选主器构造失败", zap.Error(err))
		return
	}
	logger.L.Info("选主启动",
		zap.String("lease", LeaseName),
		zap.String("namespace", opts.Namespace),
		zap.String("identity", opts.Identity))
	le.Run(ctx)
}
