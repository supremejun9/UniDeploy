package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
)

func startFakeArgoCDForRollback(t *testing.T) (*httptest.Server, *fakeArgoAppStore, *atomic.Bool) {
	t.Helper()
	store := newFakeArgoAppStore()
	var holdWorkload atomic.Bool
	mux := http.NewServeMux()
	history := `[{"id": 2, "revision": "abc2", "deployedAt": "2026-08-27T10:00:00Z", "source": {"helm": {"parameters": [{"name": "image.tag", "value": "v1.2.3"}]}}}, {"id": 1, "revision": "abc1", "deployedAt": "2026-08-26T10:00:00Z", "source": {"helm": {"parameters": [{"name": "image.tag", "value": "v1.2.2"}]}}}]`
	mux.HandleFunc("/api/v1/applications", store.create)
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, r *http.Request) {
		name, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/applications/"), "/")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case action == "" && r.Method == http.MethodGet:
			status := map[string]any{
				"health":  map[string]string{"status": "Healthy"},
				"sync":    map[string]string{"status": "Synced"},
				"history": json.RawMessage(history),
			}
			if holdWorkload.Load() {
				status["summary"] = map[string]any{"images": []string{"fake/registry/app:v1.2.3"}}
			}
			store.get(w, r, name, status)
		case action == "" && r.Method == http.MethodPatch:
			store.patch(w, r, name)
		case action == "sync" && r.Method == http.MethodPost:
			store.sync(w, r, name)
		case action == "resource-tree" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"nodes":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			store.writeAttempts.Add(1)
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server, store, &holdWorkload
}

func waitForDeploymentStatus(t *testing.T, server *gin.Engine, token string, deploymentID string, expected string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deploymentID+"/status", token, nil), http.StatusOK, 0)
		var result struct {
			Record struct {
				Status          string `json:"status"`
				DurationSeconds *int   `json:"duration_seconds"`
			} `json:"record"`
		}
		if err := json.Unmarshal(env.Data, &result); err != nil {
			t.Fatalf("解析状态失败: %v", err)
		}
		if result.Record.Status == expected {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("30 秒内部署未达到 %s 终态", expected)
}

func createDeploymentAndWaitSuccess(t *testing.T, server *gin.Engine, token string, appID string, envID string, tag string) string {
	t.Helper()
	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", token, map[string]any{
		"application_id": appID,
		"environment_id": envID,
		"image_tag":      tag,
	}), http.StatusCreated, 0)
	var record struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(env.Data, &record); err != nil {
		t.Fatalf("解析部署记录失败: %v", err)
	}
	waitForDeploymentStatus(t, server, token, record.ID, "success")
	return record.ID
}

func seedExistingDeploymentApp(t *testing.T, store *fakeArgoAppStore, appID, envID, tag string) string {
	t.Helper()
	var app model.Application
	var env model.Environment
	if err := testDB.Take(&app, "id = ?", appID).Error; err != nil {
		t.Fatal(err)
	}
	if err := testDB.Take(&env, "id = ?", envID).Error; err != nil {
		t.Fatal(err)
	}
	manifest, err := argocd.RenderApplicationMap(argocd.ApplicationSpec{
		Name: service.ArgoCDApplicationName(app.Name, env.Name), Project: env.Name, RepoURL: app.GitRepo,
		TargetRevision: "main", Path: "k8s/" + env.Name, DestinationServer: env.K8sClusterURL,
		DestinationNamespace: app.Name, ImageTag: tag,
	})
	if err != nil {
		t.Fatal(err)
	}
	return store.put(manifest)
}

func scaleLiveDeployment(t *testing.T, store *fakeArgoAppStore, name string) {
	t.Helper()
	live := store.response(name, nil)
	helm := live["spec"].(map[string]any)["source"].(map[string]any)["helm"].(map[string]any)
	helm["parameters"] = []any{
		map[string]any{"name": "image.tag", "value": argocd.HelmParameterValue(live, "image.tag")},
		map[string]any{"name": "replicaCount", "value": "5"},
		map[string]any{"name": "resources.limits.cpu", "value": "500m"},
	}
	store.put(live)
}

