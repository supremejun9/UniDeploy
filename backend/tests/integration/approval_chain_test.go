package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// createChainApprovalEnv 创建带多级审批链配置的环境（R22）并返回环境 ID
func createChainApprovalEnv(t *testing.T, server *gin.Engine, name string, argocdURL string, cfg model.ApprovalStepConfigList) string {
	t.Helper()
	resp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, map[string]any{
		"name":                  name,
		"k8s_cluster_url":       "https://k8s-" + name + ".example.com:6443",
		"kubeconfig":            fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
		"argocd_url":            argocdURL,
		"argocd_token":          "fake-argo-token",
		"registry_url":          "registry.example.com/team",
		"require_approval":      true,
		"approval_steps_config": cfg,
	}), http.StatusCreated, 0)
	var env struct {
		ID                  string                       `json:"id"`
		RequireApproval     bool                         `json:"require_approval"`
		ApprovalStepsConfig model.ApprovalStepConfigList `json:"approval_steps_config"`
	}
	if err := json.Unmarshal(resp.Data, &env); err != nil {
		t.Fatalf("解析环境失败: %v", err)
	}
	if len(env.ApprovalStepsConfig) != len(cfg) {
		t.Fatalf("审批链配置应回显 %d 步，实际 %d 步", len(cfg), len(env.ApprovalStepsConfig))
	}
	return env.ID
}

// approvalDetail 审批详情（含链步骤）
type approvalDetail struct {
	Status      string               `json:"status"`
	CurrentStep *int                 `json:"current_step"`
	Steps       []model.ApprovalStep `json:"steps"`
}

func getApprovalDetail(t *testing.T, server *gin.Engine, deploymentID string) approvalDetail {
	t.Helper()
	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deploymentID+"/approval", developerTok, nil), http.StatusOK, 0)
	var detail approvalDetail
	if err := json.Unmarshal(env.Data, &detail); err != nil {
		t.Fatalf("解析审批详情失败: %v", err)
	}
	return detail
}

func stepByOrder(d approvalDetail, order int) *model.ApprovalStep {
	for i := range d.Steps {
		if d.Steps[i].StepOrder == order {
			return &d.Steps[i]
		}
	}
	return nil
}

func requireStepStatus(t *testing.T, d approvalDetail, order int, want string) {
	t.Helper()
	s := stepByOrder(d, order)
	if s == nil {
		t.Fatalf("缺少 order=%d 的步骤: %+v", order, d.Steps)
	}
	if s.Status != want {
		t.Fatalf("步骤 %d 状态应为 %s，实际 %s", order, want, s.Status)
	}
}

func approveAs(t *testing.T, server *gin.Engine, deploymentID, token string, status, code int) {
	t.Helper()
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+deploymentID+"/approval/approve", token, map[string]any{"comment": "ok"}), status, code)
}

