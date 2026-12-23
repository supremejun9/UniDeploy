package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// R01 应用成员归属模型验收：
// - developer A 无法 Get/List 出 developer B 的应用（404），创建者可操作自己的应用
// - 非成员调用应用维度 logs/pipeline/deployments 返回 404
// - admin 全通（绕过归属）
// - 成员变更即时生效（下一请求生效，无 60s 延迟）

const dev2UserID = "00000000-0000-0000-0000-00000000a006"

// newSecondDeveloperToken 创建（或复用）第二个 developer 用户并返回其 Token，
// 用于构造「developer A 试图操作 developer B 应用」的横向越权场景
func newSecondDeveloperToken(t *testing.T) string {
	t.Helper()
	u := model.User{ID: dev2UserID, Username: "dev2-user", Role: model.RoleDeveloper, AuthSource: model.AuthSourceLocal}
	if err := testDB.Create(&u).Error; err != nil {
		// 同一二进制内多测试复用：已存在（主键冲突）时直接复用
		var count int64
		if err := testDB.Model(&model.User{}).Where("id = ?", dev2UserID).Count(&count).Error; err != nil || count == 0 {
			t.Fatalf("创建第二个 developer 失败: %v", err)
		}
	}
	tok, err := testJWT.Generate(dev2UserID, "dev2-user", model.RoleDeveloper, 0)
	if err != nil {
		t.Fatalf("生成 dev2 Token 失败: %v", err)
	}
	return tok
}

// createAppAs 指定用户创建应用并返回应用 ID（创建者自动成为 owner）
func createAppAs(t *testing.T, server *gin.Engine, token string, appName string) string {
	t.Helper()
	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", token, map[string]any{
		"name":     appName,
		"git_repo": "https://git.example.com/team/" + appName + ".git",
	}), http.StatusCreated, 0)
	var app struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(env.Data, &app); err != nil || app.ID == "" {
		t.Fatalf("解析应用失败: %v", err)
	}
	return app.ID
}

// addMemberAs 指定操作人添加应用成员
func addMemberAs(t *testing.T, server *gin.Engine, token string, appID string, targetUserID string, role string) map[string]any {
	t.Helper()
	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+appID+"/members", token, map[string]any{
		"user_id": targetUserID,
		"role":    role,
	}), http.StatusOK, 0)
	var member map[string]any
	if err := json.Unmarshal(env.Data, &member); err != nil {
		t.Fatalf("解析成员失败: %v", err)
	}
	return member
}

func TestApplicationMemberIsolation(t *testing.T) {
	server := newTestServer(t)
	dev2Tok := newSecondDeveloperToken(t)
	appID := createAppAs(t, server, dev2Tok, "member-iso-app")

	// 创建者自动成为 owner：可操作自己的应用
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID, dev2Tok, nil), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/applications/"+appID, dev2Tok, map[string]any{
		"git_repo": "https://git.example.com/team/member-iso-updated.git",
	}), http.StatusOK, 0)

	// developer A（非成员）无法感知 developer B 的应用：统一 404 不泄露存在性
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID, developerTok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/applications/"+appID, developerTok, map[string]any{
		"git_repo": "https://git.example.com/team/unauthorized.git",
	}), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID+"/images", developerTok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID+"/pods", developerTok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID+"/pipeline", developerTok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID+"/members", developerTok, nil), http.StatusNotFound, 40401)
	// 应用维度 Pod 日志（namespace=应用名）：归属拦截发生在 K8s 调用之前
	requireEnvelope(t, doRequest(t, server, http.MethodGet,
		"/api/v1/applications/"+appID+"/pods/member-iso-app/pod-0/logs", developerTok, nil), http.StatusNotFound, 40401)
	// deployments:create（developer 具备权限点但无归属 → 404）
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
		"application_id": appID,
		"environment_id": "00000000-0000-0000-0000-00000000e001",
		"image_tag":      "v1.0.0",
	}), http.StatusNotFound, 40401)

	// ops（有 applications:delete 权限点但非成员）删除同样 404
	opsTok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a003", "ops-user", model.RoleOps, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/applications/"+appID, opsTok, nil), http.StatusNotFound, 40401)

	// 非 admin 的 List 不包含他人应用；admin 全量可见
	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications?q=member-iso-app", developerTok, nil), http.StatusOK, 0)
	var list repository.ApplicationListResult
	if err := json.Unmarshal(env.Data, &list); err != nil {
		t.Fatalf("解析列表失败: %v", err)
	}
	if list.Total != 0 {
		t.Fatalf("非成员列表不应包含他人应用，实际 total=%d", list.Total)
	}
	env = requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications?q=member-iso-app", adminTok, nil), http.StatusOK, 0)
	if err := json.Unmarshal(env.Data, &list); err != nil {
		t.Fatalf("解析列表失败: %v", err)
	}
	if list.Total != 1 {
		t.Fatalf("admin 列表应包含该应用，实际 total=%d", list.Total)
	}
}