func assertRollbackRequiresOriginalUID(t *testing.T, server *gin.Engine, token string, history model.DeploymentRecord, setLiveUID func(string), writeCount func() int) {
	t.Helper()
	if history.Target == nil || history.Target.ArgoUID == "" {
		t.Fatal("用例须由已记录 UID 的成功发布起步")
	}
	count := func() int64 {
		t.Helper()
		var n int64
		if err := testDB.Model(&model.DeploymentRecord{}).Where("application_id = ? AND environment_id = ?", history.ApplicationID, history.EnvironmentID).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}
	baseline, writes := count(), writeCount()
	assertConflict := func(want string) {
		t.Helper()
		result := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+history.ID+"/rollback", token,
			map[string]any{"reason": "验证历史回滚目标"}), http.StatusConflict, 40901)
		if !strings.Contains(result.Message, want) || count() != baseline || writeCount() != writes {
			t.Fatalf("原 UID 缺失或被替换时必须拒绝且不创建发布或请求外写：%s", result.Message)
		}
	}

	target := *history.Target
	target.ArgoUID = ""
	if err := testDB.Model(&model.DeploymentRecord{}).Where("id = ?", history.ID).Select("Target").Updates(&model.DeploymentRecord{Target: &target}).Error; err != nil {
		t.Fatal(err)
	}
	assertConflict("历史发布没有可核验的 ArgoCD 应用标识")
	if err := testDB.Model(&model.DeploymentRecord{}).Where("id = ?", history.ID).Select("Target").Updates(&model.DeploymentRecord{Target: history.Target}).Error; err != nil {
		t.Fatal(err)
	}
	setLiveUID("replacement-" + history.Target.ArgoUID)
	assertConflict("历史发布所属的 ArgoCD 应用与当前对象不同")
	setLiveUID(history.Target.ArgoUID)
}

func assertLiveDeploymentCapacity(t *testing.T, store *fakeArgoAppStore, name, tag string) {
	t.Helper()
	live := store.response(name, nil)
	for key, want := range map[string]string{"image.tag": tag, "replicaCount": "5", "resources.limits.cpu": "500m"} {
		if got := argocd.HelmParameterValue(live, key); got != want {
			t.Errorf("ArgoCD live 参数 %s = %q，期望 %q", key, got, want)
		}
	}
}