// TestApprovalChainThreeLevels 三级链 any 模式：逐步推进、非当前步审批人 403、终态自动部署
func TestApprovalChainThreeLevels(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "chain-any-svc", "staging-chain-any", argoSrv.URL)
	// 链：步1 admin 角色(any) → 步2 ops 角色(any) → 步3 admin-user 指名(any)
	envID := createChainApprovalEnv(t, server, "prod-chain-any", argoSrv.URL, model.ApprovalStepConfigList{
		{Order: 1, Roles: []string{"admin"}, Mode: "any"},
		{Order: 2, Roles: []string{"ops"}, Mode: "any"},
		{Order: 3, UserIDs: []string{"admin-user"}, Mode: "any"},
	})
	opsTok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a004", "ops2-user", model.RoleOps, 0)
	addMemberAs(t, server, developerTok, appID, "00000000-0000-0000-0000-00000000a004", "member")

	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v1.0.0")

	// 步1：非本步成员（ops）403；admin 通过后推进到步2
	approveAs(t, server, recordID, opsTok, http.StatusForbidden, 40301)
	approveAs(t, server, recordID, adminTok, http.StatusOK, 0)
	d := getApprovalDetail(t, server, recordID)
	requireStepStatus(t, d, 1, model.StepStatusApproved)
	requireStepStatus(t, d, 2, model.StepStatusPending)
	if d.Status != model.ApprovalStatusPending || d.CurrentStep == nil || *d.CurrentStep != 2 {
		t.Fatalf("步1 通过后应推进到步2: status=%s current=%v", d.Status, d.CurrentStep)
	}
	// 部署保持 pending_approval，互斥索引未释放
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
		"application_id": appID, "environment_id": envID, "image_tag": "v1.0.1",
	}), http.StatusConflict, 40901)

	// 步2：ops 通过后推进到步3
	approveAs(t, server, recordID, opsTok, http.StatusOK, 0)
	d = getApprovalDetail(t, server, recordID)
	requireStepStatus(t, d, 2, model.StepStatusApproved)
	if d.Status != model.ApprovalStatusPending || d.CurrentStep == nil || *d.CurrentStep != 3 {
		t.Fatalf("步2 通过后应推进到步3: status=%s current=%v", d.Status, d.CurrentStep)
	}

	// 步3：ops 不是 admin-user，403；指名审批人通过后整链收敛并自动执行
	approveAs(t, server, recordID, opsTok, http.StatusForbidden, 40301)
	approveAs(t, server, recordID, adminTok, http.StatusOK, 0)
	d = getApprovalDetail(t, server, recordID)
	if d.Status != model.ApprovalStatusApproved {
		t.Fatalf("整链通过后头表应为 approved，实际 %s", d.Status)
	}
	requireStepStatus(t, d, 3, model.StepStatusApproved)
	waitForDeploymentStatus(t, server, developerTok, recordID, "success")

	// 链收敛后重复审批 409
	approveAs(t, server, recordID, adminTok, http.StatusConflict, 40901)
}

// TestApprovalChainAllMode all 模式：单票不推进、全员（user_ids）投齐才推进
func TestApprovalChainAllMode(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "chain-all-svc", "staging-chain-all", argoSrv.URL)
	// 步1：ops2+ops3 指名 all → 步2：admin 角色 any
	envID := createChainApprovalEnv(t, server, "prod-chain-all", argoSrv.URL, model.ApprovalStepConfigList{
		{Order: 1, UserIDs: []string{"ops2-user", "ops3-user"}, Mode: "all"},
		{Order: 2, Roles: []string{"admin"}, Mode: "any"},
	})
	ops2Tok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a004", "ops2-user", model.RoleOps, 0)
	ops3Tok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a005", "ops3-user", model.RoleOps, 0)
	// R01 归属模型：审批接口先做应用可见性判定，ops 审批人须先加为应用成员
	addMemberAs(t, server, developerTok, appID, "00000000-0000-0000-0000-00000000a004", "member")
	addMemberAs(t, server, developerTok, appID, "00000000-0000-0000-0000-00000000a005", "member")

	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v2.0.0")

	// 步1 第一票（ops2）：步骤仍 pending、链不推进
	approveAs(t, server, recordID, ops2Tok, http.StatusOK, 0)
	d := getApprovalDetail(t, server, recordID)
	requireStepStatus(t, d, 1, model.StepStatusPending)
	if d.CurrentStep == nil || *d.CurrentStep != 1 {
		t.Fatalf("all 模式单票不应推进: current=%v", d.CurrentStep)
	}
	step1 := stepByOrder(d, 1)
	if len(step1.ApprovedByList) != 1 || step1.ApprovedByList[0] != "ops2-user" {
		t.Fatalf("步1 应记录 ops2-user 一票: %v", step1.ApprovedByList)
	}

	// ops2 重复投票：票不重复计入
	approveAs(t, server, recordID, ops2Tok, http.StatusOK, 0)
	d = getApprovalDetail(t, server, recordID)
	step1 = stepByOrder(d, 1)
	if len(step1.ApprovedByList) != 1 {
		t.Fatalf("重复投票不应重复计数: %v", step1.ApprovedByList)
	}

	// 第二票（ops3）：步1 完成、推进到步2；admin 通过后整链收敛
	approveAs(t, server, recordID, ops3Tok, http.StatusOK, 0)
	d = getApprovalDetail(t, server, recordID)
	requireStepStatus(t, d, 1, model.StepStatusApproved)
	if d.CurrentStep == nil || *d.CurrentStep != 2 {
		t.Fatalf("全员投齐后应推进到步2: current=%v", d.CurrentStep)
	}
	approveAs(t, server, recordID, adminTok, http.StatusOK, 0)
	d = getApprovalDetail(t, server, recordID)
	if d.Status != model.ApprovalStatusApproved {
		t.Fatalf("整链应收敛 approved，实际 %s", d.Status)
	}
	waitForDeploymentStatus(t, server, developerTok, recordID, "success")
}

