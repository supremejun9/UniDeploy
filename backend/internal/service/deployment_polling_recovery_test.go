package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	"gorm.io/gorm"
)

// liveTag 独立于 spec，模拟 ArgoCD 已接受写入但仍报告旧工作负载。
type fakeArgoWriter struct {
	mu          sync.Mutex
	apps        map[string]map[string]any
	liveTag     string
	health      string
	syncSt      string
	writes      int
	reads       int
	refreshes   int
	posts       int
	patches     int
	syncPosts   int
	deleteCalls int
	postStatus  int
	blockReads  bool
	beforeGet   func()
	losePostAck bool
	revision    uint64
}

func newFakeArgoWriter(t *testing.T, liveTag, health, syncStatus string) (*httptest.Server, *fakeArgoWriter) {
	t.Helper()
	f := &fakeArgoWriter{apps: make(map[string]map[string]any), liveTag: liveTag, health: health, syncSt: syncStatus}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	return server, f
}

func (f *fakeArgoWriter) save(name string, manifest map[string]any) {
	f.revision++
	meta := manifest["metadata"].(map[string]any)
	if meta["uid"] == nil {
		meta["uid"] = "uid-" + strconv.FormatUint(f.revision, 10)
	}
	meta["resourceVersion"] = strconv.FormatUint(f.revision, 10)
	f.apps[name] = manifest
}

func (f *fakeArgoWriter) seedDeployment(t *testing.T, db *gorm.DB, record *model.DeploymentRecord, tag string, migrated bool) string {
	t.Helper()
	saved, err := repository.NewDeploymentRepository(db).FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	binding := saved.Application.GitOps
	if binding == nil {
		if row, berr := repository.NewApplicationGitOpsBindingRepository(db).Find(context.Background(), saved.ApplicationID, saved.EnvironmentID); berr == nil && row != nil {
			binding = row.ToBinding()
		}
	}
	target, err := resolveDeploymentTarget(saved.Application, saved.Environment, stringValue(saved.Path), stringValue(saved.TargetRevision), binding)
	if err != nil {
		t.Fatal(err)
	}
	spec := deploymentSpec(target, saved.Application, tag)
	spec.Takeover = !migrated
	manifest, err := argocd.RenderApplicationMap(spec)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.save(target.Name, manifest)
	return manifest["metadata"].(map[string]any)["uid"].(string)
}