// 场景：应用已被实时扩容到 5 副本（live spec），回滚到旧镜像版本时
// 只允许 patch image.tag，副本数与资源限制必须保持 live 值——
// 全量重建 spec 会把 replicaCount 拉回 DefaultReplicas=1，容量敏感场景等于二次故障。
// 同时验证镜像版本正确切换到回滚目标
func TestRollbackPreservesLiveReplicas(t *testing.T) {
	server := newTestServer(t)
	argocdSrv, store, holdWorkload := startFakeArgoCDForRollback(t)
	appID, envID := createAppAndEnv(t, server, "rb-live-svc", "staging-rb-live", argocdSrv.URL)

	v122ID := createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.2")
	v123ID := createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.3")
	name := deploymentStatusByID(t, v123ID).ArgoCDApplicationName
	history := deploymentStatusByID(t, v122ID)
	assertRollbackRequiresOriginalUID(t, server, developerTok, history, func(uid string) {
		live := store.response(name, nil)
		live["metadata"].(map[string]any)["uid"] = uid
		store.put(live)
	}, func() int { return int(store.writeAttempts.Load()) })
	scaleLiveDeployment(t, store, name)
	creates, patches := store.writeCounts()
	holdWorkload.Store(true)

	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+v122ID+"/rollback", developerTok, map[string]any{
		"reason": "v1.2.3 内存泄漏，回退稳定版本",
	}), http.StatusCreated, 0)
	var rollback struct {
		ID       string `json:"id"`
		ImageTag string `json:"image_tag"`
	}
	if err := json.Unmarshal(env.Data, &rollback); err != nil {
		t.Fatalf("解析回滚记录失败: %v", err)
	}

	waitForIntegrationCondition(t, "回滚 PATCH 落地", func() bool {
		_, gotPatches := store.writeCounts()
		return gotPatches > patches
	})
	if gotCreates, gotPatches := store.writeCounts(); gotCreates != creates || gotPatches != patches+1 {
		t.Fatalf("回滚应只 PATCH 一次：create %d→%d patch %d→%d", creates, gotCreates, patches, gotPatches)
	}
	assertLiveDeploymentCapacity(t, store, name, "v1.2.2")

	// ArgoCD 已确认参数但仍报告旧镜像健康，轮询必须等待真实工作负载。
	rec := waitDeploymentConverged(t, rollback.ID, model.DeploymentStatusRunning)
	if rec.AppliedAt == nil || rec.RollbackSyncSentAt != nil || rec.FinishedAt != nil || rec.Target == nil ||
		rec.Target.ArgoUID != history.Target.ArgoUID || store.response(name, nil)["metadata"].(map[string]any)["uid"] != history.Target.ArgoUID {
		t.Fatalf("自动同步回滚应更新原 UID、无额外同步、未结束，实际 %+v", rec)
	}
	assertLaterNotMarkedRollback(t, appID, envID, "v1.2.3")

	holdWorkload.Store(false)
	waitForDeploymentStatus(t, server, developerTok, rollback.ID, "success")
	waitDeploymentEvent(t, rollback.ID, model.TopicDeploymentSucceeded)
	assertLaterMarkedRollback(t, appID, envID, "v1.2.3")
}

// 场景：审批通过的部署执行同理——应用已存在时仅 patch 镜像参数，
// 不得把已被扩容的副本数拉回默认值
func TestApprovedExecutionPreservesLiveReplicas(t *testing.T) {
	server := newTestServer(t)
	argocdSrv, store, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "approve-live-svc", "staging-approve-live", argocdSrv.URL)
	envID := createApprovalEnv(t, server, "prod-approve-live", argocdSrv.URL)

	name := seedExistingDeploymentApp(t, store, appID, envID, "v1.2.3")
	scaleLiveDeployment(t, store, name)
	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v9.9.9")
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/approval/approve", adminTok, map[string]any{
		"comment": "LGTM",
	}), http.StatusOK, 0)

	waitForDeploymentStatus(t, server, developerTok, recordID, "success")
	if creates, patches := store.writeCounts(); creates != 0 || patches != 1 {
		t.Fatalf("已有应用的审批执行应只 PATCH 一次，实际 create=%d patch=%d", creates, patches)
	}
	assertLiveDeploymentCapacity(t, store, name, "v9.9.9")
}

