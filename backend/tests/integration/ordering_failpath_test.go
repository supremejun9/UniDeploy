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

	"github.com/unideploy/unideploy/internal/model"
)

// injectDeploymentCreateFailure 注入「本地部署记录创建失败」：
// 触发器在插入 deployment_records 时按 description 标记拒绝（RAISE 异常），
// 用于验证顺序型缺陷修复——本地落库失败时不得调用外部系统（ArgoCD）。
// 测试结束自动清理触发器与函数
func injectDeploymentCreateFailure(t *testing.T, marker string) {
	t.Helper()
	fn := "unideploy_test_reject_deployment_" + strings.ReplaceAll(marker, "-", "_")
	trg := "trg_" + fn
	if err := testDB.Exec(fmt.Sprintf(`
		CREATE OR REPLACE FUNCTION %s() RETURNS trigger AS $$
		BEGIN
			RAISE EXCEPTION 'injected deployment create failure (test)';
		END;
		$$ LANGUAGE plpgsql;
	`, fn)).Error; err != nil {
		t.Fatalf("创建测试函数失败: %v", err)
	}
	if err := testDB.Exec(fmt.Sprintf(`
		CREATE TRIGGER %s BEFORE INSERT ON deployment_records
		FOR EACH ROW WHEN (NEW.description = '%s')
		EXECUTE FUNCTION %s();
	`, trg, marker, fn)).Error; err != nil {
		t.Fatalf("创建测试触发器失败: %v", err)
	}
	t.Cleanup(func() {
		_ = testDB.Exec(fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON deployment_records", trg)).Error
		_ = testDB.Exec(fmt.Sprintf("DROP FUNCTION IF EXISTS %s()", fn)).Error
	})
}

// injectRunCreateFailure 注入「本地构建记录创建失败」：
// 触发器在插入 pipeline_runs 时按 parameters->>'BRANCH' 标记拒绝
func injectRunCreateFailure(t *testing.T, branchMarker string) {
	t.Helper()
	const fn = "unideploy_test_reject_run"
	trg := "trg_" + fn + "_" + strings.ReplaceAll(branchMarker, "-", "_")
	if err := testDB.Exec(fmt.Sprintf(`
		CREATE OR REPLACE FUNCTION %s() RETURNS trigger AS $$
		BEGIN
			RAISE EXCEPTION 'injected run create failure (test)';
		END;
		$$ LANGUAGE plpgsql;
	`, fn)).Error; err != nil {
		t.Fatalf("创建测试函数失败: %v", err)
	}
	if err := testDB.Exec(fmt.Sprintf(`
		CREATE TRIGGER %s BEFORE INSERT ON pipeline_runs
		FOR EACH ROW WHEN (NEW.parameters->>'BRANCH' = '%s')
		EXECUTE FUNCTION %s();
	`, trg, branchMarker, fn)).Error; err != nil {
		t.Fatalf("创建测试触发器失败: %v", err)
	}
	t.Cleanup(func() {
		_ = testDB.Exec(fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON pipeline_runs", trg)).Error
		_ = testDB.Exec(fmt.Sprintf("DROP FUNCTION IF EXISTS %s()", fn)).Error
	})
}

// 场景 A（部署）：本地记录创建失败时，不得写入外部系统（ArgoCD）——
// 否则 ArgoCD Application 已变更但平台无记录、无人跟踪、无通知
func TestCreateDeploymentLocalFailureSkipsExternal(t *testing.T) {
	server := newTestServer(t)
	argoSrv, argo, _ := startFakeArgoCDForRollback(t)
	appID, envID := createAppAndEnv(t, server, "order-deploy-svc", "staging-order", argoSrv.URL)

	const marker = "fail-inject-deployment"
	injectDeploymentCreateFailure(t, marker)

	before, patchesBefore := argo.writeCounts()
	w := doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
		"application_id": appID,
		"environment_id": envID,
		"image_tag":      "v1.0.0",
		"description":    marker,
	})
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("本地创建失败应返回 500，实际 %d，响应 %s", w.Code, w.Body.String())
	}
	if creates, patches := argo.writeCounts(); creates != before || patches != patchesBefore {
		t.Fatalf("本地创建失败时不应写入 ArgoCD：create %d→%d patch %d→%d", before, creates, patchesBefore, patches)
	}
	// 本地无孤儿记录（创建即失败）
	var count int64
	if err := testDB.Model(&model.DeploymentRecord{}).Where("description = ?", marker).Count(&count).Error; err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if count != 0 {
		t.Fatalf("本地创建失败时不应留有记录，实际 %d 条", count)
	}
}

func TestCreateDeploymentAdmissionReadFailureSkipsExternalWrites(t *testing.T) {
	server := newTestServer(t)
	var writes atomic.Int64
	argoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes.Add(1)
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(argoSrv.Close)
	appID, envID := createAppAndEnv(t, server, "extfail-svc", "staging-extfail", argoSrv.URL)

	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
		"application_id": appID,
		"environment_id": envID,
		"image_tag":      "v2.0.0",
	}), http.StatusServiceUnavailable, 50301)
	var count int64
	if err := testDB.Model(&model.DeploymentRecord{}).Where("application_id = ? AND environment_id = ?", appID, envID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 || writes.Load() != 0 {
		t.Fatalf("受理时无法确认归属，不应落库或写入 ArgoCD：records=%d writes=%d", count, writes.Load())
	}
}