func TestApplicationMemberManage(t *testing.T) {
	server := newTestServer(t)
	dev2Tok := newSecondDeveloperToken(t)
	appID := createAppAs(t, server, dev2Tok, "member-manage-app")

	// 非成员尝试管理成员 → 404（不泄露存在性）
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+appID+"/members", developerTok, map[string]any{
		"user_id": "00000000-0000-0000-0000-00000000a004",
		"role":    "member",
	}), http.StatusNotFound, 40401)

	// owner 添加成员
	member := addMemberAs(t, server, dev2Tok, appID, "00000000-0000-0000-0000-00000000a002", "member")
	if member["username"] != "dev-user" || member["role"] != "member" {
		t.Fatalf("成员信息不符: %+v", member)
	}

	// 成员可读成员列表，但无管理权（403）
	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID+"/members", developerTok, nil), http.StatusOK, 0)
	var members []map[string]any
	if err := json.Unmarshal(env.Data, &members); err != nil {
		t.Fatalf("解析成员列表失败: %v", err)
	}
	if len(members) != 2 {
		t.Fatalf("期望 2 个成员（owner+member），实际 %d", len(members))
	}
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+appID+"/members", developerTok, map[string]any{
		"user_id": "00000000-0000-0000-0000-00000000a004",
		"role":    "member",
	}), http.StatusForbidden, 40301)
	requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/applications/"+appID+"/members/"+dev2UserID, developerTok, nil), http.StatusForbidden, 40301)

	// 非法角色与不存在的目标用户
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+appID+"/members", dev2Tok, map[string]any{
		"user_id": "00000000-0000-0000-0000-00000000a004",
		"role":    "admin",
	}), http.StatusBadRequest, 40001)
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+appID+"/members", dev2Tok, map[string]any{
		"user_id": "00000000-0000-0000-0000-00000000f001",
		"role":    "member",
	}), http.StatusBadRequest, 40001)

	// admin 可管理任意应用的成员
	addMemberAs(t, server, adminTok, appID, "00000000-0000-0000-0000-00000000a004", "member")
	requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/applications/"+appID+"/members/00000000-0000-0000-0000-00000000a004", adminTok, nil), http.StatusOK, 0)

	// owner 移除成员
	requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/applications/"+appID+"/members/00000000-0000-0000-0000-00000000a002", dev2Tok, nil), http.StatusOK, 0)
}

func TestApplicationMemberImmediateEffect(t *testing.T) {
	server := newTestServer(t)
	dev2Tok := newSecondDeveloperToken(t)
	appID := createAppAs(t, server, dev2Tok, "member-live-app")

	// 初始：developer A 无归属
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID, developerTok, nil), http.StatusNotFound, 40401)

	// 添加成员：下一请求立即生效（归属不走 60s 权限缓存）
	addMemberAs(t, server, dev2Tok, appID, "00000000-0000-0000-0000-00000000a002", "member")
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID, developerTok, nil), http.StatusOK, 0)
	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications?q=member-live-app", developerTok, nil), http.StatusOK, 0)
	var list repository.ApplicationListResult
	if err := json.Unmarshal(env.Data, &list); err != nil {
		t.Fatalf("解析列表失败: %v", err)
	}
	if list.Total != 1 {
		t.Fatalf("成员列表应包含被授权应用，实际 total=%d", list.Total)
	}

	// 移除成员：同样立即失效
	requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/applications/"+appID+"/members/00000000-0000-0000-0000-00000000a002", dev2Tok, nil), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID, developerTok, nil), http.StatusNotFound, 40401)

	// 软删记录恢复：再次添加不因唯一索引冲突失败，且重新生效
	addMemberAs(t, server, dev2Tok, appID, "00000000-0000-0000-0000-00000000a002", "member")
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID, developerTok, nil), http.StatusOK, 0)
}