func (f *fakeArgoWriter) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet {
		f.mu.Lock()
		beforeGet := f.beforeGet
		f.beforeGet = nil
		f.mu.Unlock()
		if beforeGet != nil {
			beforeGet()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodPost && r.URL.Path == "/api/v1/applications" {
		f.posts++
		if f.postStatus != 0 {
			w.WriteHeader(f.postStatus)
			return
		}
		var manifest map[string]any
		if r.URL.Query().Has("upsert") || json.NewDecoder(r.Body).Decode(&manifest) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		name, _ := manifest["metadata"].(map[string]any)["name"].(string)
		if f.apps[name] != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		f.save(name, manifest)
		f.writes++
		if f.losePostAck {
			f.blockReads = true
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusCreated)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")
	syncRequest := strings.HasSuffix(name, "/sync")
	name = strings.TrimSuffix(name, "/sync")
	manifest := f.apps[name]
	if r.Method == http.MethodGet {
		f.reads++
		if r.URL.Query().Get("refresh") == "hard" {
			f.refreshes++
		}
		if f.blockReads {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
	} else if r.Method == http.MethodPatch {
		f.patches++
	} else if r.Method == http.MethodPost && syncRequest {
		f.syncPosts++
	}
	project := r.URL.Query().Get("project")
	spec, _ := manifest["spec"].(map[string]any)
	if spec == nil || (!syncRequest && project != "" && spec["project"] != project) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":5}`))
		return
	}
	switch {
	case r.Method == http.MethodGet && !syncRequest:
		response := make(map[string]any, len(manifest)+1)
		for k, v := range manifest {
			response[k] = v
		}
		status := map[string]any{
			"health":  map[string]string{"status": f.health},
			"sync":    map[string]string{"status": f.syncSt},
			"summary": map[string]any{"images": []string{"registry.example.com/team/app:" + f.liveTag}},
		}
		if saved, ok := manifest["status"].(map[string]any); ok {
			status["operationState"] = saved["operationState"]
		}
		response["status"] = status
		_ = json.NewEncoder(w).Encode(response)
	case r.Method == http.MethodPatch && !syncRequest:
		var payload struct{ Patch, PatchType, Project, AppNamespace string }
		meta := manifest["metadata"].(map[string]any)
		if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.PatchType != "json" || spec["project"] != payload.Project || meta["namespace"] != payload.AppNamespace {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		patch, err := jsonpatch.DecodePatch([]byte(payload.Patch))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		raw, _ := json.Marshal(manifest)
		updated, err := patch.Apply(raw)
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		var saved map[string]any
		_ = json.Unmarshal(updated, &saved)
		f.save(name, saved)
		f.writes++
		_ = json.NewEncoder(w).Encode(saved)
	case r.Method == http.MethodDelete && !syncRequest:
		if project == "" || r.URL.Query().Get("cascade") != "false" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		delete(f.apps, name)
		f.deleteCalls++
		_, _ = w.Write([]byte(`{}`))
	case r.Method == http.MethodPost && syncRequest:
		var payload struct {
			Project string
			Infos   []any
		}
		if json.NewDecoder(r.Body).Decode(&payload) != nil || spec["project"] != payload.Project {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		manifest["status"] = map[string]any{
			"operationState": map[string]any{"phase": "Succeeded", "operation": map[string]any{"info": payload.Infos}},
		}
		_, _ = w.Write([]byte(`{}`))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeArgoWriter) setImageTag(t *testing.T, name, tag string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	manifest := f.apps[name]
	source := manifest["spec"].(map[string]any)["source"].(map[string]any)
	if _, err := argocd.PatchDeploymentImage(source, tag, "", 0); err != nil {
		t.Fatal(err)
	}
	f.save(name, manifest)
}

func (f *fakeArgoWriter) setLiveTag(tag string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.liveTag = tag
}

func (f *fakeArgoWriter) currentImageTag(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return argocd.HelmParameterValue(f.apps[name], "image.tag")
}

func (f *fakeArgoWriter) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}

func (f *fakeArgoWriter) syncCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.syncPosts
}

func (f *fakeArgoWriter) refreshCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refreshes
}

func (f *fakeArgoWriter) writeAttempts() (posts, patches int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.posts, f.patches
}

func (f *fakeArgoWriter) setBlockReads(blocked bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blockReads = blocked
}

func (f *fakeArgoWriter) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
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
	// 事件由执行链异步落库：状态已收敛不代表事件已写，立即断言在高负载下会
	// 偶发误报（事件数比状态更新晚一拍），故按收敛等待而非即时断言
	var count int64
	waitUntil(t, 5*time.Second, func() bool {
		if err := db.Model(&model.PlatformEvent{}).
			Where("topic = ? AND aggregate_type = ? AND aggregate_id = ?", topic, model.AggregateDeployment, recordID).
			Count(&count).Error; err != nil {
			t.Fatalf("统计平台事件失败: %v", err)
		}
		return count == want
	}, msg)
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
	record.ImageTag, record.StartedAt = "v2", &now
	if err := db.Model(record).Select("image_tag", "started_at").Updates(record).Error; err != nil {
		t.Fatal(err)
	}
	return record
}

func pinExistingDeploymentFixture(t *testing.T, db *gorm.DB, record *model.DeploymentRecord, uid string, applied bool) {
	t.Helper()
	saved, err := repository.NewDeploymentRepository(db).FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	binding := saved.Application.GitOps
	if binding == nil {
		if row, berr := repository.NewApplicationGitOpsBindingRepository(db).Find(context.Background(), saved.ApplicationID, saved.EnvironmentID); berr == nil && row != nil {
			binding = row.ToBinding()
		}
	}
	target, err := resolveDeploymentTarget(saved.Application, saved.Environment, stringValue(saved.Path), stringValue(saved.TargetRevision), binding)
	if err != nil {
		t.Fatal(err)
	}
	target.ArgoUID = uid
	record.Target, record.Namespace = &target, target.Namespace
	record.Path, record.TargetRevision = &target.Path, &target.Revision
	if applied {
		now := time.Now()
		record.AppliedAt = &now
	}
	if err := db.Model(record).Select("target", "namespace", "path", "target_revision", "applied_at").Updates(record).Error; err != nil {
		t.Fatal(err)
	}
}

// TestDeploymentSameTagNoChangeConvergesSuccess B12 回归：同 Tag 重部署 spec 未改动、
// ArgoCD 已 Healthy+Synced 时应直接收敛成功，不再等待不存在的 rollout 而误判超时失败。
func TestDeploymentSameTagNoChangeConvergesSuccess(t *testing.T) {
	db := testServiceDB(t)
	argo, keeper := newFakeArgoWriter(t, "v2", "Healthy", "Synced")
	record := seedStartedFixture(t, db, argo.URL)
	pinExistingDeploymentFixture(t, db, record, keeper.seedDeployment(t, db, record, "v2", true), true)

	events := repository.NewPlatformEventRepository(db)
	t.Cleanup(func() {
		db.Where("aggregate_id = ?", record.ID).Delete(&model.PlatformEvent{})
	})
	svc := newPollingTestService(t, db, events)
	saved, err := repository.NewDeploymentRepository(db).FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !svc.finishNoChangeDeployment(context.Background(), saved) {
		t.Fatal("同 Tag 无改动且 ArgoCD Healthy/Synced 时应立即收敛成功")
	}
	if got := recordStatus(t, db, record.ID); got != model.DeploymentStatusSuccess {
		t.Fatalf("同 Tag 重部署应收敛 success, got %s", got)
	}
}

// TestDeploymentPolling_OldHealthyDoesNotSucceed A3 回归：普通部署轮询必须与
// Webhook/Reconciler 同口径校验目标镜像——旧镜像上的 Healthy 不得收敛 success；
// 目标镜像生效后正常收敛且终态事件只发一次
func TestDeploymentPolling_OldHealthyDoesNotSucceed(t *testing.T) {
	db := testServiceDB(t)
	argo, keeper := newFakeArgoWriter(t, "current", "Healthy", "Synced")
	record := seedStartedFixture(t, db, argo.URL)
	pinExistingDeploymentFixture(t, db, record, keeper.seedDeployment(t, db, record, "current", true), true)

	events := repository.NewPlatformEventRepository(db)
	t.Cleanup(func() {
		db.Where("aggregate_id = ?", record.ID).Delete(&model.PlatformEvent{})
	})
	svc := newPollingTestService(t, db, events)
	svc.startPolling(record)
	t.Cleanup(func() { svc.DrainPollers(context.Background()) })

	// 多轮轮询窗口内：fake 仍是旧镜像 current + Healthy → 不得收敛 success
	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		if status := recordStatus(t, db, record.ID); status != model.DeploymentStatusRunning {
			t.Fatalf("旧镜像 Healthy 期间记录被收敛为 %s, want running（目标镜像未落地不得判终态）", status)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 目标镜像 v2 生效后（spec 参数写入 + live 镜像切换）：收敛 success，且终态事件只出现一次
	keeper.setImageTag(t, record.ArgoCDApplicationName, "v2")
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

	pinExistingDeploymentFixture(t, db, record, keeper.seedDeployment(t, db, record, "current", true), true)
	svc := newPollingTestService(t, db, nil)
	svc.startPolling(record)
	t.Cleanup(func() { svc.DrainPollers(context.Background()) })

	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		if status := recordStatus(t, db, record.ID); status != model.DeploymentStatusRunning {
			t.Fatalf("旧镜像 Degraded 期间记录被收敛为 %s, want running（目标从未落地不得归因失败）", status)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 目标镜像 v2 生效（spec 参数 + live 镜像均切换）且 Degraded：此时才归因本次部署，收敛 failed
	keeper.setImageTag(t, record.ArgoCDApplicationName, "v2")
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
	pinExistingDeploymentFixture(t, db, record, keeper.seedDeployment(t, db, record, "current", true), false)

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

	// 目标尚未写入，恢复必须补执行 PATCH。
	waitUntil(t, 5*time.Second, func() bool {
		return keeper.writeCount() >= 1
	}, "恢复应补执行 ArgoCD 写入链")
	if tag := keeper.currentImageTag(record.ArgoCDApplicationName); tag != "v2" {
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
	argo, keeper := newFakeArgoWriter(t, "v2", "Healthy", "Synced")
	record := seedStartedFixture(t, db, argo.URL)
	pinExistingDeploymentFixture(t, db, record, keeper.seedDeployment(t, db, record, "v2", true), true)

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
	pinExistingDeploymentFixture(t, db, orphan, keeper.seedDeployment(t, db, orphan, "current", true), false)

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

func TestDeploymentAdmissionPinsArgoIdentity(t *testing.T) {
	for _, tc := range []struct {
		name                string
		approval, replacing bool
		credential          bool
	}{
		{name: "queued replacement", replacing: true, credential: true},
		{name: "approved replacement", approval: true, replacing: true, credential: true},
		{name: "replacement without credential", replacing: true},
		{name: "queued name becomes occupied", credential: true},
		{name: "approved name becomes occupied", approval: true, credential: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := testServiceDB(t)
			argo, keeper := newFakeArgoWriter(t, "current", "Healthy", "Synced")
			git, gitState := newKustomizeTestGitRepo(t)
			var clusterRequests atomic.Int64
			cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				clusterRequests.Add(1)
				http.NotFound(w, r)
			}))
			t.Cleanup(cluster.Close)
			seed := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
			deploys := repository.NewDeploymentRepository(db)
			saved, err := deploys.FindByID(ctx, seed.ID)
			if err != nil {
				t.Fatal(err)
			}
			app, env := saved.Application, saved.Environment
			repo := model.GitLabRepo{Name: "pin-config", URL: git.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
			createDeploymentFixtureRow(t, db, &repo)
			dir := gitState.seedDir(t, env.Name, app.Name, "kr-local", "registry.example.com/team/"+app.Name+":current", 1)
			app.GitOps = &model.GitOpsBinding{EnvironmentID: env.ID, RepoURL: repo.URL, Revision: "master", KustomizePath: dir, ValuesPath: dir + "/kustomization.yaml", Namespace: "kr-local"}
			bindingRow := &model.ApplicationGitOpsBinding{
				ApplicationID: app.ID, EnvironmentID: env.ID, Namespace: "kr-local",
				RepoURL: repo.URL, Revision: "master", KustomizePath: dir, ValuesPath: dir + "/kustomization.yaml",
				ArgoCDApplication: seed.ArgoCDApplicationName, Project: env.Name,
			}
			if err := db.Create(bindingRow).Error; err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Unscoped().Delete(&model.ApplicationGitOpsBinding{}, "id = ?", bindingRow.ID) })
			if tc.credential {
				cred := model.RegistryCredential{Name: "pin-credential", Type: "harbor", RegistryURL: "https://registry.example.com", Username: "fixture", Secret: "fixture"}
				createDeploymentFixtureRow(t, db, &cred)
				app.RegistryCredentialID = cred.ID
			}
			if err := db.Save(app).Error; err != nil {
				t.Fatal(err)
			}
			env.RequireApproval = tc.approval
			env.DefaultApprovers = model.StringList{"reviewer"}
			env.K8sKubeconfig = "apiVersion: v1\nkind: Config\nclusters:\n- name: local\n  cluster:\n    server: " + cluster.URL + "\ncontexts:\n- name: local\n  context: {cluster: local, user: fixture}\ncurrent-context: local\nusers:\n- name: fixture\n  user: {}\n"
			if err := db.Save(env).Error; err != nil {
				t.Fatal(err)
			}
			var originalUID string
			if tc.replacing {
				originalUID = keeper.seedDeployment(t, db, seed, "current", true)
			}
			svc := newPollingTestService(t, db, nil)
			svc.SetPollingGate(func() bool { return false })
			svc.SetApplicationService(&ApplicationService{
				apps:           repository.NewApplicationRepository(db),
				envs:           repository.NewEnvironmentRepository(db),
				gitlabs:        repository.NewGitLabRepoRepository(db),
				gitopsBindings: repository.NewApplicationGitOpsBindingRepository(db),
				creds:          repository.NewRegistryCredentialRepository(db),
			})
			svc.SetMaxInflight(1)
			registerDeploymentFixtureCleanup(t, db, svc, app.ID, env.ID)
			var record *model.DeploymentRecord
			func() {
				if err := svc.acquireInflight(ctx); err != nil {
					t.Fatal(err)
				}
				defer svc.releaseInflight()
				record, err = svc.CreateDeployment(ctx, CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v2", Force: true}, middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin})
				if err != nil {
					t.Fatal(err)
				}
				if record.Target == nil || record.Target.ArgoUID != originalUID || record.StartedAt != nil ||
					(!tc.replacing && record.Target.ArgoCreateState != model.ArgoCreateAllowed) {
					t.Errorf("unexpected admission snapshot: %+v", record)
				}
				// 受理阶段（首次创建分支）会执行一次只读 K8s Deployment 存量探测，
				// 此处清零以断言「身份变化后的执行阶段零集群调用」
				clusterRequests.Store(0)
				keeper.seedDeployment(t, db, seed, "current", true)
			}()
			if tc.approval {
				reviewer := seedApprovalActor(t, db, "reviewer", model.RoleOps)
				if ok, err := repository.NewApprovalRepository(db).ApproveTx(ctx, record.ID, reviewer.ID, ""); err != nil || !ok {
					t.Fatalf("approve: %v %v", ok, err)
				}
				if _, err := svc.ExecuteApprovedDeployment(ctx, record.ID); errx.Code(err) != 40901 {
					t.Fatalf("identity change must return conflict: %v", err)
				}
			} else {
				waitForBackgroundChain(t, svc, record.ID)
			}
			current, err := deploys.FindByID(ctx, record.ID)
			if err != nil || current.Status != model.DeploymentStatusFailed || current.AppliedAt != nil || current.FinishedAt == nil {
				t.Fatalf("identity change must end without applying: %+v %v", current, err)
			}
			if posts, patches := keeper.writeAttempts(); posts != 0 || patches != 0 || clusterRequests.Load() != 0 || len(gitState.commits()) != 0 {
				t.Fatalf("identity change must not write: POST=%d PATCH=%d K8s=%d Git=%d", posts, patches, clusterRequests.Load(), len(gitState.commits()))
			}
		})
	}
}

func TestDeploymentCreateConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		postStatus int
		alter      string
	}{
		{name: "accepted but acknowledgment lost"},
		{name: "same name without creation marker", alter: "marker"},
		{name: "same marker with different release name", alter: "release"},
		{name: "old dispatch without original source digest", alter: "missing-digest"},
		{name: "absent after confirmation window", postStatus: http.StatusBadGateway},
		{name: "HTTP rejection alone does not settle a sent request", postStatus: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			// 受理后的队列位次查询和后台执行并发访问数据库，不能共用单连接事务。
			db := testServiceDB(t)
			argo, keeper := newFakeArgoWriter(t, "v2", "Healthy", "Synced")
			keeper.mu.Lock()
			keeper.postStatus, keeper.losePostAck = tc.postStatus, tc.postStatus == 0
			keeper.mu.Unlock()
			seed := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
			// 首次建 ArgoCD 应用前后有集群存量 Deployment 探测护栏：fixture 默认假 kubeconfig
			// 会被 fail-closed 拦死，改指 404 空集群（探测=无同名存量，放行）
			cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.NotFound(w, r)
			}))
			t.Cleanup(cluster.Close)
			seedEnv := seed.Environment
			if seedEnv == nil {
				byID, err := repository.NewDeploymentRepository(db).FindByID(ctx, seed.ID)
				if err != nil {
					t.Fatal(err)
				}
				seedEnv = byID.Environment
			}
			seedEnv.K8sKubeconfig = "apiVersion: v1\nkind: Config\nclusters:\n- name: local\n  cluster:\n    server: " + cluster.URL + "\ncontexts:\n- name: local\n  context: {cluster: local, user: fixture}\ncurrent-context: local\nusers:\n- name: fixture\n  user: {}\n"
			if err := db.Save(seedEnv).Error; err != nil {
				t.Fatal(err)
			}
			events := repository.NewPlatformEventRepository(db)
			svc := newPollingTestService(t, db, events)
			svc.SetPollingGate(func() bool { return false })
			registerDeploymentFixtureCleanup(t, db, svc, seed.ApplicationID, seed.EnvironmentID)
			record, err := svc.CreateDeployment(ctx, CreateDeploymentInput{ApplicationID: seed.ApplicationID, EnvironmentID: seed.EnvironmentID, ImageTag: "v2"}, middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin})
			if err != nil {
				t.Fatal(err)
			}
			waitForBackgroundChain(t, svc, record.ID)
			assertState := func(status string, applied bool) {
				t.Helper()
				saved, err := svc.deploys.FindByID(ctx, record.ID)
				if err != nil || saved.Status != status || (saved.AppliedAt != nil) != applied || (saved.FinishedAt != nil) != model.IsTerminalDeploymentStatus(saved.Status) {
					t.Fatalf("saved deployment: %+v err=%v; want status=%s applied=%v", saved, err, status, applied)
				}
				if posts, patches := keeper.writeAttempts(); posts != 1 || patches != 0 {
					t.Fatalf("creation must never be sent again: POST=%d PATCH=%d", posts, patches)
				}
			}
			assertUnconfirmed := func() {
				t.Helper()
				assertState(model.DeploymentStatusPending, false)
				detail, err := svc.GetDeploymentStatus(ctx, record.ID)
				if err != nil || !strings.Contains(detail.Error, "不会自动重发") {
					t.Fatalf("missing pending confirmation status: %+v %v", detail, err)
				}
				requireEventCount(t, db, model.TopicDeploymentFailed, record.ID, 0, "回执不明不发失败事件")
				requireEventCount(t, db, model.TopicDeploymentSucceeded, record.ID, 0, "回执不明不发成功事件")
			}
			assertUnconfirmed()

			restarted := newPollingTestService(t, db, events)
			restarted.SetPollingGate(func() bool { return false })
			recoverRecord := func() {
				t.Helper()
				if _, _, err := restarted.RecoverActiveDeployments(ctx); err != nil {
					t.Fatal(err)
				}
			}
			recoverRecord()
			assertUnconfirmed()
			past := time.Now().Add(-restarted.pollTimeout - 10*time.Minute)
			if err := db.Model(record).UpdateColumns(map[string]any{"started_at": past, "updated_at": past}).Error; err != nil {
				t.Fatal(err)
			}
			cutoff := time.Now().Add(-time.Minute)
			if expired, err := restarted.FailStaleActiveDeployments(ctx, time.Minute); err != nil || expired != 0 {
				t.Fatalf("ambiguous creation cannot be expired by generic cleanup: %d %v", expired, err)
			}
			switch tc.alter {
			case "marker":
				keeper.seedDeployment(t, db, seed, "v2", true)
			case "release":
				keeper.mu.Lock()
				manifest := keeper.apps[record.ArgoCDApplicationName]
				helm := manifest["spec"].(map[string]any)["source"].(map[string]any)["helm"].(map[string]any)
				helm["releaseName"] = "different-release"
				keeper.mu.Unlock()
			case "missing-digest":
				if err := db.Model(record).UpdateColumn("target", gorm.Expr("target - 'argo_create_helm_digest'")).Error; err != nil {
					t.Fatal(err)
				}
			}
			keeper.setBlockReads(false)
			admin := seedApprovalActor(t, db, "receipt-reviewer", model.RoleAdmin)
			if tc.alter != "" {
				// 应用存在但证据不符：不存在路径不适用，继续挂起并占用互斥
				recoverRecord()
				if _, err := restarted.ConfirmDeploymentWrite(ctx, record.ID, admin, "UAT-104", "127.0.0.1"); errx.Code(err) != 40901 {
					t.Fatalf("confirmation without original evidence must conflict: %v", err)
				}
				assertUnconfirmed()
				if _, err := restarted.CreateDeployment(ctx, CreateDeploymentInput{ApplicationID: seed.ApplicationID, EnvironmentID: seed.EnvironmentID, ImageTag: "v3"}, admin); errx.Code(err) != 40901 {
					t.Fatalf("unconfirmed write must continue blocking another deployment: %v", err)
				}
				return
			}
			if tc.postStatus != 0 {
				// 回查持续确认应用不存在且超过宽限期：判定创建未落地，自动收敛失败并释放互斥
				recoverRecord()
				saved, err := restarted.deploys.FindByID(ctx, record.ID)
				if err != nil || saved.Status != model.DeploymentStatusFailed || saved.AppliedAt != nil || saved.FinishedAt == nil {
					t.Fatalf("absent create past grace must converge to failed: %+v err=%v", saved, err)
				}
				if posts, _ := keeper.writeAttempts(); posts != 1 {
					t.Fatalf("convergence must never resend the create: POST=%d", posts)
				}
				requireEventCount(t, db, model.TopicDeploymentFailed, record.ID, 1, "创建未落地收敛发失败事件")
				if _, err := restarted.ConfirmDeploymentWrite(ctx, record.ID, admin, "UAT-104", "127.0.0.1"); errx.Code(err) != 40901 {
					t.Fatalf("settled deployment must reject further confirmation: %v", err)
				}
				var active int64
				if err := db.Model(&model.DeploymentRecord{}).
					Where("application_id = ? AND environment_id = ? AND status IN ?", seed.ApplicationID, seed.EnvironmentID,
						[]string{model.DeploymentStatusPendingApproval, model.DeploymentStatusApproved, model.DeploymentStatusPending, model.DeploymentStatusRunning}).
					Count(&active).Error; err != nil || active != 0 {
					t.Fatalf("absent create must release the app+env mutex: active=%d err=%v", active, err)
				}
				return
			}
			t.Cleanup(func() { db.Where("resource_id = ?", record.ID).Delete(&model.AuditLog{}) })
			keeper.mu.Lock()
			keeper.beforeGet = func() {
				if err := db.Model(&model.Environment{}).Where("id = ?", seed.EnvironmentID).UpdateColumn("is_active", false).Error; err != nil {
					t.Errorf("deactivate fixture environment: %v", err)
				}
			}
			keeper.mu.Unlock()
			if _, err := restarted.ConfirmDeploymentWrite(ctx, record.ID, admin, "UAT-104", "127.0.0.1"); errx.Code(err) != 40901 {
				t.Fatalf("environment deactivated during read must block confirmation: %v", err)
			}
			assertUnconfirmed()
			if err := db.Model(&model.Environment{}).Where("id = ?", seed.EnvironmentID).UpdateColumn("is_active", true).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := restarted.ConfirmDeploymentWrite(ctx, record.ID, admin, " UAT-104 ", "127.0.0.1"); err != nil {
				t.Fatal(err)
			}
			if _, err := restarted.ConfirmDeploymentWrite(ctx, record.ID, admin, "UAT-104", "127.0.0.1"); errx.Code(err) != 40901 {
				t.Fatalf("duplicate confirmation must conflict: %v", err)
			}
			var audits []model.AuditLog
			if err := db.Where("resource_id = ? AND action = ?", record.ID, model.AuditDeploymentConfirmWrite).Find(&audits).Error; err != nil ||
				len(audits) != 1 || audits[0].Detail["reason"] != "UAT-104" || audits[0].Detail["write_kind"] != model.DeploymentWriteCreate {
				t.Fatalf("only the successful confirmation must be audited with its original evidence: %+v %v", audits, err)
			}
			if updated, err := restarted.deploys.TransitionStaleToFailed(ctx, record.ID, model.DeploymentStatusPending, cutoff, time.Now()); err != nil || updated {
				t.Fatalf("a stale timeout decision must not overwrite a recent write confirmation: %v %v", updated, err)
			}
			assertState(model.DeploymentStatusPending, true)
			requireEventCount(t, db, model.TopicDeploymentSucceeded, record.ID, 0, "确认写入不等于部署成功")
			saved, err := restarted.deploys.FindByID(ctx, record.ID)
			if err != nil || saved.Target == nil || saved.Target.ArgoUID == "" || saved.Target.ArgoCreateState != "" {
				t.Fatalf("UID and application checkpoint must both persist: %+v %v", saved, err)
			}
			live, err := restarted.argo(saved.Environment).GetApplicationInProject(ctx, saved.Target.Name, saved.Target.Project)
			if err != nil || checkDeploymentArgoUID(live, saved.Target.ArgoUID) != nil {
				t.Fatalf("the persisted UID must match the created Application: %v", err)
			}
			if recovered, expired, err := restarted.RecoverActiveDeployments(ctx); err != nil || recovered != 1 || expired != 0 {
				t.Fatalf("restart must restore observation for a recently confirmed write: %d %d %v", recovered, expired, err)
			}
			requireEventCount(t, db, model.TopicDeploymentCreated, record.ID, 1, "恢复不重复发布 created")
			if _, handled, err := restarted.HandleArgoCDStatusChange(ctx, saved.Target.Name); err != nil || !handled {
				t.Fatalf("confirmed application should be observable: %v %v", handled, err)
			}
			assertState(model.DeploymentStatusSuccess, true)
			requireEventCount(t, db, model.TopicDeploymentSucceeded, record.ID, 1, "确认创建后只发一个成功事件")
		})
	}
}

func TestDeploymentRecoveryDoesNotInferArgoIdentity(t *testing.T) {
	db := testServiceDB(t)
	argo, keeper := newFakeArgoWriter(t, "current", "Healthy", "Synced")
	record := seedStartedFixture(t, db, argo.URL)
	keeper.seedDeployment(t, db, record, "current", true)
	svc := newPollingTestService(t, db, nil)
	if _, _, err := svc.RecoverActiveDeployments(context.Background()); err != nil {
		t.Fatal(err)
	}
	if status := recordStatus(t, db, record.ID); status != model.DeploymentStatusFailed {
		t.Fatalf("an old, unapplied record cannot infer target identity: %s", status)
	}
	if posts, patches := keeper.writeAttempts(); posts != 0 || patches != 0 {
		t.Fatalf("unexpected write without a pinned target: POST=%d PATCH=%d", posts, patches)
	}
}
