package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// startFakeArgoCDForRollback 返回一个“部署立即成功”的假 ArgoCD，
// 并提供包含 v1.2.2(id=1) / v1.2.3(id=2) 两条历史记录的部署历史。
// 回滚通过 upsert 创建/更新 Application 实现，upsertSpecs 记录每次提交的 spec。
// startFakeArgoCDForRollback 返回一个“部署立即成功”的假 ArgoCD，
// 并提供包含 v1.2.2(id=1) / v1.2.3(id=2) 两条历史记录的部署历史。
// 回滚/部署经 upsert 创建/更新 Application（upsertSpecs 记录每次 POST 提交的 spec）
// 或经 PUT patch 镜像参数（putSpecs 记录每次 PUT 提交的 manifest）；
// GET 的 live spec 反映最近一次提交（轮询比对 image.tag 收敛，T2 语义）
func startFakeArgoCDForRollback(t *testing.T) (*httptest.Server, *[]map[string]any, *[]map[string]any) {
	t.Helper()
	upsertSpecs := &[]map[string]any{}
	putSpecs := &[]map[string]any{}
	// live 状态存储：POST upsert / PUT 提交的 spec 在 GET 中反映（轮询比对 image.tag）
	store := newFakeArgoAppStore()
	mux := http.NewServeMux()
	history := `[{"id": 2, "revision": "abc2", "deployedAt": "2026-08-27T10:00:00Z", "source": {"helm": {"parameters": [{"name": "image.tag", "value": "v1.2.3"}]}}}, {"id": 1, "revision": "abc1", "deployedAt": "2026-08-26T10:00:00Z", "source": {"helm": {"parameters": [{"name": "image.tag", "value": "v1.2.2"}]}}}]`
	mux.HandleFunc("/api/v1/applications", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			*upsertSpecs = append(*upsertSpecs, payload)
			store.put(payload)
		}
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")
		parts := strings.Split(rest, "/")
		name := parts[0]
		action := ""
		if len(parts) > 1 {
			action = parts[1]
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case action == "" && r.Method == http.MethodGet:
			status := map[string]any{
				"health":  map[string]string{"status": "Healthy"},
				"sync":    map[string]string{"status": "Synced"},
				"history": json.RawMessage(history),
			}
			_ = json.NewEncoder(w).Encode(store.response(name, status))
		case action == "" && r.Method == http.MethodPut:
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			*putSpecs = append(*putSpecs, payload)
			store.putNamed(name, payload)
			_, _ = w.Write([]byte(`{}`))
		case action == "rollback" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, upsertSpecs, putSpecs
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

// startFakeArgoCDForLivePatch 返回一个带 live spec 的假 ArgoCD，用于验证
// 回滚/审批执行的「仅 patch 镜像参数」路径：
// live 应用始终含 replicaCount=5、resources.limits.cpu=500m（模拟已被实时扩容，
// 而平台应用的 DefaultReplicas 为 1），image.tag 参数随平台每次写入
// （部署 POST upsert / 回滚 PUT patch）更新并在 GET 中反映——部署轮询以
// live image.tag 与记录目标镜像比对收敛 success（T2 语义）；
// PUT（Helm 参数 patch）与 POST upsert 分别记录提交内容
func startFakeArgoCDForLivePatch(t *testing.T) (*httptest.Server, *[]map[string]any, *[]map[string]any) {
	t.Helper()
	putBodies := &[]map[string]any{}
	upsertSpecs := &[]map[string]any{}
	liveApp := `{
		"metadata": {"name": %q, "namespace": "argocd", "resourceVersion": "42"},
		"spec": {"source": {"repoURL": "https://git.example.com/team/x.git", "targetRevision": "main", "path": "k8s/x",
			"helm": {"parameters": [
				{"name": "image.tag", "value": "v1.2.3"},
				{"name": "replicaCount", "value": "5"},
				{"name": "resources.limits.cpu", "value": "500m"}
			]}}},
		"status": {"health": {"status": "Healthy"}, "sync": {"status": "Synced"}}
	}`
	// live 存储：从提交体提取 image.tag 后重建 live spec（副本数等容量参数
	// 钉在外部扩容值，仅镜像参数随写入演进）；首次写入前返回模板 live 应用
	store := newFakeArgoAppStore()
	buildLive := func(name, tag string) map[string]any {
		return map[string]any{
			"metadata": map[string]any{"name": name, "namespace": "argocd"},
			"spec": map[string]any{"source": map[string]any{
				"repoURL": "https://git.example.com/team/x.git", "targetRevision": "main", "path": "k8s/x",
				"helm": map[string]any{"parameters": []any{
					map[string]any{"name": "image.tag", "value": tag},
					map[string]any{"name": "replicaCount", "value": "5"},
					map[string]any{"name": "resources.limits.cpu", "value": "500m"},
				}}},
			},
		}
	}
	tagOf := func(manifest map[string]any) string {
		spec, _ := manifest["spec"].(map[string]any)
		source, _ := spec["source"].(map[string]any)
		helm, _ := source["helm"].(map[string]any)
		params, _ := helm["parameters"].([]any)
		tag := ""
		for _, p := range params {
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			if n, _ := pm["name"].(string); n == "image.tag" {
				if v, _ := pm["value"].(string); v != "" {
					tag = v
				}
			}
		}
		return tag
	}
	applyWrite := func(name string, payload map[string]any) {
		if tag := tagOf(payload); tag != "" {
			store.putNamed(name, buildLive(name, tag))
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/applications", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			*upsertSpecs = append(*upsertSpecs, payload)
			meta, _ := payload["metadata"].(map[string]any)
			name, _ := meta["name"].(string)
			applyWrite(name, payload)
		}
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/applications/"), "/")[0]
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet:
			if store.hasSpec(name) {
				resp := store.response(name, map[string]any{
					"health": map[string]string{"status": "Healthy"},
					"sync":   map[string]string{"status": "Synced"},
				})
				_ = json.NewEncoder(w).Encode(resp)
				return
			}
			_, _ = w.Write([]byte(fmt.Sprintf(liveApp, name)))
		case r.Method == http.MethodPut:
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			*putBodies = append(*putBodies, payload)
			applyWrite(name, payload)
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, putBodies, upsertSpecs
}

// helmParamOf 从 PUT/upsert 提交的 Application spec 中提取指定 Helm 参数值
func helmParamOf(t *testing.T, body map[string]any, key string) string {
	t.Helper()
	spec, ok := body["spec"].(map[string]any)
	if !ok {
		t.Fatalf("提交体缺少 spec: %v", body)
	}
	source, ok := spec["source"].(map[string]any)
	if !ok {
		t.Fatalf("提交体缺少 spec.source: %v", spec)
	}
	helm, ok := source["helm"].(map[string]any)
	if !ok {
		t.Fatalf("提交体缺少 helm 配置: %v", source)
	}
	params, ok := helm["parameters"].([]any)
	if !ok {
		t.Fatalf("提交体缺少 helm.parameters: %v", helm)
	}
	for _, p := range params {
		pm, ok := p.(map[string]any)
		if !ok {
			continue
		}
		if name, _ := pm["name"].(string); name == key {
			v, _ := pm["value"].(string)
			return v
		}
	}
	return ""
}

// 场景：应用已被实时扩容到 5 副本（live spec），回滚到旧镜像版本时
// 只允许 patch image.tag，副本数与资源限制必须保持 live 值——
// 全量重建 spec 会把 replicaCount 拉回 DefaultReplicas=1，容量敏感场景等于二次故障。
// 同时验证镜像版本正确切换到回滚目标
func TestRollbackPreservesLiveReplicas(t *testing.T) {
	server := newTestServer(t)
	argocdSrv, putBodies, _ := startFakeArgoCDForLivePatch(t)
	appID, envID := createAppAndEnv(t, server, "rb-live-svc", "staging-rb-live", argocdSrv.URL)

	v122ID := createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.2")
	_ = createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.3")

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

	// 3.1：回滚发起时历史不被预污染——v1.2.3 保持 success，
	// 直到回滚记录真实收敛 success 后才改写
	assertLaterNotMarkedRollback(t, appID, envID, "v1.2.3")

	// 回滚应走 patch 路径（PUT），且应用已存在时不应有 upsert POST
	if len(*putBodies) == 0 {
		t.Fatal("应用已存在时回滚应通过 PUT patch 镜像参数")
	}
	last := (*putBodies)[len(*putBodies)-1]
	if got := helmParamOf(t, last, "image.tag"); got != "v1.2.2" {
		t.Fatalf("回滚应将 image.tag 切换为 v1.2.2，实际 %q", got)
	}
	if got := helmParamOf(t, last, "replicaCount"); got != "5" {
		t.Fatalf("回滚不应重置副本数，replicaCount 应保持 live 值 5，实际 %q", got)
	}
	if got := helmParamOf(t, last, "resources.limits.cpu"); got != "500m" {
		t.Fatalf("回滚不应改动其他 Helm 参数，resources.limits.cpu 应保持 500m，实际 %q", got)
	}

	// 镜像切换后部署正常收敛
	waitForDeploymentStatus(t, server, developerTok, rollback.ID, "success")

	// 3.1：历史改写只发生在回滚收敛 success 之后——发起时未标记（上方已断言），
	// 成功后 v1.2.3 才被标记为 rollback
	assertLaterMarkedRollback(t, appID, envID, "v1.2.3")
}

// 场景：审批通过的部署执行同理——应用已存在时仅 patch 镜像参数，
// 不得把已被扩容的副本数拉回默认值
func TestApprovedExecutionPreservesLiveReplicas(t *testing.T) {
	server := newTestServer(t)
	argocdSrv, putBodies, _ := startFakeArgoCDForLivePatch(t)
	appID, _ := createAppAndEnv(t, server, "approve-live-svc", "staging-approve-live", argocdSrv.URL)
	envID := createApprovalEnv(t, server, "prod-approve-live", argocdSrv.URL)

	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v9.9.9")
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/approval/approve", adminTok, map[string]any{
		"comment": "LGTM",
	}), http.StatusOK, 0)

	// 审批通过后的部署执行是异步 goroutine：先等待收敛完成，再断言提交内容
	waitForDeploymentStatus(t, server, developerTok, recordID, "success")

	if len(*putBodies) == 0 {
		t.Fatal("应用已存在时审批执行应通过 PUT patch 镜像参数")
	}
	last := (*putBodies)[len(*putBodies)-1]
	if got := helmParamOf(t, last, "image.tag"); got != "v9.9.9" {
		t.Fatalf("审批执行应将 image.tag 切换为 v9.9.9，实际 %q", got)
	}
	if got := helmParamOf(t, last, "replicaCount"); got != "5" {
		t.Fatalf("审批执行不应重置副本数，replicaCount 应保持 live 值 5，实际 %q", got)
	}
}

