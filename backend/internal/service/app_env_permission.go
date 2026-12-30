package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
)

// 应用×环境操作权限矩阵动作常量
const (
	EnvActionDeploy      = "deploy"
	EnvActionEditConfig  = "edit_config"
	EnvActionEditSecrets = "edit_secrets"
	EnvActionRestart     = "restart"
	EnvActionScale       = "scale"
	EnvActionRollback    = "rollback"
	EnvActionUnbind      = "unbind"
	EnvActionDeletePod   = "delete_pod"
	EnvActionPodLogs     = "pod_logs"
	EnvActionPodExec     = "pod_exec"
)

// EnvPermissionOptions 权限判定附加开关（如管理员封网强推、晋升发布通道）
type EnvPermissionOptions struct {
	Force      bool
	IsPromoted bool
}

// AppEnvPermissionMatrix 前端 <DisabledWithReason> 消费的完整应用×环境操作权限矩阵。
type AppEnvPermissionMatrix struct {
	EffectiveRole     string `json:"effective_role"`
	IsFrozen          bool   `json:"is_frozen"`
	FreezeReason      string `json:"freeze_reason,omitempty"`
	CanDeploy         bool   `json:"can_deploy"`
	DeployReason      string `json:"deploy_reason,omitempty"`
	CanEditConfig     bool   `json:"can_edit_config"`
	EditConfigReason  string `json:"edit_config_reason,omitempty"`
	CanEditSecrets    bool   `json:"can_edit_secrets"`
	EditSecretsReason string `json:"edit_secrets_reason,omitempty"`
	CanRestart        bool   `json:"can_restart"`
	RestartReason     string `json:"restart_reason,omitempty"`
	CanScale          bool   `json:"can_scale"`
	ScaleReason       string `json:"scale_reason,omitempty"`
	CanRollback       bool   `json:"can_rollback"`
	RollbackReason    string `json:"rollback_reason,omitempty"`
	CanUnbind         bool   `json:"can_unbind"`
	UnbindReason      string `json:"unbind_reason,omitempty"`
	CanDeletePod      bool   `json:"can_delete_pod"`
	DeletePodReason   string `json:"delete_pod_reason,omitempty"`
	CanPodLogs        bool   `json:"can_pod_logs"`
	PodLogsReason     string `json:"pod_logs_reason,omitempty"`
	CanPodExec        bool   `json:"can_pod_exec"`
	PodExecReason     string `json:"pod_exec_reason,omitempty"`
}

// isNilPermChecker 安全判空（规避 Go typed-nil 接口陷阱，如 (*PermissionService)(nil)）。
func isNilPermChecker(perms middleware.PermissionChecker) bool {
	if perms == nil {
		return true
	}
	if ps, ok := perms.(*PermissionService); ok && ps == nil {
		return true
	}
	return false
}

func hasPerm(ctx context.Context, perms middleware.PermissionChecker, userID, perm string) (bool, error) {
	if isNilPermChecker(perms) {
		return false, nil
	}
	return perms.HasPermission(ctx, userID, perm)
}

// userMatchesAnyRole 判断用户主角色或 RBAC 角色列表与 allowedRoles 是否存在交集（忽略大小写）。
func userMatchesAnyRole(user middleware.CurrentUser, allowedRoles []string) bool {
	if len(allowedRoles) == 0 {
		return true
	}
	userRoles := make(map[string]struct{}, len(user.Roles)+1)
	if r := strings.ToLower(strings.TrimSpace(user.Role)); r != "" {
		userRoles[r] = struct{}{}
	}
	for _, r := range user.Roles {
		if norm := strings.ToLower(strings.TrimSpace(r)); norm != "" {
			userRoles[norm] = struct{}{}
		}
	}
	for _, allowed := range allowedRoles {
		if _, ok := userRoles[strings.ToLower(strings.TrimSpace(allowed))]; ok {
			return true
		}
	}
	return false
}

