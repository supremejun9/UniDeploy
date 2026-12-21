package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

type failpathArgo struct {
	mu         sync.Mutex
	failMode   string
	patches    int
	syncs      int
	creates    int
	lastSync   fakeArgoSync
	store      *fakeArgoAppStore
	patchProbe func()
}

func (f *failpathArgo) setFailMode(mode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failMode = mode
}

func (f *failpathArgo) counts() (patches, syncs, creates int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.patches, f.syncs, f.creates
}

func (f *failpathArgo) syncRequest() fakeArgoSync {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastSync
}

func (f *failpathArgo) setPatchProbe(probe func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.patchProbe = probe
}

func (f *failpathArgo) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/applications", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		if r.Method == http.MethodPost {
			f.creates++
		}
		reject := f.failMode == "create-rejected"
		f.mu.Unlock()
		if reject && r.Method == http.MethodPost {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.store.create(w, r)
	})
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, r *http.Request) {
		name, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/applications/"), "/")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case action == "sync" && r.Method == http.MethodPost:
			var request fakeArgoSync
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.mu.Lock()
			f.syncs++
			f.lastSync = request
			mode := f.failMode
			f.mu.Unlock()
			switch mode {
			case "sync-rejected":
				w.WriteHeader(http.StatusBadRequest)
			case "sync-unknown":
				w.WriteHeader(http.StatusGatewayTimeout)
			default:
				if !f.store.recordSync(name, request) {
					w.WriteHeader(http.StatusNotFound)
				}
			}
		case action == "" && r.Method == http.MethodGet:
			f.store.get(w, r, name, map[string]any{
				"health": map[string]string{"status": "Healthy"},
				"sync":   map[string]string{"status": "Synced"},
			})
		case action == "" && r.Method == http.MethodPatch:
			f.mu.Lock()
			f.patches++
			mode, probe := f.failMode, f.patchProbe
			f.mu.Unlock()
			if probe != nil {
				probe()
			}
			if mode == "patch" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			f.store.patch(w, r, name)
		case action == "resource-tree" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"nodes":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	return mux
}

func startFailpathArgoCD(t *testing.T) (*httptest.Server, *failpathArgo) {
	t.Helper()
	fake := &failpathArgo{store: newFakeArgoAppStore()}
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	return server, fake
}

// assertRollbackFailpathConsistency 断言回滚故障路径的不变量：
// 平台存在可追溯的 failed 回滚记录（rollback_from 指向目标）、活跃互斥已释放
func assertRollbackFailpathConsistency(t *testing.T, appID, envID, targetID, marker string) {
	t.Helper()
	var rec model.DeploymentRecord
	if err := testDB.Where("application_id = ? AND environment_id = ? AND description = ?", appID, envID, marker).
		Order("created_at DESC").First(&rec).Error; err != nil {
		t.Fatalf("回滚失败后应存在可追溯的回滚记录: %v", err)
	}
	if rec.Status != model.DeploymentStatusFailed {
		t.Fatalf("ArgoCD 失败后回滚记录应补偿收敛为 failed，实际 %s", rec.Status)
	}
	if rec.FinishedAt == nil {
		t.Fatal("收敛为 failed 时应写入 finished_at")
	}
	if rec.RollbackFrom == nil || *rec.RollbackFrom != targetID {
		t.Fatalf("rollback_from 应指向被回滚记录 %s，实际 %v", targetID, rec.RollbackFrom)
	}
	if rec.ErrorMessage == "" {
		t.Fatal("回滚失败应收敛写入系统 error_message")
	}
	assertActiveReleased(t, appID, envID)
}

// assertActiveReleased 断言该应用该环境无任何在途部署（活跃互斥索引已释放）
func assertActiveReleased(t *testing.T, appID, envID string) {
	t.Helper()
	var active int64
	if err := testDB.Model(&model.DeploymentRecord{}).
		Where("application_id = ? AND environment_id = ? AND status IN ?", appID, envID, repository.ActiveDeploymentStatuses()).
		Count(&active).Error; err != nil {
		t.Fatalf("查询在途部署失败: %v", err)
	}
	if active != 0 {
		t.Fatalf("活跃互斥应已释放，仍有 %d 条在途部署", active)
	}
}