func TestDeploymentRollback(t *testing.T) {
	server := newTestServer(t)
	argocdSrv, store, holdWorkload := startFakeArgoCDForRollback(t)
	appID, envID := createAppAndEnv(t, server, "rollback-svc", "staging-rb", argocdSrv.URL)

	var v122ID string

	t.Run("部署 v1.2.2 至成功", func(t *testing.T) {
		v122ID = createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.2")
	})

	t.Run("部署 v1.2.3 至成功", func(t *testing.T) {
		_ = createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.3")
	})

	var newRecord struct {
		ID              string  `json:"id"`
		Status          string  `json:"status"`
		ImageTag        string  `json:"image_tag"`
		RollbackFrom    *string `json:"rollback_from"`
		Operator        string  `json:"operator"`
		DurationSeconds *int    `json:"duration_seconds"`
	}

	t.Run("回滚到 v1.2.2 生成新记录", func(t *testing.T) {
		holdWorkload.Store(true)
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+v122ID+"/rollback", developerTok, map[string]any{
			"reason": "v1.2.3 存在内存泄漏，回退到稳定版本",
		}), http.StatusCreated, 0)
		if err := json.Unmarshal(env.Data, &newRecord); err != nil {
			t.Fatalf("解析回滚记录失败: %v", err)
		}
		if newRecord.Status != "pending" {
			t.Fatalf("新记录初始状态应为 pending，实际 %s", newRecord.Status)
		}
		if newRecord.ImageTag != "v1.2.2" {
			t.Fatalf("新记录镜像版本应复用 v1.2.2，实际 %s", newRecord.ImageTag)
		}
		if newRecord.RollbackFrom == nil || *newRecord.RollbackFrom != v122ID {
			t.Fatalf("rollback_from 应指向被回滚记录 %s，实际 %v", v122ID, newRecord.RollbackFrom)
		}
		if newRecord.Operator != "dev-user" {
			t.Fatalf("操作人不正确: %s", newRecord.Operator)
		}
		name := deploymentStatusByID(t, newRecord.ID).ArgoCDApplicationName
		waitForIntegrationCondition(t, "回滚 PATCH 落地", func() bool {
			_, gotPatches := store.writeCounts()
			return gotPatches >= 2
		})
		if got := argocd.HelmParameterValue(store.response(name, nil), "image.tag"); got != "v1.2.2" {
			t.Fatalf("回滚应将 image.tag 更新为 v1.2.2，实际 %s", got)
		}
		if creates, patches := store.writeCounts(); creates != 1 || patches != 2 {
			t.Fatalf("两次部署和一次回滚应创建一次、PATCH 两次，实际 create=%d patch=%d", creates, patches)
		}
	})

	t.Run("进行中的部署不能回滚", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+newRecord.ID+"/rollback", developerTok, map[string]any{
			"reason": "仍在部署中",
		}), http.StatusConflict, 40901)
	})

	t.Run("回滚原因为必填", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+v122ID+"/rollback", developerTok, map[string]any{
			"reason": "",
		}), http.StatusBadRequest, 40001)
	})

	t.Run("回滚记录最终为 success 且耗时已写入", func(t *testing.T) {
		holdWorkload.Store(false)
		waitForDeploymentStatus(t, server, developerTok, newRecord.ID, "success")
		waitDeploymentEvent(t, newRecord.ID, model.TopicDeploymentSucceeded)
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+newRecord.ID+"/status", developerTok, nil), http.StatusOK, 0)
		var result struct {
			Record struct {
				DurationSeconds *int `json:"duration_seconds"`
			} `json:"record"`
		}
		_ = json.Unmarshal(env.Data, &result)
		if result.Record.DurationSeconds == nil || *result.Record.DurationSeconds < 0 {
			t.Fatalf("终态后应写入 duration_seconds，实际 %v", result.Record.DurationSeconds)
		}
	})

	t.Run("被撤销的 v1.2.3 记录标记为 rollback", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments?application_id="+appID+"&environment_id="+envID+"&status=rollback", developerTok, nil), http.StatusOK, 0)
		var result struct {
			Total int64 `json:"total"`
		}
		if err := json.Unmarshal(env.Data, &result); err != nil {
			t.Fatalf("解析列表失败: %v", err)
		}
		if result.Total != 1 {
			t.Fatalf("应有 1 条 rollback 记录（v1.2.3），实际 %d", result.Total)
		}
	})
}

