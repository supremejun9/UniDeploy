package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"gorm.io/gorm"
)

// fakeArgoWriter 可变状态的假 ArgoCD：保留 POST/PUT 写入的 spec（镜像参数落进
// 内部状态），GET 同时返回已写入 spec 与可配置的 health/sync——用于模拟
// 「ArgoCD 仍在跑旧镜像」到「目标镜像已生效」的状态推进。
type fakeArgoWriter struct {
	mu       sync.Mutex
	imageTag string
	// liveTag 是 status.summary.images 里的 live 镜像 tag，与 spec 参数独立：
	// 用于模拟「平台已写 spec、ArgoCD 仍报旧工作负载」的陈旧窗口（发现 41）
	liveTag string
	health  string
	syncSt  string
	writes  int
}

func newFakeArgoWriter(t *testing.T, imageTag, health, syncStatus string) (*httptest.Server, *fakeArgoWriter) {
	t.Helper()
	f := &fakeArgoWriter{imageTag: imageTag, liveTag: imageTag, health: health, syncSt: syncStatus}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	return server, f
}

func (f *fakeArgoWriter) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case (r.Method == http.MethodPost || r.Method == http.MethodPut) && strings.HasPrefix(r.URL.Path, "/api/v1/applications"):
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.writes++
		if tag := helmImageTagOf(body); tag != "" {
			f.imageTag = tag
		}
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/applications/"):
		f.mu.Lock()
		tag, live, health, syncSt := f.imageTag, f.liveTag, f.health, f.syncSt
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"metadata": map[string]any{"name": strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")},
			"spec": map[string]any{
				"source": map[string]any{
					"repoURL": "https://git.example.com/config.git", "targetRevision": "master", "path": "templates/generic",
					"helm": map[string]any{"parameters": []any{map[string]any{"name": "image.tag", "value": tag}}},
				},
			},
			"status": map[string]any{
				"health":  map[string]string{"status": health},
				"sync":    map[string]string{"status": syncSt},
				"summary": map[string]any{"images": []string{"registry.example.com/team/app:" + live}},
			},
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeArgoWriter) setImageTag(tag string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.imageTag = tag
}

func (f *fakeArgoWriter) setLiveTag(tag string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.liveTag = tag
}

func (f *fakeArgoWriter) currentImageTag() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.imageTag
}

func (f *fakeArgoWriter) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}

// helmImageTagOf 从写入的 Application manifest 中提取 image.tag 参数
func helmImageTagOf(manifest map[string]any) string {
	spec, _ := manifest["spec"].(map[string]any)
	if spec == nil {
		return ""
	}
	source, _ := spec["source"].(map[string]any)
	if source == nil {
		return ""
	}
	helm, _ := source["helm"].(map[string]any)
	if helm == nil {
		return ""
	}
	params, _ := helm["parameters"].([]any)
	for _, p := range params {
		param, ok := p.(map[string]any)
		if !ok {
			continue
		}
		if name, _ := param["name"].(string); name == "image.tag" {
			value, _ := param["value"].(string)
			return value
		}
	}
	return ""
}

// newPollingTestService 构造注入事件仓库的部署服务（终态/created 事件可计数），
// 轮询节拍缩短到 20ms 使测试可在窗口内推进多轮轮询
func newPollingTestService(t *testing.T, db *gorm.DB, events *repository.PlatformEventRepository) *DeploymentService {
	t.Helper()
	svc := NewDeploymentService(
		repository.NewApplicationRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		DefaultArgoCDClientFactory,
		repository.NewApprovalRepository(db),
		events,
		time.Hour,
	)
	svc.pollInterval = 20 * time.Millisecond
	return svc
}