func TestDeploymentRollback(t *testing.T) {
	server := newTestServer(t)
	argocdSrv, _, putSpecs := startFakeArgoCDForRollback(t)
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
		// T2 语义下该 fake 的 GET 返回 live spec（应用已由前序部署创建），
		// 回滚走「应用已存在 → 仅 patch 镜像参数（PUT）」主分支；
		// 「缺少 Helm source 回退完整创建（upsert POST）」分支仍由首次部署
		//（GET 无 spec → ErrMissingHelmSource → EnsureApplication）覆盖
		if len(*putSpecs) == 0 {
			t.Fatalf("回滚应通过 PUT patch 提交 Application spec")
		}
		last := (*putSpecs)[len(*putSpecs)-1]
		spec := last["spec"].(map[string]any)
		params := spec["source"].(map[string]any)["helm"].(map[string]any)["parameters"].([]any)
		var tagValue string
		for _, p := range params {
			pm := p.(map[string]any)
			if pm["name"] == "image.tag" {
				tagValue = pm["value"].(string)
			}
		}
		if tagValue != "v1.2.2" {
			t.Fatalf("回滚应将 image.tag 更新为 v1.2.2，实际 %s", tagValue)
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
		waitForDeploymentStatus(t, server, developerTok, newRecord.ID, "success")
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