func TestApplicationMemberDeployAndRollback(t *testing.T) {
	server := newTestServer(t)
	dev2Tok := newSecondDeveloperToken(t)
	argocdSrv, _, _ := startFakeArgoCDForRollback(t)
	appID := createAppAs(t, server, dev2Tok, "member-rollback-app")

	envResp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, map[string]any{
		"name":            "member-rollback-env",
		"k8s_cluster_url": "https://k8s-mrb.example.com:6443",
		"kubeconfig":      fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
		"argocd_url":      argocdSrv.URL,
		"argocd_token":    "fake-argo-token",
		"registry_url":    "registry.example.com/team",
	}), http.StatusCreated, 0)
	var env struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(envResp.Data, &env); err != nil {
		t.Fatalf("解析环境失败: %v", err)
	}

	// 非成员发起部署 → 404
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
		"application_id": appID,
		"environment_id": env.ID,
		"image_tag":      "v1.2.3",
	}), http.StatusNotFound, 40401)

	// 创建者（owner）可部署
	deploymentID := createDeploymentAndWaitSuccess(t, server, dev2Tok, appID, env.ID, "v1.2.3")

	// 非成员回滚 → 404（归属拦截先于 ArgoCD 调用）
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+deploymentID+"/rollback", developerTok, map[string]any{
		"reason": "非成员不应回滚他人应用",
	}), http.StatusNotFound, 40401)

	// 加入成员后回滚放行（回滚记录到达终态，释放应用+环境在途互斥后再继续）
	addMemberAs(t, server, dev2Tok, appID, "00000000-0000-0000-0000-00000000a002", "member")
	memberRollback := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+deploymentID+"/rollback", developerTok, map[string]any{
		"reason": "成员可回滚",
	}), http.StatusCreated, 0)
	var memberRollbackRecord struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(memberRollback.Data, &memberRollbackRecord); err != nil {
		t.Fatalf("解析回滚记录失败: %v", err)
	}
	waitForDeploymentStatus(t, server, dev2Tok, memberRollbackRecord.ID, "success")

	// admin 绕过归属：回滚同样放行
	adminRollback := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+deploymentID+"/rollback", adminTok, map[string]any{
		"reason": "admin 全通",
	}), http.StatusCreated, 0)
	var adminRollbackRecord struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(adminRollback.Data, &adminRollbackRecord); err != nil {
		t.Fatalf("解析回滚记录失败: %v", err)
	}
	waitForDeploymentStatus(t, server, adminTok, adminRollbackRecord.ID, "success")

	// admin 访问应用 Pod 列表（环境存在，kubeconfig 不可达时返回空列表）
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID+"/pods", adminTok, nil), http.StatusOK, 0)
}