// CanOperateAppInEnv 统一判定用户在指定应用与环境下能否执行目标操作（含项目组继承、封网、角色控版、晋升门禁）。
// 返回 (allowed, denyReason, err)；当 allowed == false 时 denyReason 恒为清晰可读的中文原因。
func CanOperateAppInEnv(
	ctx context.Context,
	members *ApplicationMemberService,
	perms middleware.PermissionChecker,
	user middleware.CurrentUser,
	app *model.Application,
	env *model.Environment,
	action string,
	opts ...EnvPermissionOptions,
) (bool, string, error) {
	var opt EnvPermissionOptions
	if len(opts) > 0 {
		opt = opts[0]
	}

	isAdmin := user.IsAdmin() || user.IsSystemActor()
	isOps := user.HasRole(model.RoleOps)

	// 1. 应用有效成员归属（含项目组继承，admin/ops 豁免）
	effectiveRole := ""
	if members != nil && app != nil && user.ID != "" {
		var err error
		effectiveRole, err = members.EffectiveRole(ctx, app.ID, user.ID)
		if err != nil {
			return false, "", err
		}
		if !isAdmin && !isOps && effectiveRole == "" {
			return false, "您不是该应用或其所属项目组成员，无权执行此操作", nil
		}
	}

	if env == nil {
		return false, "目标环境不存在", nil
	}
	if !env.IsActive {
		return false, "目标环境已停用: " + env.Name, nil
	}

	// 2. 环境封网（IsFrozen）：常规 deploy/edit_config/scale/restart/pod_exec 拦截并给出 freeze_reason；
	// rollback/unbind/delete_pod 与只读 pod_logs 放行；admin 带 force 可放行
	if env.IsFrozen && action != EnvActionRollback && action != EnvActionUnbind && action != EnvActionDeletePod && action != EnvActionPodLogs {
		if !isAdmin || !opt.Force {
			reason := strings.TrimSpace(env.FreezeReason)
			if reason == "" {
				reason = "环境已进入封网窗口"
			}
			return false, fmt.Sprintf("环境 %s 已封网，暂停此操作：%s", env.Name, reason), nil
		}
	}

	// 3. 环境可选角色控版（AllowedDeployRoles）：非空时除 admin 及只读 pod_logs 外，须与用户主角色或 RBAC 角色列表有交集
	if len(env.AllowedDeployRoles) > 0 && !isAdmin && action != EnvActionPodLogs {
		if !userMatchesAnyRole(user, env.AllowedDeployRoles) {
			return false, fmt.Sprintf("当前环境仅允许 [%s] 角色执行此操作", strings.Join(env.AllowedDeployRoles, ", ")), nil
		}
	}

	// 4. 晋升门禁（RequirePromotedArtifact）：开启时禁止直接发起非晋升 deploy
	if action == EnvActionDeploy && env.RequirePromotedArtifact && !opt.IsPromoted {
		return false, "当前环境已开启晋升门禁，请从前置环境成功记录发起晋升", nil
	}

	// 5. 动作级细粒度门禁（同时校验应用成员角色与 RBAC 路由权限点，消除按钮亮但提交 403）
	switch action {
	case EnvActionScale:
		if env.IsProduction {
			return false, "生产环境禁止停机休眠", nil
		}
		if !isAdmin && !isOps && !isNilPermChecker(perms) && user.ID != "" {
			okEdit, _ := hasPerm(ctx, perms, user.ID, model.PermApplicationsEdit)
			okDeploy, _ := hasPerm(ctx, perms, user.ID, model.PermDeploymentsCreate)
			if !okEdit || !okDeploy {
				return false, "停机休眠/恢复需要 applications:edit 与 deployments:create 权限", nil
			}
		}
	case EnvActionRestart:
		if !isAdmin && !isOps && !isNilPermChecker(perms) && user.ID != "" {
			okEdit, _ := hasPerm(ctx, perms, user.ID, model.PermApplicationsEdit)
			okDeploy, _ := hasPerm(ctx, perms, user.ID, model.PermDeploymentsCreate)
			if !okEdit || !okDeploy {
				return false, "滚动重启需要 applications:edit 与 deployments:create 权限", nil
			}
		}
	case EnvActionEditConfig:
		if !isAdmin && !isOps && members != nil && effectiveRole != model.AppMemberRoleOwner {
			return false, "仅应用负责人（owner）、运维或管理员可修改环境配置", nil
		}
		if !isAdmin && !isOps && !isNilPermChecker(perms) && user.ID != "" {
			okEdit, _ := hasPerm(ctx, perms, user.ID, model.PermApplicationsEdit)
			okDeploy, _ := hasPerm(ctx, perms, user.ID, model.PermDeploymentsCreate)
			if !okEdit || !okDeploy {
				return false, "修改环境运行配置/配置文件需要 applications:edit 与 deployments:create 权限", nil
			}
		}
	case EnvActionEditSecrets:
		if !isAdmin && !isOps && members != nil && effectiveRole != model.AppMemberRoleOwner {
			return false, "仅应用负责人（owner）、运维或管理员可管理业务加密密钥", nil
		}
		if !isAdmin && !isOps && !isNilPermChecker(perms) && user.ID != "" {
			okEdit, _ := hasPerm(ctx, perms, user.ID, model.PermApplicationsEdit)
			if !okEdit {
				return false, "管理业务加密密钥需要 applications:edit 权限", nil
			}
		}
	case EnvActionUnbind:
		if !isAdmin && !isOps && members != nil && effectiveRole != model.AppMemberRoleOwner {
			return false, "仅应用负责人（owner）、运维或管理员可解绑环境", nil
		}
		if !isAdmin && !isOps && !isNilPermChecker(perms) && user.ID != "" {
			okEdit, _ := hasPerm(ctx, perms, user.ID, model.PermApplicationsEdit)
			if !okEdit {
				return false, "解绑环境需要 applications:edit 权限", nil
			}
		}
	case EnvActionDeploy:
		if env.IsProduction && !isAdmin && !isOps {
			if user.HasRole(model.RoleDeveloper) || user.HasRole(model.RoleQA) {
				if !env.RequireApproval {
					return false, "生产环境部署需要运维或管理员权限（或由管理员为环境开启审批流后发起）", nil
				}
			} else {
				if isNilPermChecker(perms) {
					return false, "生产环境部署需要运维或管理员权限（或由管理员为环境开启审批流后发起）", nil
				}
				ok, err := hasPerm(ctx, perms, user.ID, model.PermDeploymentsCreate)
				if err != nil || !ok {
					return false, "生产环境部署需要运维或管理员权限（或由管理员为环境开启审批流后发起）", nil
				}
				if !env.RequireApproval {
					return false, "生产环境部署需为环境开启审批流后，方可由自定义角色发起申请", nil
				}
			}
		}
	case EnvActionRollback:
		if env.IsProduction && !isAdmin && !isOps {
			if user.HasRole(model.RoleDeveloper) || user.HasRole(model.RoleQA) {
				if !env.RollbackRequireApproval {
					return false, "生产环境回滚需要运维或管理员权限（或由管理员为环境开启回滚审批后发起申请）", nil
				}
			} else {
				if isNilPermChecker(perms) {
					return false, "生产环境回滚需要运维或管理员权限（或由管理员为环境开启回滚审批后发起申请）", nil
				}
				ok, err := hasPerm(ctx, perms, user.ID, model.PermDeploymentsRollback)
				if err != nil || !ok {
					return false, "生产环境回滚需要运维或管理员权限（或由管理员为环境开启回滚审批后发起申请）", nil
				}
				if !env.RollbackRequireApproval {
					return false, "生产环境回滚需为环境开启回滚审批后，方可由自定义角色发起申请", nil
				}
			}
		}
	case EnvActionDeletePod:
		if env.IsProduction && !isAdmin && !isOps {
			hasExec, err := hasPerm(ctx, perms, user.ID, model.PermPodsExec)
			if err != nil || !hasExec {
				return false, "生产环境重建 Pod 需要运维/管理员或 pods:exec 权限", nil
			}
		}
	case EnvActionPodLogs:
		if env.IsHost() {
			return false, "Docker 主机环境不支持 Pod 日志", nil
		}
		if !isAdmin && !isOps {
			if env.IsProduction {
				hasLogs, err := hasPerm(ctx, perms, user.ID, model.PermPodsLogs)
				if err != nil || !hasLogs {
					return false, "生产环境 Pod 日志需要 pods:logs 权限", nil
				}
			} else if !user.HasRole(model.RoleDeveloper) && !user.HasRole(model.RoleQA) && !isNilPermChecker(perms) {
				hasLogs, _ := hasPerm(ctx, perms, user.ID, model.PermPodsLogs)
				hasPodsView, _ := hasPerm(ctx, perms, user.ID, "pods:view")
				hasAppView, _ := hasPerm(ctx, perms, user.ID, model.PermApplicationsView)
				if !hasLogs && !hasPodsView && !hasAppView {
					return false, "查看 Pod 日志需要 pods:logs 或 applications:view 权限", nil
				}
			}
		}
	case EnvActionPodExec:
		if env.IsHost() {
			return false, "Docker 主机环境不支持 Pod 终端", nil
		}
		if env.IsProduction && !env.AllowPodExec {
			return false, "生产环境未开启 Pod 终端（allow_pod_exec=false）", nil
		}
		if !isAdmin && !isOps {
			hasExec, err := hasPerm(ctx, perms, user.ID, model.PermPodsExec)
			if err != nil || !hasExec {
				return false, "进入 Pod 终端需要运维/管理员或 pods:exec 权限", nil
			}
		}
	}
	return true, "", nil
}