// 场景一：ArgoCD PATCH 500 且回读未见更新，回滚记录收敛 failed，
// 历史不被预污染（3.1），活跃互斥释放
func TestRollbackPatchFailureConverged(t *testing.T) {
	server := newTestServer(t)
	argoSrv, fake := startFailpathArgoCD(t)
	appID, envID := createAppAndEnv(t, server, "rb-patch-fail", "staging-rb-pf", argoSrv.URL)

	targetID := createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.2")
	_ = createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.3")

	const marker = "patch 注入故障回滚"
	fake.setFailMode("patch")
	envelope := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+targetID+"/rollback", developerTok, map[string]any{
		"reason": marker,
	}), http.StatusCreated, 0)
	var result struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(envelope.Data, &result); err != nil || result.ID == "" {
		t.Fatalf("缺少已受理回滚 ID：%v", err)
	}
	cleanupDeploymentRecord(t, result.ID)
	waitDeploymentConverged(t, result.ID, model.DeploymentStatusFailed)

	assertRollbackFailpathConsistency(t, appID, envID, targetID, marker)

	// 3.1：回滚失败历史不被预污染——v1.2.3 实际仍在运行，保持 success
	assertLaterNotMarkedRollback(t, appID, envID, "v1.2.3")
}

func makeRollbackManual(t *testing.T, fake *failpathArgo, targetID string) string {
	t.Helper()
	name := deploymentStatusByID(t, targetID).ArgoCDApplicationName
	live := fake.store.response(name, nil)
	spec := live["spec"].(map[string]any)
	delete(spec["syncPolicy"].(map[string]any), "automated")
	fake.store.put(live)
	return name
}

func TestRollbackSyncFailureConverged(t *testing.T) {
	server := newTestServer(t)
	argoSrv, fake := startFailpathArgoCD(t)
	appID, envID := createAppAndEnv(t, server, "rb-sync-fail", "staging-rb-sf", argoSrv.URL)

	targetID := createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.2")
	_ = createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.3")
	name := makeRollbackManual(t, fake, targetID)
	patchesBefore, syncsBefore, createsBefore := fake.counts()

	const marker = "sync 注入故障回滚"
	fake.setFailMode("sync-rejected")
	envelope := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+targetID+"/rollback", developerTok, map[string]any{
		"reason": marker,
	}), http.StatusCreated, 0)
	var result struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(envelope.Data, &result); err != nil || result.ID == "" {
		t.Fatalf("缺少已受理回滚 ID：%v", err)
	}
	cleanupDeploymentRecord(t, result.ID)
	waitForIntegrationCondition(t, "回滚同步拒绝证据落库", func() bool {
		_, syncs, _ := fake.counts()
		rec := deploymentStatusByID(t, result.ID)
		return syncs == syncsBefore+1 && rec.RollbackSyncUnconfirmed()
	})
	if rec := deploymentStatusByID(t, result.ID); !rec.RollbackSyncUnconfirmed() || rec.Status != model.DeploymentStatusPending || rec.FinishedAt != nil {
		t.Fatalf("HTTP 拒绝不能替代本次同步证据：status=%s applied_at=%v", rec.Status, rec.AppliedAt)
	}
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok,
		map[string]any{"application_id": appID, "environment_id": envID, "image_tag": "v1.2.4"}), http.StatusConflict, 40901)
	if !fake.store.recordSyncPhase(name, fake.syncRequest(), "Failed") {
		t.Fatal("构造本次回滚同步的失败证据未成功")
	}
	deploySvc, _ := newRecoveryServices()
	deploySvc.SetPollingGate(func() bool { return false })
	ctx := context.Background()
	if _, expired, err := deploySvc.SweepOrphanedDeployments(ctx); expired != 0 || err != nil {
		t.Fatalf("失败回执只应确认写入：expired=%d err=%v", expired, err)
	}
	if rec := deploymentStatusByID(t, result.ID); rec.AppliedAt == nil || rec.Status != model.DeploymentStatusPending {
		t.Fatalf("记录应已确认但尚未收敛：status=%s applied_at=%v", rec.Status, rec.AppliedAt)
	}
	if _, handled, err := deploySvc.HandleArgoCDStatusChange(ctx, name); !handled || err != nil {
		t.Fatalf("应按本次同步失败收敛，即使 Argo 应用仍 Healthy：handled=%v err=%v", handled, err)
	}
	assertRollbackFailpathConsistency(t, appID, envID, targetID, marker)
	if patches, syncs, creates := fake.counts(); patches != patchesBefore+1 || syncs != syncsBefore+1 || creates != createsBefore {
		t.Fatalf("回滚应只 PATCH 一次、尝试同步一次：create=%d patch=%d sync=%d", creates, patches, syncs)
	}
	if tag := argocd.HelmParameterValue(fake.store.response(name, nil), "image.tag"); tag != "v1.2.2" {
		t.Fatalf("发生同步拒绝时，镜像参数已写入；实际 %q", tag)
	}
	assertLaterNotMarkedRollback(t, appID, envID, "v1.2.3")
}