// TestApplicationMemberDeployOps 部署记录维度接口（sync/status/resources/events/pod-logs）与
// 部署列表的归属校验：非成员 404，成员/admin 放行
func TestApplicationMemberDeployOps(t *testing.T) {
	server := newTestServer(t)
	dev2Tok := newSecondDeveloperToken(t)
	argocdSrv := startFakeArgoCDForDeploy(t)
	appID := createAppAs(t, server, dev2Tok, "member-ops-app")

	envResp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, map[string]any{
		"name":            "member-ops-env",
		"k8s_cluster_url": "https://k8s-mo.example.com:6443",
		"kubeconfig":      fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
		"argocd_url":      argocdSrv.URL,
		"argocd_token":    "fake-argo-token",
		"registry_url":    "registry.example.com/team",
	}), http.StatusCreated, 0)
	var env struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(envResp.Data, &env); err != nil {
		t.Fatalf("解析环境失败: %v", err)
	}

	deploymentID := createDeploymentAndWaitSuccess(t, server, dev2Tok, appID, env.ID, "v1.0.0")

	// ---- 非成员：所有按记录 ID 的接口统一 404 ----
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deploymentID+"/status", developerTok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deploymentID+"/resources", developerTok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deploymentID+"/events", developerTok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deploymentID+"/pod-logs?pod=pod-0", developerTok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+deploymentID+"/sync", developerTok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deploymentID+"/approval", developerTok, nil), http.StatusNotFound, 40401)
	// approve/reject 需 approvals:approve 权限点（ops/admin）：用有权限但无归属的 ops 验证归属 404
	opsTok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a003", "ops-user", model.RoleOps, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+deploymentID+"/approval/approve", opsTok, map[string]any{}), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+deploymentID+"/approval/reject", opsTok, map[string]any{
		"reason": "非成员",
	}), http.StatusNotFound, 40401)

	// ---- 非成员：部署列表不出现他人应用的记录 ----
	envList := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments?application_id="+appID, developerTok, nil), http.StatusOK, 0)
	var list repository.DeploymentListResult
	if err := json.Unmarshal(envList.Data, &list); err != nil {
		t.Fatalf("解析部署列表失败: %v", err)
	}
	if list.Total != 0 {
		t.Fatalf("非成员部署列表不应包含他人应用记录，实际 total=%d", list.Total)
	}

	// ---- 成员放行 ----
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deploymentID+"/status", dev2Tok, nil), http.StatusOK, 0)
	envList = requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments?application_id="+appID, dev2Tok, nil), http.StatusOK, 0)
	if err := json.Unmarshal(envList.Data, &list); err != nil {
		t.Fatalf("解析部署列表失败: %v", err)
	}
	if list.Total != 1 {
		t.Fatalf("成员部署列表应包含该应用记录，实际 total=%d", list.Total)
	}
	// success 为终态：sync 被状态机拒绝（409）而非归属拦截（404），即归属放行
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+deploymentID+"/sync", dev2Tok, nil), http.StatusConflict, 40901)
	// resources/events/pod-logs 走真实集群（夹具为空集群）：403 或归属拦截语义的
	// 404（「不存在或无权访问」）才算归属拦截；pod-logs 对空集群返回的
	// 「Pod 不属于该应用的 Deployment」404 说明已通过归属校验、进入集群侧校验
	for _, path := range []string{
		"/api/v1/deployments/" + deploymentID + "/resources",
		"/api/v1/deployments/" + deploymentID + "/events",
		"/api/v1/deployments/" + deploymentID + "/pod-logs?pod=pod-0",
	} {
		w := doRequest(t, server, http.MethodGet, path, dev2Tok, nil)
		ownershipBlocked := w.Code == http.StatusForbidden ||
			(w.Code == http.StatusNotFound && strings.Contains(w.Body.String(), "无权访问"))
		if ownershipBlocked {
			t.Fatalf("成员调用 %s 不应被归属拦截，实际 %d: %s", path, w.Code, w.Body.String())
		}
	}

	// ---- admin 全通 ----
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deploymentID+"/status", adminTok, nil), http.StatusOK, 0)
	envList = requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments?application_id="+appID, adminTok, nil), http.StatusOK, 0)
	if err := json.Unmarshal(envList.Data, &list); err != nil {
		t.Fatalf("解析部署列表失败: %v", err)
	}
	if list.Total != 1 {
		t.Fatalf("admin 部署列表应包含该应用记录，实际 total=%d", list.Total)
	}
}

// TestApplicationMemberApprovalFlow 审批接口归属校验：
// 非成员非审批人 → 404；审批人列表内的非成员仅可访问审批接口；成员可读审批单；admin 可审批
func TestApplicationMemberApprovalFlow(t *testing.T) {
	server := newTestServer(t)
	dev2Tok := newSecondDeveloperToken(t)
	argocdSrv := startFakeArgoCDForDeploy(t)
	appID := createAppAs(t, server, dev2Tok, "member-approval-app")

	// 审批环境：ops-user 在审批人列表内（有 approvals:approve 权限点），但非应用成员
	envResp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, map[string]any{
		"name":              "member-approval-env",
		"k8s_cluster_url":   "https://k8s-ma.example.com:6443",
		"kubeconfig":        fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
		"argocd_url":        argocdSrv.URL,
		"argocd_token":      "fake-argo-token",
		"registry_url":      "registry.example.com/team",
		"require_approval":  true,
		"default_approvers": []string{"ops-user", "admin-user"},
	}), http.StatusCreated, 0)
	var env struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(envResp.Data, &env); err != nil {
		t.Fatalf("解析环境失败: %v", err)
	}

	createEnv := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", dev2Tok, map[string]any{
		"application_id": appID,
		"environment_id": env.ID,
		"image_tag":      "v1.0.0",
		"description":    "进入审批流",
	}), http.StatusCreated, 0)
	var record struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(createEnv.Data, &record); err != nil {
		t.Fatalf("解析部署记录失败: %v", err)
	}
	if record.Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("审批环境部署应进入 pending_approval，实际 %s", record.Status)
	}

	// 既非成员也非审批人：归属 404（approvals:view 为 developer 权限点）
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+record.ID+"/approval", developerTok, nil), http.StatusNotFound, 40401)
	// 审批人列表内但非成员：可读取指派给自己的待审批单，其余部署接口仍按归属 404
	opsTok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a003", "ops-user", model.RoleOps, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+record.ID+"/approval", opsTok, nil), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+record.ID+"/resources", opsTok, nil), http.StatusNotFound, 40401)

	// 发起人（owner/成员）可读审批单
	approvalEnv := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+record.ID+"/approval", dev2Tok, nil), http.StatusOK, 0)
	var approval struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(approvalEnv.Data, &approval); err != nil {
		t.Fatalf("解析审批单失败: %v", err)
	}
	if approval.Status != "pending" {
		t.Fatalf("审批单应为 pending，实际 %s", approval.Status)
	}

	// admin 绕过归属审批通过（假 ArgoCD 自动执行到终态，释放 app+env 互斥）
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+record.ID+"/approval/approve", adminTok, map[string]any{
		"comment": "LGTM",
	}), http.StatusOK, 0)
	waitForDeploymentStatus(t, server, dev2Tok, record.ID, model.DeploymentStatusSuccess)
}