// EnforceAppEnvPermission 校验操作权限，拒绝时返回 errx.Forbidden（封网返回 409 Conflict 保持向后兼容）。
func EnforceAppEnvPermission(
	ctx context.Context,
	members *ApplicationMemberService,
	perms middleware.PermissionChecker,
	user middleware.CurrentUser,
	app *model.Application,
	env *model.Environment,
	action string,
	opts ...EnvPermissionOptions,
) error {
	allowed, reason, err := CanOperateAppInEnv(ctx, members, perms, user, app, env, action, opts...)
	if err != nil {
		return err
	}
	if allowed {
		return nil
	}
	if env != nil && env.IsFrozen && strings.Contains(reason, "已封网") {
		return errx.Conflict(reason).WithDetail(map[string]any{
			"is_frozen":     true,
			"freeze_reason": env.FreezeReason,
		})
	}
	return errx.Forbidden(reason)
}

// CheckDriftEnvPermission 解析漂移条目对应的平台应用与环境，并执行环境操作权限校验（含封网、角色控版与 owner/ops/admin 门禁）。
func (s *ApplicationService) CheckDriftEnvPermission(ctx context.Context, envName, argoAppName string, user middleware.CurrentUser, action string) error {
	envName = strings.TrimSpace(envName)
	argoAppName = strings.TrimSpace(argoAppName)
	if envName == "" || argoAppName == "" {
		return errx.Validation("environment 与 application 必填")
	}
	if s.envs == nil {
		return errx.ServiceUnavailable("环境仓储未装配")
	}
	env, err := s.envs.FindByName(ctx, envName)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return errx.NotFound("目标环境不存在")
		}
		return err
	}
	if env == nil {
		return errx.NotFound("目标环境不存在")
	}
	app, err := s.resolveDriftBackfillApp(ctx, env, argoAppName)
	if err != nil {
		return err
	}
	if app == nil {
		return errx.Conflict("该漂移应用不是平台纳管或已毕业的 GitOps 应用，无法通过平台配置免管字段")
	}
	return EnforceAppEnvPermission(ctx, s.memberGate, s.perms, user, app, env, action)
}