func TestDeploymentListFilters(t *testing.T) {
	server := newTestServer(t)
	argocdSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, envID := createAppAndEnv(t, server, "list-svc-a", "staging-lf1", argocdSrv.URL)
	otherAppID, _ := createAppAndEnv(t, server, "list-svc-b", "staging-lf2", argocdSrv.URL)
	base := time.Now().Add(-24 * time.Hour)
	seed := []map[string]any{
		{"application_id": appID, "environment_id": envID, "image_tag": "v1.0.0", "status": "success", "operator": "tester", "ago": 6 * time.Hour},
		{"application_id": appID, "environment_id": envID, "image_tag": "v1.1.0", "status": "failed", "operator": "tester", "ago": 4 * time.Hour},
		{"application_id": appID, "environment_id": envID, "image_tag": "v1.2.0", "status": "rollback", "operator": "tester", "ago": 2 * time.Hour},
		{"application_id": otherAppID, "environment_id": envID, "image_tag": "v9.9.9", "status": "success", "operator": "tester", "ago": 1 * time.Hour},
	}
	for i, item := range seed {
		ago := item["ago"].(time.Duration)
		created := base.Add(ago)
		id := fmt.Sprintf("a0000000-0000-0000-0000-%012d", i)
		record := map[string]any{
			"id":             id,
			"application_id": item["application_id"],
			"environment_id": item["environment_id"],
			"image_tag":      item["image_tag"],
			"status":         item["status"],
			"operator":       item["operator"],
			"created_at":     created,
			"updated_at":     created,
		}
		if err := testDB.Table("deployment_records").Create(record).Error; err != nil {
			t.Fatalf("插入测试数据 %d 失败: %v", i, err)
		}
	}

	fetchList := func(query string) (total int64, tags []string) {
		t.Helper()
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments?"+query, developerTok, nil), http.StatusOK, 0)
		var result struct {
			Total int64 `json:"total"`
			Items []struct {
				ImageTag string `json:"image_tag"`
			} `json:"items"`
		}
		if err := json.Unmarshal(env.Data, &result); err != nil {
			t.Fatalf("解析列表失败: %v", err)
		}
		for _, item := range result.Items {
			tags = append(tags, item.ImageTag)
		}
		return result.Total, tags
	}

	t.Run("全量列表按时间倒序分页", func(t *testing.T) {
		total, tags := fetchList("application_id=" + appID + "&environment_id=" + envID)
		if total != 3 {
			t.Fatalf("应有 3 条记录，实际 %d", total)
		}
		if len(tags) != 3 || tags[0] != "v1.0.0" || tags[2] != "v1.2.0" {
			t.Fatalf("应按创建时间倒序: %v", tags)
		}
		total, tags = fetchList("application_id=" + appID + "&environment_id=" + envID + "&page=2&page_size=2")
		if total != 3 || len(tags) != 1 || tags[0] != "v1.2.0" {
			t.Fatalf("分页不正确: total=%d tags=%v", total, tags)
		}
	})

	t.Run("按状态筛选", func(t *testing.T) {
		total, tags := fetchList("application_id=" + appID + "&status=success")
		if total != 1 || len(tags) != 1 || tags[0] != "v1.0.0" {
			t.Fatalf("success 筛选不正确: total=%d tags=%v", total, tags)
		}
		total, _ = fetchList("application_id=" + appID + "&status=failed")
		if total != 1 {
			t.Fatalf("failed 筛选不正确: %d", total)
		}
		total, _ = fetchList("application_id=" + appID + "&status=pending")
		if total != 0 {
			t.Fatalf("pending 筛选不正确: %d", total)
		}
	})

	t.Run("按时间范围筛选", func(t *testing.T) {
		from := base.Add(3 * time.Hour).UTC().Format(time.RFC3339)
		to := base.Add(5 * time.Hour).UTC().Format(time.RFC3339)
		total, tags := fetchList("application_id=" + appID + "&start_time=" + from + "&end_time=" + to)
		if total != 1 || tags[0] != "v1.1.0" {
			t.Fatalf("时间范围筛选不正确: total=%d tags=%v", total, tags)
		}
	})

	t.Run("非法时间格式返回 400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments?start_time=not-a-time", developerTok, nil), http.StatusBadRequest, 40001)
	})
}