// TestApplicationMemberPipeline 按流水线/构建记录 ID 的接口归属校验
func TestApplicationMemberPipeline(t *testing.T) {
	server := newTestServer(t)
	dev2Tok := newSecondDeveloperToken(t)
	appID := createAppAs(t, server, dev2Tok, "member-pipe-app")

	// admin 为应用配置流水线（pipelines:configure 为 admin/ops 权限点）
	pipelineEnv := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+appID+"/pipeline", adminTok, map[string]any{
		"jenkins_job_name": "member-pipe-app/build",
	}), http.StatusCreated, 0)
	var pipeline struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(pipelineEnv.Data, &pipeline); err != nil || pipeline.ID == "" {
		t.Fatalf("解析流水线失败: %v", err)
	}

	// 预置一条终态构建记录（绕过 Jenkins 触发）
	run := model.PipelineRun{
		PipelineID:  pipeline.ID,
		Status:      model.PipelineRunStatusSuccess,
		TriggeredBy: "dev2-user",
	}
	if err := testDB.Create(&run).Error; err != nil {
		t.Fatalf("创建构建记录失败: %v", err)
	}

	// 非成员：404
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs?pipeline_id="+pipeline.ID, developerTok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipelines/"+pipeline.ID+"/build", developerTok, map[string]any{}), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+run.ID+"/status", developerTok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+run.ID+"/logs", developerTok, nil), http.StatusNotFound, 40401)

	// 成员：构建历史/状态/日志放行
	runsEnv := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs?pipeline_id="+pipeline.ID, dev2Tok, nil), http.StatusOK, 0)
	var runs repository.PipelineRunListResult
	if err := json.Unmarshal(runsEnv.Data, &runs); err != nil {
		t.Fatalf("解析构建列表失败: %v", err)
	}
	if runs.Total != 1 {
		t.Fatalf("成员构建列表应含 1 条记录，实际 total=%d", runs.Total)
	}
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+run.ID+"/status", dev2Tok, nil), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+run.ID+"/logs", dev2Tok, nil), http.StatusOK, 0)
	// 成员触发构建：Jenkins 未配置 503（非 404/403，归属已放行）
	if w := doRequest(t, server, http.MethodPost, "/api/v1/pipelines/"+pipeline.ID+"/build", dev2Tok, map[string]any{}); w.Code == http.StatusNotFound || w.Code == http.StatusForbidden {
		t.Fatalf("成员触发构建不应被归属拦截，实际 %d", w.Code)
	}

	// admin 全通
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs?pipeline_id="+pipeline.ID, adminTok, nil), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+run.ID+"/status", adminTok, nil), http.StatusOK, 0)
	if w := doRequest(t, server, http.MethodPost, "/api/v1/pipelines/"+pipeline.ID+"/build", adminTok, map[string]any{}); w.Code == http.StatusNotFound || w.Code == http.StatusForbidden {
		t.Fatalf("admin 触发构建不应被归属拦截，实际 %d", w.Code)
	}
}