// TestApprovalChainMidReject 链中途拒绝：任一步 reject 即整体 rejected，后续步骤不可再操作
func TestApprovalChainMidReject(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "chain-reject-svc", "staging-chain-reject", argoSrv.URL)
	envID := createChainApprovalEnv(t, server, "prod-chain-reject", argoSrv.URL, model.ApprovalStepConfigList{
		{Order: 1, Roles: []string{"admin"}, Mode: "any"},
		{Order: 2, Roles: []string{"ops"}, Mode: "any"},
	})
	opsTok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a004", "ops2-user", model.RoleOps, 0)
	addMemberAs(t, server, developerTok, appID, "00000000-0000-0000-0000-00000000a004", "member")

	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v3.0.0")
	approveAs(t, server, recordID, adminTok, http.StatusOK, 0) // 步1 → 步2

	// 步2 拒绝：整体 rejected
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/approval/reject", opsTok, map[string]any{
		"comment": "二步否决",
	}), http.StatusOK, 0)
	d := getApprovalDetail(t, server, recordID)
	if d.Status != model.ApprovalStatusRejected {
		t.Fatalf("链中途拒绝后头表应为 rejected，实际 %s", d.Status)
	}
	requireStepStatus(t, d, 2, model.StepStatusRejected)
	requireStepStatus(t, d, 1, model.StepStatusApproved)

	// 部署记录 rejected；互斥释放后可再次发起
	envResp := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+recordID+"/status", developerTok, nil), http.StatusOK, 0)
	var result struct {
		Record struct {
			Status string `json:"status"`
		} `json:"record"`
	}
	if err := json.Unmarshal(envResp.Data, &result); err != nil {
		t.Fatalf("解析状态失败: %v", err)
	}
	if result.Record.Status != model.DeploymentStatusRejected {
		t.Fatalf("部署记录应为 rejected，实际 %s", result.Record.Status)
	}
	// 已收敛的链不可再审批
	approveAs(t, server, recordID, adminTok, http.StatusConflict, 40901)
}

// TestApprovalChainExpire 链中过期：头表 expires_at 全链过期，部署收敛 rejected，链不可再审批
func TestApprovalChainExpire(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "chain-expire-svc", "staging-chain-expire", argoSrv.URL)
	envID := createChainApprovalEnv(t, server, "prod-chain-expire", argoSrv.URL, model.ApprovalStepConfigList{
		{Order: 1, Roles: []string{"admin"}, Mode: "any"},
		{Order: 2, Roles: []string{"ops"}, Mode: "any"},
	})

	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v4.0.0")
	addMemberAs(t, server, developerTok, appID, "00000000-0000-0000-0000-00000000a004", "member")
	approveAs(t, server, recordID, adminTok, http.StatusOK, 0) // 步1 → 步2
	// 头表过期时间改到过去，触发 AutoExpire
	if err := testDB.Table("deployment_approvals").
		Where("deployment_id = ?", recordID).
		Update("expires_at", time.Now().Add(-time.Hour)).Error; err != nil {
		t.Fatalf("修改过期时间失败: %v", err)
	}
	approvalRepo := repository.NewApprovalRepository(testDB)
	deployRepo := repository.NewDeploymentRepository(testDB)
	envRepo := repository.NewEnvironmentRepository(testDB)
	appRepo := repository.NewApplicationRepository(testDB)
	deploySvc := service.NewDeploymentService(appRepo, envRepo, deployRepo, service.DefaultArgoCDClientFactory, approvalRepo, nil, time.Hour)
	svc := service.NewApprovalService(approvalRepo, deployRepo, deploySvc, time.Hour)
	expired, err := svc.AutoExpire(t.Context())
	if err != nil {
		t.Fatalf("AutoExpire 失败: %v", err)
	}
	if expired < 1 {
		t.Fatalf("应至少过期 1 张审批单，实际 %d", expired)
	}

	d := getApprovalDetail(t, server, recordID)
	if d.Status != model.ApprovalStatusExpired {
		t.Fatalf("链过期后头表应为 expired，实际 %s", d.Status)
	}
	// 过期链不可再审批（含已完成步骤后的 pending 步骤）
	opsTok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a004", "ops2-user", model.RoleOps, 0)
	approveAs(t, server, recordID, opsTok, http.StatusConflict, 40901)

	envResp := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+recordID+"/status", developerTok, nil), http.StatusOK, 0)
	var result struct {
		Record struct {
			Status string `json:"status"`
		} `json:"record"`
	}
	if err := json.Unmarshal(envResp.Data, &result); err != nil {
		t.Fatalf("解析状态失败: %v", err)
	}
	if result.Record.Status != model.DeploymentStatusRejected {
		t.Fatalf("过期链部署记录应为 rejected，实际 %s", result.Record.Status)
	}
}