func TestRollbackSyncUnknownRecoversWithoutResending(t *testing.T) {
	server := newTestServer(t)
	argoSrv, fake := startFailpathArgoCD(t)
	appID, envID := createAppAndEnv(t, server, "rb-sync-unknown", "staging-rb-su", argoSrv.URL)
	sweepInFlightRecords(t)
	targetID := createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.2")
	_ = createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.3")
	name := makeRollbackManual(t, fake, targetID)
	patchesBefore, syncsBefore, createsBefore := fake.counts()
	fake.setFailMode("sync-unknown")

	intent := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+targetID+"/rollback", developerTok,
		map[string]any{"reason": "回滚同步回执不明"}), http.StatusCreated, 0)
	var result struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(intent.Data, &result); err != nil || result.ID == "" {
		t.Fatalf("缺少已受理的回滚记录：%v", err)
	}
	cleanupDeploymentRecord(t, result.ID)
	waitForIntegrationCondition(t, "回滚同步派发落库", func() bool {
		_, syncs, _ := fake.counts()
		rec := deploymentStatusByID(t, result.ID)
		return syncs == syncsBefore+1 && rec.RollbackSyncUnconfirmed()
	})
	assertUnconfirmed := func() {
		t.Helper()
		rec := deploymentStatusByID(t, result.ID)
		if !rec.RollbackSyncUnconfirmed() || rec.Status != model.DeploymentStatusPending || rec.FinishedAt != nil {
			t.Fatalf("回执不明时应继续占用发布互斥：status=%s sent_at=%v applied_at=%v", rec.Status, rec.RollbackSyncSentAt, rec.AppliedAt)
		}
		assertLaterNotMarkedRollback(t, appID, envID, "v1.2.3")
	}
	assertUnconfirmed()
	status := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+result.ID+"/status", developerTok, nil), http.StatusOK, 0)
	var statusView struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(status.Data, &statusView); err != nil || !strings.Contains(statusView.Error, "待确认") {
		t.Fatalf("状态接口未说明同步待确认：%q (%v)", statusView.Error, err)
	}
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok,
		map[string]any{"application_id": appID, "environment_id": envID, "image_tag": "v1.2.4"}), http.StatusConflict, 40901)

	if err := testDB.Model(&model.DeploymentRecord{}).Where("id = ?", result.ID).
		Update("started_at", time.Now().Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	stale, err := repository.NewDeploymentRepository(testDB).ListStaleActive(context.Background(), time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range stale {
		if rec.ID == result.ID {
			t.Fatal("同步待确认的回滚不应进入普通超时清理")
		}
	}

	request := fake.syncRequest()
	if len(request.Infos) != 1 || request.Infos[0]["name"] != argocd.SyncRequestInfo || request.Infos[0]["value"] != "rollback:"+result.ID {
		t.Fatalf("回滚同步缺少本次唯一标记：%v", request.Infos)
	}
	if !fake.store.recordSync(name, fakeArgoSync{Project: request.Project, Infos: []map[string]string{{"name": argocd.SyncRequestInfo, "value": "rollback:another-record"}}}) {
		t.Fatal("构造旧同步标记失败")
	}
	deploySvc, _ := newRecoveryServices()
	deploySvc.SetPollingGate(func() bool { return false })
	if _, expired, err := deploySvc.RecoverActiveDeployments(context.Background()); err != nil || expired != 0 {
		t.Fatalf("回查不应结束待确认回滚：expired=%d err=%v", expired, err)
	}
	assertUnconfirmed()

	if !fake.store.recordSyncPhase(name, request, "Running") {
		t.Fatal("构造本次同步回执失败")
	}
	if _, expired, err := deploySvc.SweepOrphanedDeployments(context.Background()); err != nil || expired != 0 {
		t.Fatalf("回查同步回执失败：expired=%d err=%v", expired, err)
	}
	confirmed := deploymentStatusByID(t, result.ID)
	if confirmed.AppliedAt == nil || confirmed.Status != model.DeploymentStatusPending {
		t.Fatalf("补回执只能确认写入，不能推断部署终态：applied_at=%v status=%s", confirmed.AppliedAt, confirmed.Status)
	}
	ctx := context.Background()
	if _, handled, err := deploySvc.HandleArgoCDStatusChange(ctx, name); handled || err == nil {
		t.Fatalf("本次同步仍在运行，不可用旧健康结算：handled=%v err=%v", handled, err)
	}
	if n, err := deploySvc.ReconcileTimedOutDeployments(ctx); n != 0 || err != nil {
		t.Fatalf("确认回执后观察窗口应重算：count=%d err=%v", n, err)
	}
	if !fake.store.recordSync(name, request) {
		t.Fatal("构造本次同步成功证据失败")
	}
	if _, handled, err := deploySvc.HandleArgoCDStatusChange(ctx, name); !handled || err != nil {
		t.Fatalf("应观测到本次同步成功：handled=%v err=%v", handled, err)
	}
	rec := waitDeploymentConverged(t, result.ID, model.DeploymentStatusSuccess)
	if rec.AppliedAt == nil || rec.RollbackSyncSentAt == nil {
		t.Fatal("确认后应同时保留派发和写入证据")
	}
	assertActiveReleased(t, appID, envID)
	if patches, syncs, creates := fake.counts(); patches != patchesBefore+1 || syncs != syncsBefore+1 || creates != createsBefore {
		t.Fatalf("恢复应只回查，不重发写入：create=%d patch=%d sync=%d", creates, patches, syncs)
	}
}

// 本地事务失败时允许只读预检，但不得写 ArgoCD 或遗留活跃回滚记录。
func TestRollbackLocalDBFailureSkipsExternal(t *testing.T) {
	server := newTestServer(t)
	argoSrv, fake := startFailpathArgoCD(t)
	appID, envID := createAppAndEnv(t, server, "rb-db-fail", "staging-rb-df", argoSrv.URL)

	targetID := createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.2")
	_ = createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.3")

	// marker 须为 ASCII：注入函数按 marker 派生触发器/函数名（标识符不可含空格）
	const marker = "rollback-db-fail-inject"
	injectDeploymentCreateFailure(t, marker)

	patchesBefore, syncsBefore, createsBefore := fake.counts()
	w := doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+targetID+"/rollback", developerTok, map[string]any{
		"reason": marker,
	})
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("本地落库失败应返回 500，实际 %d，响应 %s", w.Code, w.Body.String())
	}

	patches, syncs, creates := fake.counts()
	if patches != patchesBefore || syncs != syncsBefore || creates != createsBefore {
		t.Fatalf("落库失败时不应写 ArgoCD：patch %d→%d sync %d→%d create %d→%d",
			patchesBefore, patches, syncsBefore, syncs, createsBefore, creates)
	}

	// 事务整体回滚：无孤儿回滚记录，v1.2.3 未被标记 rollback
	var count int64
	if err := testDB.Model(&model.DeploymentRecord{}).
		Where("application_id = ? AND environment_id = ? AND description = ?", appID, envID, marker).
		Count(&count).Error; err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if count != 0 {
		t.Fatalf("落库失败时不应留有回滚记录，实际 %d 条", count)
	}
	var later model.DeploymentRecord
	if err := testDB.Where("application_id = ? AND environment_id = ? AND image_tag = ?", appID, envID, "v1.2.3").
		First(&later).Error; err != nil {
		t.Fatalf("查询 v1.2.3 记录失败: %v", err)
	}
	if later.Status != model.DeploymentStatusSuccess {
		t.Fatalf("落库失败时 v1.2.3 不应被标记 rollback，实际 %s", later.Status)
	}
	assertActiveReleased(t, appID, envID)
}

