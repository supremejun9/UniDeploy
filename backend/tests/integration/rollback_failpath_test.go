package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// failpathArgo 可注入故障的假 ArgoCD：failMode 为空时全部成功，
// "patch" 时 PUT（镜像参数 patch）返回 500，"sync" 时 POST sync 返回 500。
// 计数器用于断言回滚路径是否触达 ArgoCD（先落库后调外部的顺序验证）
type failpathArgo struct {
	mu       sync.Mutex
	failMode string
	puts     int
	syncs    int
	upserts  int
	store    *fakeArgoAppStore
}

func (f *failpathArgo) setFailMode(mode string) {
	f.mu.Lock()
	f.failMode = mode
	f.mu.Unlock()
}

func (f *failpathArgo) counts() (puts, syncs, upserts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.puts, f.syncs, f.upserts
}

func (f *failpathArgo) handler() http.Handler {
	// live 应用存储：PUT（镜像参数 patch）后的 spec 在 GET 中反映——部署/回滚
	// 轮询以 GET spec 的 image.tag 与记录目标镜像比对收敛 success（T2 语义）；
	// 未 PATCH 过时返回模板 live 应用（image.tag=v1.2.3、replicaCount=5）
	f.store = newFakeArgoAppStore()
	liveApp := func(name string) string {
		return fmt.Sprintf(`{"metadata":{"name":%q},"spec":{"source":{"repoURL":"https://git.example.com/team/x.git",`+
			`"targetRevision":"main","path":"k8s/x","helm":{"parameters":[{"name":"image.tag","value":"v1.2.3"}]}}},`+
			`"status":{"health":{"status":"Healthy"},"sync":{"status":"Synced"}}}`, name)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/applications", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			f.mu.Lock()
			f.upserts++
			f.mu.Unlock()
			f.store.put(payload)
		}
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")
		parts := strings.Split(rest, "/")
		name, action := parts[0], ""
		if len(parts) > 1 {
			action = parts[1]
		}
		w.Header().Set("Content-Type", "application/json")
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case action == "sync" && r.Method == http.MethodPost:
			if f.failMode == "sync" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			f.syncs++
			_, _ = w.Write([]byte(`{}`))
		case action == "" && r.Method == http.MethodGet:
			if f.store.hasSpec(name) {
				resp := f.store.response(name, map[string]any{
					"health": map[string]string{"status": "Healthy"},
					"sync":   map[string]string{"status": "Synced"},
				})
				_ = json.NewEncoder(w).Encode(resp)
				return
			}
			_, _ = w.Write([]byte(liveApp(name)))
		case action == "" && r.Method == http.MethodPut:
			if f.failMode == "patch" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			f.puts++
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			f.store.putNamed(name, payload)
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	return mux
}

func startFailpathArgoCD(t *testing.T) (*httptest.Server, *failpathArgo) {
	t.Helper()
	fake := &failpathArgo{}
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

// 场景一：ArgoCD patch 失败（PUT 500）——回滚记录已先落库，故障后补偿收敛 failed，
// 历史不被预污染（3.1），活跃互斥释放
func TestRollbackPatchFailureConverged(t *testing.T) {
	server := newTestServer(t)
	argoSrv, fake := startFailpathArgoCD(t)
	appID, envID := createAppAndEnv(t, server, "rb-patch-fail", "staging-rb-pf", argoSrv.URL)

	targetID := createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.2")
	_ = createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.3")

	const marker = "patch 注入故障回滚"
	fake.setFailMode("patch")
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+targetID+"/rollback", developerTok, map[string]any{
		"reason": marker,
	}), http.StatusServiceUnavailable, 50301)

	assertRollbackFailpathConsistency(t, appID, envID, targetID, marker)

	// 3.1：回滚失败历史不被预污染——v1.2.3 实际仍在运行，保持 success
	assertLaterNotMarkedRollback(t, appID, envID, "v1.2.3")
}

// 场景二：ArgoCD sync 失败（POST sync 500）——patch 已到达 ArgoCD 但同步未触发，
// 回滚记录同样补偿收敛 failed 并释放互斥
func TestRollbackSyncFailureConverged(t *testing.T) {
	server := newTestServer(t)
	argoSrv, fake := startFailpathArgoCD(t)
	appID, envID := createAppAndEnv(t, server, "rb-sync-fail", "staging-rb-sf", argoSrv.URL)

	targetID := createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.2")
	_ = createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.3")

	const marker = "sync 注入故障回滚"
	fake.setFailMode("sync")
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+targetID+"/rollback", developerTok, map[string]any{
		"reason": marker,
	}), http.StatusServiceUnavailable, 50301)

	assertRollbackFailpathConsistency(t, appID, envID, targetID, marker)

	// patch 已成功提交：至少一次 PUT 到达 ArgoCD（故障定位在 sync 阶段）
	puts, syncs, _ := fake.counts()
	if puts == 0 {
		t.Fatal("sync 失败场景应已成功提交镜像参数 patch")
	}
	if syncs != 0 {
		t.Fatalf("sync 注入故障时不应有成功的 sync 调用，实际 %d 次", syncs)
	}
	// 3.1：sync 失败=同步未触发，集群仍运行 v1.2.3，历史同样不被预污染
	assertLaterNotMarkedRollback(t, appID, envID, "v1.2.3")
}

// 场景三：本地落库失败（触发器注入）——改序后落库先于 ArgoCD：
// 事务整体回滚，不产生孤儿记录、不触达 ArgoCD、活跃互斥不被占用
func TestRollbackLocalDBFailureSkipsExternal(t *testing.T) {
	server := newTestServer(t)
	argoSrv, fake := startFailpathArgoCD(t)
	appID, envID := createAppAndEnv(t, server, "rb-db-fail", "staging-rb-df", argoSrv.URL)

	targetID := createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.2")
	_ = createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.3")

	// marker 须为 ASCII：注入函数按 marker 派生触发器/函数名（标识符不可含空格）
	const marker = "rollback-db-fail-inject"
	injectDeploymentCreateFailure(t, marker)

	putsBefore, syncsBefore, upsertsBefore := fake.counts()
	w := doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+targetID+"/rollback", developerTok, map[string]any{
		"reason": marker,
	})
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("本地落库失败应返回 500，实际 %d，响应 %s", w.Code, w.Body.String())
	}

	// 改序验证：落库失败时不得调用 ArgoCD（旧顺序下 patch/sync 已先发生）
	puts, syncs, upserts := fake.counts()
	if puts != putsBefore || syncs != syncsBefore || upserts != upsertsBefore {
		t.Fatalf("落库失败时不应调用 ArgoCD：put %d→%d sync %d→%d upsert %d→%d",
			putsBefore, puts, syncsBefore, syncs, upsertsBefore, upserts)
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