func requireEventCount(t *testing.T, db *gorm.DB, topic string, recordID string, want int64, msg string) {
	t.Helper()
	var count int64
	if err := db.Model(&model.PlatformEvent{}).
		Where("topic = ? AND aggregate_type = ? AND aggregate_id = ?", topic, model.AggregateDeployment, recordID).
		Count(&count).Error; err != nil {
		t.Fatalf("统计平台事件失败: %v", err)
	}
	if count != want {
		t.Fatalf("%s: topic=%s 事件数 = %d, want %d", msg, topic, count, want)
	}
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("条件在 %v 内未满足: %s", timeout, msg)
}

func recordStatus(t *testing.T, db *gorm.DB, recordID string) string {
	t.Helper()
	var status string
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", recordID).
		Select("status").Scan(&status).Error; err != nil {
		t.Fatalf("读取部署记录状态失败: %v", err)
	}
	return status
}

// seedStartedFixture 创建 started_at 已写、目标镜像为 v2 的 running 记录
// （模拟崩溃窗口：执行起点已落库）
func seedStartedFixture(t *testing.T, db *gorm.DB, argoURL string) *model.DeploymentRecord {
	t.Helper()
	record := seedDeploymentFixture(t, db, model.DeploymentStatusRunning, "admin", argoURL, nil)
	now := time.Now()
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", record.ID).
		Updates(map[string]any{"image_tag": "v2", "started_at": &now}).Error; err != nil {
		t.Fatal(err)
	}
	return record
}

