package integration

import (
	"encoding/json"
	"net/http"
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
		"memory_limit": "1Gi",
	}), http.StatusOK, 0)

	// developer A（非成员）无法感知 developer B 的应用：统一 404 不泄露存在性
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID, developerTok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/applications/"+appID, developerTok, map[string]any{
		"memory_limit": "2Gi",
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
	argocdSrv, _ := startFakeArgoCDForRollback(t)
	appID := createAppAs(t, server, dev2Tok, "member-rollback-app")

	envResp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, map[string]any{
		"name":         "member-rollback-env",
		"k8s_cluster_url": "https://k8s-mrb.example.com:6443",
		"kubeconfig":   fakeKubeconfig("https://unused.example.com"),
		"argocd_url":   argocdSrv.URL,
		"argocd_token": "fake-argo-token",
		"registry_url": "registry.example.com/team",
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
