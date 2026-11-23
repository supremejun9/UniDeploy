package integration

import (
	"context"
	"encoding/json"
	"log"
	"sync"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/leader"
	"github.com/unideploy/unideploy/internal/model"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

// fakeLockState 假锁共享状态：多个副本实例共享同一份 lease 记录，
// 等价于多个 Pod 争抢同一个 K8s Lease 对象
type fakeLockState struct {
	mu  sync.Mutex
	rec *resourcelock.LeaderElectionRecord
}

// fakeLock 内存实现的 resourcelock.Interface（非 K8s 环境注入）：
// Get/Create/Update 语义与 K8s Lease 一致——不存在时 Create、
// 已存在时 Create 返回 AlreadyExists、Update 覆盖续约记录
type fakeLock struct {
	state    *fakeLockState
	identity string
}

func newFakeLock(shared *fakeLockState, identity string) *fakeLock {
	return &fakeLock{state: shared, identity: identity}
}

func leaseNotFoundErr() error {
	return errors.NewNotFound(schema.GroupResource{Group: "coordination.k8s.io", Resource: "leases"}, leader.LeaseName)
}

func leaseAlreadyExistsErr() error {
	return errors.NewAlreadyExists(schema.GroupResource{Group: "coordination.k8s.io", Resource: "leases"}, leader.LeaseName)
}

func (f *fakeLock) Get(_ context.Context) (*resourcelock.LeaderElectionRecord, []byte, error) {
	f.state.mu.Lock()
	defer f.state.mu.Unlock()
	if f.state.rec == nil {
		return nil, nil, leaseNotFoundErr()
	}
	cp := *f.state.rec
	// raw record 返回序列化字节：leaderelection 以 raw 变化触发 setObservedRecord，
	// 返回 nil 会让租约持有状态不被观察（isLeaseValid 恒 false，出现双 leader）
	raw, err := json.Marshal(cp)
	if err != nil {
		return nil, nil, err
	}
	return &cp, raw, nil
}

func (f *fakeLock) Create(_ context.Context, ler resourcelock.LeaderElectionRecord) error {
	f.state.mu.Lock()
	defer f.state.mu.Unlock()
	if f.state.rec != nil {
		return leaseAlreadyExistsErr()
	}
	cp := ler
	f.state.rec = &cp
	return nil
}

func (f *fakeLock) Update(_ context.Context, ler resourcelock.LeaderElectionRecord) error {
	f.state.mu.Lock()
	defer f.state.mu.Unlock()
	if f.state.rec == nil {
		return leaseNotFoundErr()
	}
	cp := ler
	f.state.rec = &cp
	return nil
}

func (f *fakeLock) RecordEvent(string) {}
func (f *fakeLock) Identity() string   { return f.identity }
func (f *fakeLock) Describe() string   { return "fake-lock:" + leader.LeaseName }

// replica 副本模拟：独立 DeploymentService（共享测试 DB）+ 选主回调里执行启动恢复，
// 与 main.go 的 leader-only 装配一致
type replica struct {
	id   string
	lock *fakeLock
	svc  interface {
		RecoverActiveDeployments(ctx context.Context) (int, int, error)
	}
	cancel context.CancelFunc

	mu        sync.Mutex
	leading   bool
	recovered int
}

func newReplica(id string, shared *fakeLockState) *replica {
	deploySvc, _ := newRecoveryServices()
	r := &replica{id: id, lock: newFakeLock(shared, id), svc: deploySvc}
	return r
}

// start 启动副本选主：参数与生产 15s/10s/2s 等比缩小（时间加速 7.5 倍），
// 接管时延按比例映射到生产 15s 预算
func (r *replica) start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	r.cancel = cancel
	deploySvc := r.svc
	go leader.Run(ctx, r.lock, leader.Options{
		Namespace:     "unideploy-test",
		Identity:      r.id,
		LeaseDuration: 2 * time.Second,
		RenewDeadline: 1 * time.Second,
		RetryPeriod:   200 * time.Millisecond,
	},
		func(leaderCtx context.Context) {
			r.mu.Lock()
			r.leading = true
			r.mu.Unlock()
			recovered, _, err := deploySvc.RecoverActiveDeployments(leaderCtx)
			if err != nil {
				tLogf("副本 %s 恢复失败: %v", r.id, err)
			}
			r.mu.Lock()
			r.recovered += recovered
			r.mu.Unlock()
		},
		func() {
			r.mu.Lock()
			r.leading = false
			r.mu.Unlock()
		})
}