// TestDeploymentPolling_OldHealthyDoesNotSucceed A3 回归：普通部署轮询必须与
// Webhook/Reconciler 同口径校验目标镜像——旧镜像上的 Healthy 不得收敛 success；
// 目标镜像生效后正常收敛且终态事件只发一次
func TestDeploymentPolling_OldHealthyDoesNotSucceed(t *testing.T) {
	db := testServiceDB(t)
	argo, keeper := newFakeArgoWriter(t, "current", "Healthy", "Synced")
	record := seedStartedFixture(t, db, argo.URL)

	events := repository.NewPlatformEventRepository(db)
	t.Cleanup(func() {
		db.Where("aggregate_id = ?", record.ID).Delete(&model.PlatformEvent{})
	})
	svc := newPollingTestService(t, db, events)
	ctx := context.Background()
	env, err := repository.NewEnvironmentRepository(db).FindByID(ctx, record.EnvironmentID)
	if err != nil {
		t.Fatal(err)
	}

	svc.startPolling(record.ID, record.ArgoCDApplicationName, env)
	t.Cleanup(func() { svc.stopPolling(record.ID) })

	// 多轮轮询窗口内：fake 仍是旧镜像 current + Healthy → 不得收敛 success
	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		if status := recordStatus(t, db, record.ID); status != model.DeploymentStatusRunning {
			t.Fatalf("旧镜像 Healthy 期间记录被收敛为 %s, want running（目标镜像未落地不得判终态）", status)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 目标镜像 v2 生效后（spec 参数写入 + live 镜像切换）：收敛 success，且终态事件只出现一次
	keeper.setImageTag("v2")
	keeper.setLiveTag("v2")
	waitUntil(t, 10*time.Second, func() bool {
		return recordStatus(t, db, record.ID) == model.DeploymentStatusSuccess
	}, "目标镜像生效后应收敛 success")
	time.Sleep(100 * time.Millisecond) // 多轮重入窗口：确认不会重复收敛
	requireEventCount(t, db, model.TopicDeploymentSucceeded, record.ID, 1, "终态事件应恰好一次")
}

// TestDeploymentPolling_OldDegradedDoesNotFailTarget A3 回归：旧镜像上的 Degraded
// 与尚未落地的目标部署无关，不得归因本次记录而收敛 failed；
// 仅目标镜像生效后的 Degraded 才判定失败
func TestDeploymentPolling_OldDegradedDoesNotFailTarget(t *testing.T) {
	db := testServiceDB(t)
	argo, keeper := newFakeArgoWriter(t, "current", "Degraded", "Synced")
	record := seedStartedFixture(t, db, argo.URL)

	svc := newPollingTestService(t, db, nil)
	ctx := context.Background()
	env, err := repository.NewEnvironmentRepository(db).FindByID(ctx, record.EnvironmentID)
	if err != nil {
		t.Fatal(err)
	}

	svc.startPolling(record.ID, record.ArgoCDApplicationName, env)
	t.Cleanup(func() { svc.stopPolling(record.ID) })

	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		if status := recordStatus(t, db, record.ID); status != model.DeploymentStatusRunning {
			t.Fatalf("旧镜像 Degraded 期间记录被收敛为 %s, want running（目标从未落地不得归因失败）", status)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 目标镜像 v2 生效（spec 参数 + live 镜像均切换）且 Degraded：此时才归因本次部署，收敛 failed
	keeper.setImageTag("v2")
	keeper.setLiveTag("v2")
	waitUntil(t, 10*time.Second, func() bool {
		return recordStatus(t, db, record.ID) == model.DeploymentStatusFailed
	}, "目标镜像生效后的 Degraded 应收敛 failed")
}

// TestDeploymentRecovery_StartedBeforeApply 恢复窗口回归：started_at 已写
// 但 ArgoCD 目标未写入（崩溃发生在执行起点落库后、写入前）——恢复必须补执行
// 写入链（而非仅重挂轮询），随后收敛 success
func TestDeploymentRecovery_StartedBeforeApply(t *testing.T) {
	db := testServiceDB(t)
	// fake 初始仍是旧镜像 current + Healthy：恢复若仅重挂轮询，
	// 目标永不落地、记录永不收敛（或按旧健康态误收敛但写入缺失）
	argo, keeper := newFakeArgoWriter(t, "current", "Healthy", "Synced")
	record := seedStartedFixture(t, db, argo.URL)

	events := repository.NewPlatformEventRepository(db)
	t.Cleanup(func() {
		db.Where("aggregate_id = ?", record.ID).Delete(&model.PlatformEvent{})
	})
	svc := newPollingTestService(t, db, events)

	recovered, _, err := svc.RecoverActiveDeployments(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// 共享 test_db 可能残留其他会话的在途记录，全局 expired 计数不设严格断言；
	// 本记录是否被恢复由后续「补执行写入 + 收敛 success」行为断言覆盖
	if recovered < 1 {
		t.Fatalf("目标记录应被恢复: recovered=%d", recovered)
	}

	// 恢复必须补执行写入链：fake 收到 POST/PUT（目标镜像写入）
	waitUntil(t, 5*time.Second, func() bool {
		return keeper.writeCount() >= 1
	}, "恢复应补执行 ArgoCD 写入链")
	if tag := keeper.currentImageTag(); tag != "v2" {
		t.Fatalf("写入链应落地目标镜像 v2, got %s", tag)
	}

	// 模拟 ArgoCD 完成同步：live 镜像切到 v2 后才满足收敛口径（参数 + live 双命中）
	keeper.setLiveTag("v2")

	// 写入后正常收敛 success（目标镜像 + Healthy/Synced）
	waitUntil(t, 5*time.Second, func() bool {
		return recordStatus(t, db, record.ID) == model.DeploymentStatusSuccess
	}, "补执行后应收敛 success")
	requireEventCount(t, db, model.TopicDeploymentCreated, record.ID, 1, "created 事件应恰好一次")
}

// TestDeploymentRecovery_AppliedBeforeTracking 恢复窗口回归：目标已写入
// （崩溃发生在 ArgoCD 写入后、事件发布/轮询挂载前）——恢复走幂等 apply-and-track：
// 不创建第二条记录、不覆盖终态、created/终态事件各恰好一次
func TestDeploymentRecovery_AppliedBeforeTracking(t *testing.T) {
	db := testServiceDB(t)
	// fake 已带目标镜像 v2 + Healthy/Synced：模拟写入已落地、跟踪丢失
	argo, _ := newFakeArgoWriter(t, "v2", "Healthy", "Synced")
	record := seedStartedFixture(t, db, argo.URL)

	events := repository.NewPlatformEventRepository(db)
	t.Cleanup(func() {
		db.Where("aggregate_id = ?", record.ID).Delete(&model.PlatformEvent{})
	})
	svc := newPollingTestService(t, db, events)

	if _, _, err := svc.RecoverActiveDeployments(context.Background()); err != nil {
		t.Fatal(err)
	}

	waitUntil(t, 5*time.Second, func() bool {
		return recordStatus(t, db, record.ID) == model.DeploymentStatusSuccess
	}, "目标已写入的记录恢复后应收敛 success")

	var recordCount int64
	if err := db.Model(&model.DeploymentRecord{}).
		Where("application_id = ? AND environment_id = ?", record.ApplicationID, record.EnvironmentID).
		Count(&recordCount).Error; err != nil {
		t.Fatal(err)
	}
	if recordCount != 1 {
		t.Fatalf("恢复不得创建第二条记录: count=%d", recordCount)
	}
	requireEventCount(t, db, model.TopicDeploymentCreated, record.ID, 1, "created 事件应恰好一次")
	requireEventCount(t, db, model.TopicDeploymentSucceeded, record.ID, 1, "终态事件应恰好一次")
}

// E5-4 发现 42 回归：follower 执行中断等「无进程重启」的孤儿记录由
// deployment.recoveryScanner 周期扫描（SweepOrphanedDeployments）恢复——
// started_at 已写的 running 记录补执行链收敛；本实例在执行/跟踪的记录跳过；
// started_at 为空的受理记录不重执行（排队/孤儿不可分），超时后才收敛 failed
func TestSweepOrphanedDeployments(t *testing.T) {
	db := testServiceDB(t)
	// 孤儿形态：running + started_at 已写 + ArgoCD 仍是旧镜像（执行者已死）
	argo, keeper := newFakeArgoWriter(t, "current", "Healthy", "Synced")
	orphan := seedStartedFixture(t, db, argo.URL)

	// 新鲜受理：pending + started_at 为空（执行者在 ms 内写 started_at，
	// 扫描不得重执行——与排队语义不可区分）
	fresh := seedDeploymentFixture(t, db, model.DeploymentStatusPending, "admin", argo.URL, nil)

	deploys := repository.NewDeploymentRepository(db)
	svc := newPollingTestService(t, db, nil)

	// 本实例正在执行的记录必须被跳过（防周期扫描与本地执行链重复）
	svc.executing.Store(fresh.ID, struct{}{})
	recovered, expired, err := svc.SweepOrphanedDeployments(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if recovered != 1 {
		t.Fatalf("孤儿记录应被恢复执行: recovered=%d expired=%d", recovered, expired)
	}
	// 恢复走补执行链：fake 收到目标镜像写入
	waitUntil(t, 5*time.Second, func() bool {
		return keeper.writeCount() >= 1
	}, "孤儿记录应补执行 ArgoCD 写入链")

	// 被跳过的新鲜受理保持 pending、无任何 ArgoCD 写入
	saved, err := deploys.FindByID(context.Background(), fresh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != model.DeploymentStatusPending {
		t.Fatalf("新鲜受理不得被扫描收敛或重执行: %s", saved.Status)
	}
	if keeper.writeCount() > 1 {
		t.Fatalf("被跳过记录不应触发额外写入: writes=%d", keeper.writeCount())
	}

	// 补执行后正常收敛（模拟 live 切换后）
	keeper.setLiveTag("v2")
	waitUntil(t, 10*time.Second, func() bool {
		saved, err := deploys.FindByID(context.Background(), orphan.ID)
		if err != nil {
			t.Fatal(err)
		}
		return saved.Status == model.DeploymentStatusSuccess
	}, "孤儿恢复后应收敛 success")
}