// assertLaterMarkedRollback 断言指定镜像的历史成功部署已标记为 rollback
func assertLaterMarkedRollback(t *testing.T, appID, envID, imageTag string) {
	t.Helper()
	var rec model.DeploymentRecord
	if err := testDB.Where("application_id = ? AND environment_id = ? AND image_tag = ?", appID, envID, imageTag).
		Order("created_at DESC").First(&rec).Error; err != nil {
		t.Fatalf("查询 %s 记录失败: %v", imageTag, err)
	}
	if rec.Status != model.DeploymentStatusRollback {
		t.Fatalf("%s 应已标记为 rollback，实际 %s", imageTag, rec.Status)
	}
}

// assertLaterNotMarkedRollback 断言指定镜像的历史记录保持 success（3.1：
// 回滚失败时历史不被预污染——旧版本实际仍在运行，改写只反映已证实的结果）
func assertLaterNotMarkedRollback(t *testing.T, appID, envID, imageTag string) {
	t.Helper()
	var rec model.DeploymentRecord
	if err := testDB.Where("application_id = ? AND environment_id = ? AND image_tag = ?", appID, envID, imageTag).
		Order("created_at DESC").First(&rec).Error; err != nil {
		t.Fatalf("查询 %s 记录失败: %v", imageTag, err)
	}
	if rec.Status != model.DeploymentStatusSuccess {
		t.Fatalf("%s 应保持 success（回滚失败不得预污染历史），实际 %s", imageTag, rec.Status)
	}
}