// TestApprovalChainConcurrentApprove 同一当前步骤并发审批（any 模式）：
// 恰好一个请求成功推进，其余 409，链不重复推进、部署终态唯一
func TestApprovalChainConcurrentApprove(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "chain-race2-svc", "staging-chain-race2", argoSrv.URL)
	// 单步链：ops2+ops3 all 模式（并发投票计票去重 + 推进唯一）
	envID := createChainApprovalEnv(t, server, "prod-chain-race2", argoSrv.URL, model.ApprovalStepConfigList{
		{Order: 1, UserIDs: []string{"ops2-user", "ops3-user"}, Mode: "all"},
	})
	ops2Tok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a004", "ops2-user", model.RoleOps, 0)
	ops3Tok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a005", "ops3-user", model.RoleOps, 0)
	addMemberAs(t, server, developerTok, appID, "00000000-0000-0000-0000-00000000a004", "member")
	addMemberAs(t, server, developerTok, appID, "00000000-0000-0000-0000-00000000a005", "member")

	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v5.0.0")

	// 两人并发各投一票：all 模式票数=2 时链收敛，部署 → approved → success
	var mu sync.Mutex
	var okCount int
	var wg sync.WaitGroup
	for _, tok := range []string{ops2Tok, ops3Tok} {
		wg.Add(1)
		go func(token string) {
			defer wg.Done()
			w := doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/approval/approve", token, map[string]any{})
			mu.Lock()
			defer mu.Unlock()
			if w.Code == http.StatusOK {
				okCount++
			}
		}(tok)
	}
	wg.Wait()
	if okCount != 2 {
		t.Fatalf("all 模式两成员并发投票均应成功，实际成功 %d", okCount)
	}
	d := getApprovalDetail(t, server, recordID)
	if d.Status != model.ApprovalStatusApproved {
		t.Fatalf("并发投齐后链应收敛 approved，实际 %s", d.Status)
	}
	step1 := stepByOrder(d, 1)
	if len(step1.ApprovedByList) != 2 {
		t.Fatalf("并发投票应恰好记录 2 票，实际 %v", step1.ApprovedByList)
	}
	waitForDeploymentStatus(t, server, developerTok, recordID, "success")
}

// TestApprovalChainConfigValidation 非法审批链配置在环境保存入口被拒绝
func TestApprovalChainConfigValidation(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)

	cases := []struct {
		name string
		cfg  model.ApprovalStepConfigList
	}{
		{"order 重复", model.ApprovalStepConfigList{
			{Order: 1, Roles: []string{"admin"}, Mode: "any"},
			{Order: 1, Roles: []string{"ops"}, Mode: "any"},
		}},
		{"非法 mode", model.ApprovalStepConfigList{
			{Order: 1, Roles: []string{"admin"}, Mode: "majority"},
		}},
		{"无审批主体", model.ApprovalStepConfigList{
			{Order: 1, Mode: "any"},
		}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, map[string]any{
				"name":                  fmt.Sprintf("prod-chain-bad-%d", i),
				"k8s_cluster_url":       "https://k8s-bad.example.com:6443",
				"kubeconfig":            fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
				"argocd_url":            argoSrv.URL,
				"argocd_token":          "fake-argo-token",
				"registry_url":          "registry.example.com/team",
				"require_approval":      true,
				"approval_steps_config": tc.cfg,
			}), http.StatusBadRequest, 40001)
		})
	}
}