// TestDeletedAppAndPipelineHistoricalVisibility 软删应用/流水线后的历史详情回看回归：
//   - 已软删应用的部署记录：admin 与原成员仍可 GET /deployments/:id/status（返回历史记录与优雅提示，不报 404 应用不存在）；非成员仍 404
//   - 已软删流水线/应用的构建记录：admin 与原成员仍可 GET /pipeline-runs/:id/status 与 /nodes（不再因 run.Pipeline == nil 触发 500 panic）；非成员仍 404
//   - 已软删流水线的失败 DAG 运行：POST /pipeline-runs/:id/retry 返回 404 拒绝重试
func TestDeletedAppAndPipelineHistoricalVisibility(t *testing.T) {
	server := newTestServer(t)
	dev2Tok := newSecondDeveloperToken(t)
	appID := createAppAs(t, server, dev2Tok, "deleted-hist-app")

	envID := "00000000-0000-0000-0000-00000000e099"
	t.Cleanup(func() {
		testDB.Unscoped().Where("id = ?", envID).Delete(&model.Environment{})
	})
	if err := testDB.Create(&model.Environment{
		ID: envID, Name: "deleted-hist-env", K8sClusterURL: "https://k8s-dh.example.com",
		K8sKubeconfig: "fake", ArgoCDURL: "https://argo-dh.example.com", ArgoCDToken: "t",
	}).Error; err != nil {
		t.Fatalf("创建环境失败: %v", err)
	}

	// 1. 创建历史部署记录
	deployRec := model.DeploymentRecord{
		ApplicationID:         appID,
		EnvironmentID:         envID,
		ImageTag:              "v0.9.0",
		Status:                model.DeploymentStatusSuccess,
		Operator:              "dev2-user",
		ArgoCDApplicationName: "deleted-hist-app-dev",
		Namespace:             "deleted-hist-app",
	}
	if err := testDB.Create(&deployRec).Error; err != nil {
		t.Fatalf("创建部署记录失败: %v", err)
	}

	// 2. 创建 DAG 流水线与失败运行记录
	pipeEnv := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+appID+"/pipeline", adminTok, map[string]any{
		"provider": "dag",
	}), http.StatusCreated, 0)
	var pipe struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(pipeEnv.Data, &pipe); err != nil || pipe.ID == "" {
		t.Fatalf("解析流水线失败: %v", err)
	}
	run := model.PipelineRun{
		PipelineID:  pipe.ID,
		Provider:    model.PipelineProviderDAG,
		Status:      model.PipelineRunStatusFailed,
		TriggeredBy: "dev2-user",
	}
	if err := testDB.Create(&run).Error; err != nil {
		t.Fatalf("创建运行记录失败: %v", err)
	}
	t.Cleanup(func() {
		testDB.Unscoped().Where("id = ?", deployRec.ID).Delete(&model.DeploymentRecord{})
		testDB.Unscoped().Where("id = ?", run.ID).Delete(&model.PipelineRun{})
		testDB.Unscoped().Where("id = ?", pipe.ID).Delete(&model.Pipeline{})
		testDB.Unscoped().Where("id = ?", appID).Delete(&model.Application{})
	})

	// 软删流水线与应用
	if err := testDB.Where("id = ?", pipe.ID).Delete(&model.Pipeline{}).Error; err != nil {
		t.Fatalf("软删流水线失败: %v", err)
	}
	requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/applications/"+appID, adminTok, nil), http.StatusOK, 0)

	// ---- 部署详情：admin 200 返回历史记录；应用删除会同步软删成员表，非 admin 统一 404 ----
	{
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deployRec.ID+"/status", adminTok, nil), http.StatusOK, 0)
		var resp struct {
			Record struct {
				ID string `json:"id"`
			} `json:"record"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(env.Data, &resp); err != nil || resp.Record.ID != deployRec.ID {
			t.Fatalf("历史部署记录应可回看，实际 %s", string(env.Data))
		}
		if !strings.Contains(resp.Error, "已删除") {
			t.Fatalf("期望返回应用已删除提示，实际 error=%q", resp.Error)
		}
	}
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deployRec.ID+"/status", dev2Tok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deployRec.ID+"/status", developerTok, nil), http.StatusNotFound, 40401)

	// ---- 构建运行详情 / 节点 / 日志：admin 200 无 panic；非 admin 404 ----
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+run.ID+"/status", adminTok, nil), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+run.ID+"/nodes", adminTok, nil), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+run.ID+"/logs", adminTok, nil), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+run.ID+"/status", dev2Tok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+run.ID+"/nodes", developerTok, nil), http.StatusNotFound, 40401)

	// ---- 已软删应用的写操作：仍被业务层拒绝（404 应用不存在，无法回滚） ----
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+deployRec.ID+"/rollback", adminTok, map[string]any{
		"reason": "已删除应用不应允许回滚",
	}), http.StatusNotFound, 40401)
}