func (r *replica) state() (leading bool, recovered int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.leading, r.recovered
}

func (r *replica) stop() {
	if r.cancel != nil {
		r.cancel()
	}
	if deploySvc, ok := r.svc.(interface{ DrainPollers(ctx context.Context) }); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		deploySvc.DrainPollers(ctx)
		cancel()
	}
}

func tLogf(format string, args ...any) {
	log.Printf("leader_election_test: "+format, args...)
}

// 等待条件成立（超时返回 false）
func waitFor(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("等待超时（%v）: %s", timeout, desc)
}

// 场景：双副本共享测试 DB，选主收敛后仅 leader 执行启动恢复；
// kill leader 后副本在租约预算内接管并完成恢复。
// 验收对应任务包 08：非 K8s 环境用假锁实现注入
func TestLeaderElectionFailoverRecovers(t *testing.T) {
	server := newTestServer(t)
	argoSrv := startFakeArgoCDForDeploy(t)
	appID, _ := createAppAndEnv(t, server, "leader-svc", "staging-leader", argoSrv.URL)
	envID := createApprovalEnv(t, server, "prod-leader", argoSrv.URL)

	sweepInFlightRecords(t)

	shared := &fakeLockState{}
	replicaA := newReplica("replica-a", shared)
	replicaB := newReplica("replica-b", shared)
	defer replicaA.stop()
	defer replicaB.stop()

	// 第一条 approved 孤儿：leader 当选后立即恢复
	recordID1 := createPendingApprovalDeployment(t, server, appID, envID, "v8.0.1")
	approveBeforeRestart(t, recordID1, time.Now())

	replicaA.start(context.Background())
	// leader 当选并完成恢复（含一条 approved 记录被恢复执行）
	waitFor(t, 10*time.Second, func() bool {
		leading, recovered := replicaA.state()
		return leading && recovered == 1
	}, "副本 A 应当选并恢复 1 条在途部署")

	// 副本 B 加入：跟随者不得执行恢复（仅 leader 执行）
	replicaB.start(context.Background())
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, recovered := replicaB.state(); recovered > 0 {
			t.Fatal("非 leader 副本不应执行恢复")
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 等 A 恢复的部署轮询收敛到 success，释放 app+env 在途部署互斥，
	// 才能创建第二条 approved 孤儿
	statusDeadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(statusDeadline) {
		if deploymentStatusByID(t, recordID1).Status == model.DeploymentStatusSuccess {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if deploymentStatusByID(t, recordID1).Status != model.DeploymentStatusSuccess {
		t.Fatalf("leader 恢复的部署未收敛 success，实际 %s", deploymentStatusByID(t, recordID1).Status)
	}

	// 第二条 approved 孤儿：A 已过了启动恢复阶段（leader 期间不再全表恢复），
	// 留给接管者 B 处理，证明接管后恢复链路完整执行
	recordID2 := createPendingApprovalDeployment(t, server, appID, envID, "v8.0.2")
	approveBeforeRestart(t, recordID2, time.Now())

	// kill leader（模拟 Pod 崩溃：取消 A 的选主上下文）
	killStart := time.Now()
	replicaA.cancel()

	// B 应在租约预算内接管并完成恢复；
	// 生产参数 15s/10s/2s 的接管预算为 15s（LeaseDuration），此处按等比放大系数折算
	waitFor(t, 15*time.Second, func() bool {
		leading, recovered := replicaB.state()
		return leading && recovered == 1
	}, "kill leader 后副本 B 应接管并完成恢复")
	takeover := time.Since(killStart)
	if takeover > 15*time.Second {
		t.Fatalf("接管耗时 %v，超过 15s 预算", takeover)
	}

	// 接管恢复后 B 的轮询把 recordID2 收敛到终态（fake ArgoCD 返回 Healthy+Synced）
	finalDeadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(finalDeadline) {
		if deploymentStatusByID(t, recordID2).Status == model.DeploymentStatusSuccess {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("接管恢复执行后 30 秒内未达到 success，实际 %s", deploymentStatusByID(t, recordID2).Status)
}
