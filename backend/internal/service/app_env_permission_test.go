package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
)

type mapPermChecker map[string]map[string]bool

func (m mapPermChecker) HasPermission(_ context.Context, userID, perm string) (bool, error) {
	return m[userID][perm], nil
}

// TestEvaluateAppEnvPermissionsContractMetadata 验证 Contract P0-1：
// 保留全部既有扁平 JSON 字段，并补充 is_frozen / freeze_reason / can_pod_logs / pod_logs_reason / can_pod_exec / pod_exec_reason。
func TestEvaluateAppEnvPermissionsContractMetadata(t *testing.T) {
	ctx := context.Background()
	app := &model.Application{ID: uuid.NewString(), Name: "orders"}

	devUser := middleware.CurrentUser{ID: uuid.NewString(), Username: "dev1", Role: model.RoleDeveloper}
	viewerUser := middleware.CurrentUser{ID: uuid.NewString(), Username: "viewer1", Role: "viewer"}
	sreUser := middleware.CurrentUser{ID: uuid.NewString(), Username: "sre1", Role: "sre"}
	adminUser := middleware.CurrentUser{ID: uuid.NewString(), Username: "admin1", Role: model.RoleAdmin}

	perms := mapPermChecker{
		devUser.ID:    {model.PermApplicationsView: true},
		viewerUser.ID: {model.PermApplicationsView: true},
		sreUser.ID:    {model.PermApplicationsView: true, model.PermPodsLogs: true, model.PermPodsExec: true},
	}

	// 1. 封网非生产环境：is_frozen=true, freeze_reason 透出，只读 pod_logs 放行，pod_exec 被封网拦截
	frozenDevEnv := &model.Environment{
		ID:           uuid.NewString(),
		Name:         "staging",
		IsActive:     true,
		IsFrozen:     true,
		FreezeReason: "大促封网",
	}
	mFrozen, err := EvaluateAppEnvPermissions(ctx, nil, perms, sreUser, app, frozenDevEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !mFrozen.IsFrozen || mFrozen.FreezeReason != "大促封网" {
		t.Fatalf("expected is_frozen=true freeze_reason=大促封网, got %+v", mFrozen)
	}
	if !mFrozen.CanPodLogs {
		t.Fatalf("read-only pod_logs must stay allowed during freeze, got reason=%q", mFrozen.PodLogsReason)
	}
	if mFrozen.CanPodExec || !strings.Contains(mFrozen.PodExecReason, "大促封网") {
		t.Fatalf("pod_exec must be blocked during freeze with freeze_reason, got ok=%v reason=%q", mFrozen.CanPodExec, mFrozen.PodExecReason)
	}

	// 2. 角色控版非生产环境：developer 可看只读 pod_logs，无 pods:exec / 不在白名单则 pod_exec 为 false
	qaGatedEnv := &model.Environment{
		ID:                 uuid.NewString(),
		Name:               "uat",
		IsActive:           true,
		AllowedDeployRoles: model.StringList{model.RoleQA, "sre"},
	}
	mDevUAT, err := EvaluateAppEnvPermissions(ctx, nil, perms, devUser, app, qaGatedEnv)
	if err != nil {
		t.Fatal(err)
	}
	if mDevUAT.IsFrozen || mDevUAT.FreezeReason != "" {
		t.Fatalf("non-frozen env must have is_frozen=false and empty freeze_reason, got %+v", mDevUAT)
	}
	if !mDevUAT.CanPodLogs {
		t.Fatalf("developer must be allowed read-only pod_logs in non-prod gated env, got reason=%q", mDevUAT.PodLogsReason)
	}
	if mDevUAT.CanPodExec || mDevUAT.PodExecReason == "" {
		t.Fatalf("developer must be denied pod_exec in QA-gated env, got %+v", mDevUAT)
	}

	// 3. 自定义 viewer（仅 applications:view）：非生产可看 pod_logs，不可 pod_exec
	devEnv := &model.Environment{ID: uuid.NewString(), Name: "dev", IsActive: true}
	mViewer, err := EvaluateAppEnvPermissions(ctx, nil, perms, viewerUser, app, devEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !mViewer.CanPodLogs {
		t.Fatalf("viewer with applications:view must be allowed non-prod pod_logs, got reason=%q", mViewer.PodLogsReason)
	}
	if mViewer.CanPodExec || !strings.Contains(mViewer.PodExecReason, "pods:exec") {
		t.Fatalf("viewer without pods:exec must be denied pod_exec, got ok=%v reason=%q", mViewer.CanPodExec, mViewer.PodExecReason)
	}

	// 4. 自定义 sre（含 pods:logs + pods:exec）：生产环境 allow_pod_exec=false 时 pod_logs 放行、pod_exec 拦截；开启后双放行
	prodClosed := &model.Environment{ID: uuid.NewString(), Name: "prod", IsActive: true, IsProduction: true, AllowPodExec: false}
	mProdClosed, err := EvaluateAppEnvPermissions(ctx, nil, perms, sreUser, app, prodClosed)
	if err != nil {
		t.Fatal(err)
	}
	if !mProdClosed.CanPodLogs {
		t.Fatalf("sre with pods:logs must be allowed prod pod_logs, got reason=%q", mProdClosed.PodLogsReason)
	}
	if mProdClosed.CanPodExec || mProdClosed.PodExecReason == "" {
		t.Fatalf("prod env with allow_pod_exec=false must deny pod_exec, got %+v", mProdClosed)
	}

	prodOpen := &model.Environment{ID: uuid.NewString(), Name: "prod", IsActive: true, IsProduction: true, AllowPodExec: true}
	mProdOpen, err := EvaluateAppEnvPermissions(ctx, nil, perms, sreUser, app, prodOpen)
	if err != nil {
		t.Fatal(err)
	}
	if !mProdOpen.CanPodLogs || !mProdOpen.CanPodExec {
		t.Fatalf("sre with pods:logs+pods:exec in open prod env must have both allowed, got %+v", mProdOpen)
	}
	mDevProd, err := EvaluateAppEnvPermissions(ctx, nil, perms, devUser, app, prodOpen)
	if err != nil {
		t.Fatal(err)
	}
	if mDevProd.CanPodLogs || !strings.Contains(mDevProd.PodLogsReason, "pods:logs") {
		t.Fatalf("developer without pods:logs must be denied prod pod_logs, got ok=%v reason=%q", mDevProd.CanPodLogs, mDevProd.PodLogsReason)
	}

	// 5. JSON 契约校验：既有扁平字段与新增字段同时存在且扁平输出
	mAdmin, err := EvaluateAppEnvPermissions(ctx, nil, perms, adminUser, app, frozenDevEnv)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(mAdmin)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"effective_role", "is_frozen", "freeze_reason",
		"can_deploy", "can_edit_config", "can_restart",
		"can_scale", "can_rollback", "can_unbind",
		"can_delete_pod", "can_pod_logs", "can_pod_exec",
	} {
		if _, exists := obj[key]; !exists {
			t.Fatalf("AppEnvPermissionMatrix JSON 缺少字段 %q: %s", key, string(raw))
		}
	}
}