// EvaluateAppEnvPermissions 计算应用在指定环境下的完整操作权限矩阵（供 GET /applications/:id/permissions 返回）。
func EvaluateAppEnvPermissions(
	ctx context.Context,
	members *ApplicationMemberService,
	perms middleware.PermissionChecker,
	user middleware.CurrentUser,
	app *model.Application,
	env *model.Environment,
) (*AppEnvPermissionMatrix, error) {
	effectiveRole := ""
	if user.IsAdmin() {
		effectiveRole = model.AppMemberRoleOwner
	} else if members != nil && app != nil && user.ID != "" {
		r, err := members.EffectiveRole(ctx, app.ID, user.ID)
		if err != nil {
			return nil, err
		}
		effectiveRole = r
	}
	if effectiveRole == "" && user.HasRole(model.RoleOps) {
		effectiveRole = model.AppMemberRoleOwner
	}

	m := &AppEnvPermissionMatrix{EffectiveRole: effectiveRole}
	if env != nil {
		m.IsFrozen = env.IsFrozen
		if env.IsFrozen {
			m.FreezeReason = strings.TrimSpace(env.FreezeReason)
		}
	}

	var err error
	if m.CanDeploy, m.DeployReason, err = CanOperateAppInEnv(ctx, members, perms, user, app, env, EnvActionDeploy); err != nil {
		return nil, err
	}
	if m.CanEditConfig, m.EditConfigReason, err = CanOperateAppInEnv(ctx, members, perms, user, app, env, EnvActionEditConfig); err != nil {
		return nil, err
	}
	if m.CanEditSecrets, m.EditSecretsReason, err = CanOperateAppInEnv(ctx, members, perms, user, app, env, EnvActionEditSecrets); err != nil {
		return nil, err
	}
	if m.CanRestart, m.RestartReason, err = CanOperateAppInEnv(ctx, members, perms, user, app, env, EnvActionRestart); err != nil {
		return nil, err
	}
	if m.CanScale, m.ScaleReason, err = CanOperateAppInEnv(ctx, members, perms, user, app, env, EnvActionScale); err != nil {
		return nil, err
	}
	if m.CanRollback, m.RollbackReason, err = CanOperateAppInEnv(ctx, members, perms, user, app, env, EnvActionRollback); err != nil {
		return nil, err
	}
	if m.CanUnbind, m.UnbindReason, err = CanOperateAppInEnv(ctx, members, perms, user, app, env, EnvActionUnbind); err != nil {
		return nil, err
	}
	if m.CanDeletePod, m.DeletePodReason, err = CanOperateAppInEnv(ctx, members, perms, user, app, env, EnvActionDeletePod); err != nil {
		return nil, err
	}
	if m.CanPodLogs, m.PodLogsReason, err = CanOperateAppInEnv(ctx, members, perms, user, app, env, EnvActionPodLogs); err != nil {
		return nil, err
	}
	if m.CanPodExec, m.PodExecReason, err = CanOperateAppInEnv(ctx, members, perms, user, app, env, EnvActionPodExec); err != nil {
		return nil, err
	}
	return m, nil
}