// 场景 A（构建）：本地构建记录创建失败时，不得触发 Jenkins——
// 否则 Jenkins 已开始构建但平台无记录，构建孤儿无人跟踪
func TestStartBuildLocalFailureSkipsExternal(t *testing.T) {
	mock := newMockJenkinsServer()
	server := newPipelineTestServer(t, mock.handler())
	appID, _ := createAppAndEnv(t, server, "order-build-svc", "staging-order-build", "http://argocd-unused")
	pipelineID := createPipelineForApp(t, server, appID, map[string]any{
		"jenkins_job_name": "integration-job",
	})

	const marker = "fail-inject-branch"
	injectRunCreateFailure(t, marker)

	w := doRequest(t, server, http.MethodPost, "/api/v1/pipelines/"+pipelineID+"/build", developerTok, map[string]any{
		"parameters": map[string]string{"BRANCH": marker},
	})
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("本地创建失败应返回 500，实际 %d，响应 %s", w.Code, w.Body.String())
	}
	mock.mu.Lock()
	builds := mock.next
	mock.mu.Unlock()
	if builds != 0 {
		t.Fatalf("本地创建失败时不应触发 Jenkins，实际已触发 %d 次构建", builds)
	}
	// 本地无孤儿记录
	var count int64
	if err := testDB.Table("pipeline_runs").Where("pipeline_id = ?", pipelineID).Count(&count).Error; err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if count != 0 {
		t.Fatalf("本地创建失败时不应留有构建记录，实际 %d 条", count)
	}
}

// 场景 B（构建）：Jenkins 触发失败（Job 不存在）时，已落库的 pending 记录
// 必须收敛为 failed（终态时间落库），不留构建孤儿
func TestStartBuildExternalFailureConverged(t *testing.T) {
	mock := newMockJenkinsServer()
	server := newPipelineTestServer(t, mock.handler())
	appID, _ := createAppAndEnv(t, server, "buildfail-svc", "staging-buildfail", "http://argocd-unused")
	pipelineID := createPipelineForApp(t, server, appID, map[string]any{
		"jenkins_job_name": "missing-job",
	})

	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipelines/"+pipelineID+"/build", developerTok, map[string]any{
		"parameters": map[string]string{"BRANCH": "main"},
	}), http.StatusNotFound, 40401)

	// 记录已存在且收敛为 failed（旧顺序下此处无记录——触发失败先于落库）
	var run model.PipelineRun
	if err := testDB.Where("pipeline_id = ?", pipelineID).Order("created_at DESC").First(&run).Error; err != nil {
		t.Fatalf("触发失败后应有构建记录: %v", err)
	}
	if run.Status != model.PipelineRunStatusFailed {
		t.Fatalf("触发失败后记录应收敛为 failed，实际 %s", run.Status)
	}
	if run.FinishedAt == nil {
		t.Fatal("收敛为 failed 时应写入 finished_at")
	}
	mock.mu.Lock()
	builds := mock.next
	mock.mu.Unlock()
	if builds != 0 {
		t.Fatalf("Job 不存在时不应产生构建，实际 %d", builds)
	}
}

// 防回归：正常触发路径在先落库后触发的顺序下行为不变（构建号回填、轮询收敛）
func TestStartBuildOrderPreservesHappyPath(t *testing.T) {
	mock := newMockJenkinsServer()
	server := newPipelineTestServer(t, mock.handler())
	appID, _ := createAppAndEnv(t, server, "order-happy-svc", "staging-order-happy", "http://argocd-unused")
	pipelineID := createPipelineForApp(t, server, appID, map[string]any{
		"jenkins_job_name": "integration-job",
	})

	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipelines/"+pipelineID+"/build", developerTok, map[string]any{
		"parameters": map[string]string{"BRANCH": "main"},
	}), http.StatusCreated, 0)
	var run struct {
		ID             string `json:"id"`
		Status         string `json:"status"`
		JenkinsBuildID int    `json:"jenkins_build_id"`
	}
	if err := json.Unmarshal(env.Data, &run); err != nil {
		t.Fatalf("解析运行记录失败: %v", err)
	}
	if run.Status != "pending" {
		t.Fatalf("初始状态应为 pending，实际 %s", run.Status)
	}
	// 快返回（批次 3.3）：构建号由后台 ResolveQueue 异步回填，轮询等待最终回填
	backfillDeadline := time.Now()
	for run.JenkinsBuildID == 0 {
		if time.Since(backfillDeadline) > 10*time.Second {
			t.Fatal("10 秒内未回填 Jenkins 构建号")
		}
		time.Sleep(100 * time.Millisecond)
		got := getRunStatus(t, server, run.ID)
		v, _ := got["jenkins_build_id"].(float64)
		run.JenkinsBuildID = int(v)
	}
	// 轮询正常收敛（mock 构建置为成功）
	mock.finish(run.JenkinsBuildID, "SUCCESS", "Finished: SUCCESS\n")
	deadline := time.Now().Add(30 * time.Second)
	for {
		got := getRunStatus(t, server, run.ID)
		if got["status"] == "success" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("30 秒内未达到 success，实际 %v", got["status"])
		}
		time.Sleep(300 * time.Millisecond)
	}
}
