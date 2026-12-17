package service

import (
	"context"
	"errors"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
)

// Graduate 手动毕业入口。unbindOnly 仅对跨环境毕业生效：true=解除离开（只清 takeover，
// 不登记本环境绑定，旧行为）；false（默认）=转正保留（登记本环境绑定行，dev 不消失）。
func (s *ApplicationService) Graduate(ctx context.Context, id string, unbindOnly bool) (*model.Application, error) {
	app, err := s.apps.FindByID(ctx, id)
	if errors.Is(err, model.ErrApplicationNotFound) {
		return nil, errx.NotFound("应用不存在")
	}
	if err != nil {
		return nil, err
	}
	if app.Takeover == nil || app.Takeover.Status != model.TakeoverBindingStatusRegistered {
		// 「解除离开」为幂等操作：takeover 已清且主绑定仍在时，重复提交视为已毕业（网络重试/双击安全）；
		// 对从未接管的应用而言解除离开本身也是无操作，同样返回当前状态而非冲突
		if unbindOnly && app.Takeover == nil && app.GitOps != nil {
			return app, nil
		}
		return nil, errx.Conflict("应用未处于接管登记状态")
	}
	// 显式 unbind_only=true 要求跨环境（已存在毕业绑定）：首次毕业无既有绑定时
	// 解除离开语义无意义（会导致既无 takeover 也无 gitops，毕业等于空转），
	// 显式拒绝比静默忽略更不易误用（前端永远不会这么传，接口层锁死语义）
	if unbindOnly && app.GitOps == nil {
		return nil, errx.Conflict("首次毕业不能选择「解除离开」，请用转正保留；" +
			"解除离开仅适用于已有其他毕业绑定的跨环境场景")
	}
	if _, err := s.graduate(ctx, app, nil, unbindOnly); err != nil {
		return nil, err
	}
	return s.apps.FindByID(ctx, id)
}

func (s *ApplicationService) GraduateDeployment(ctx context.Context, record *model.DeploymentRecord) (bool, error) {
	if record.Status != model.DeploymentStatusSuccess || record.RollbackFrom != nil || record.StartedAt == nil ||
		record.AppliedAt == nil || record.Target == nil || record.Target.ArgoUID == "" {
		return false, nil
	}
	app, err := s.apps.FindByID(ctx, record.ApplicationID)
	if errors.Is(err, model.ErrApplicationNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	b := app.Takeover
	if b == nil || b.Status != model.TakeoverBindingStatusRegistered || b.EnvironmentID != record.EnvironmentID {
		return false, nil
	}
	if err := s.apps.MarkGraduationAttempt(ctx, app.ID); err != nil {
		return false, err
	}
	if s.envs == nil || s.argo == nil {
		return false, errx.ServiceUnavailable("自动毕业回查服务未装配")
	}
	env, err := s.envs.FindByID(ctx, record.EnvironmentID)
	if errors.Is(err, model.ErrEnvironmentNotFound) {
		return false, errx.Conflict("原发布环境已删除，不能自动毕业")
	}
	if err != nil {
		return false, err
	}
	candidate := *record
	candidate.Application, candidate.Environment = app, env
	// 与其他部署目标消费方同口径：先 scope 再解析（跨环境毕业环境在绑定表有独立行，
	// 不 scope 会让 deploymentTargetForRecord 读到主绑定环境的部署源）
	if err := s.ScopeAppToEnv(ctx, app, record.EnvironmentID); err != nil {
		return false, err
	}
	target, err := deploymentTargetForRecord(&candidate, app, env)
	if err != nil {
		return false, err
	}
	live, source, err := readDeploymentApplication(ctx, s.argo(env), &candidate, target)
	if err != nil {
		return false, err
	}
	paramTag := helmSourceParameter(source, "image.tag")
	paramMismatch := paramTag != candidate.ImageTag
	if target.ValuesPath != "" {
		// S5 纯 GitOps：已清除 image.tag 参数（""）或旧版同 tag 均视为合法，后续由 observedDeploymentStatus 核验集群实际镜像
		paramMismatch = paramTag != "" && paramTag != candidate.ImageTag
	}
	if !liveHasAutomatedSync(live) || takeoverArgoOperationActive(live) || paramMismatch {
		return false, errx.Conflict("原发布未保持平台管理形态或仍有操作在途，暂不毕业")
	}
	status, err := observedDeploymentStatus(ctx, &candidate, live, source)
	if err != nil {
		return false, err
	}
	if status != model.DeploymentStatusSuccess {
		return false, errx.Conflict("当前 ArgoCD 状态不能确认原发布成功，暂不毕业")
	}
	// 自动毕业恒为转正保留：登记本环境绑定行，绝不静默丢环境
	return s.graduate(ctx, app, &candidate, false)
}

func (s *ApplicationService) graduate(ctx context.Context, app *model.Application, proof *model.DeploymentRecord, unbindOnly bool) (bool, error) {
	if s.takeovers == nil {
		return false, errx.ServiceUnavailable("毕业功能未装配，请稍后重试")
	}
	// 镜像仓库/凭证按接管绑定环境的构建配置解析（回退应用级初始值）：
	// 毕业后构建与部署都落在该环境配置的仓库上
	envID := ""
	if app.Takeover != nil {
		envID = app.Takeover.EnvironmentID
	}
	cfg, err := s.effectiveBuildConfig(ctx, app, envID)
	if err != nil {
		return false, err
	}
	if cfg.RegistryType == "" || cfg.RegistryCredentialID == "" || s.creds == nil {
		return false, errx.Validation("毕业前置校验失败：请先为该环境配置镜像仓库类型与凭证")
	}
	updated := *app
	updated.RegistryType = cfg.RegistryType
	updated.RegistryURL = cfg.RegistryURL
	updated.RegistryProject = cfg.RegistryProject
	updated.RegistryCredentialID = cfg.RegistryCredentialID
	if err := s.applyRegistryProject(ctx, &updated); err != nil {
		return false, err
	}
	if err := model.ValidateRegistryConfig(updated.RegistryType, updated.RegistryURL); err != nil {
		return false, errx.Validation("毕业前置校验失败：" + err.Error())
	}
	if err := s.validateCredentialLink(ctx, updated.RegistryCredentialID, updated.RegistryType); err != nil {
		return false, err
	}
	if err := s.validateGraduationImageRepository(ctx, app, &updated); err != nil {
		return false, err
	}
	// B3 毕业四字段一并落库：GraduateRegistration 需看到 updated 的 RegistryType/Project/CredentialID
	// 才能在校验后一并写回；传 app 会导致四个字段为空/旧值
	return s.takeovers.GraduateRegistration(ctx, &updated, updated.RegistryURL, proof, s.events, unbindOnly)
}

// platformImageRepository 平台构建产物的推送仓库（不含 tag），与 Native 构建
// spec 同源推导：host 取 registry_url，project 显式配置优先、为空从 URL 路径段
// 推导，应用名经 imageReference 清洗
func platformImageRepository(app *model.Application) string {
	project := strings.TrimSpace(app.RegistryProject)
	if project == "" {
		project = registryURLProject(app.RegistryURL)
	}
	ref := imageReference(registryURLHost(app.RegistryURL), project, app, "tag")
	return strings.TrimSuffix(ref, ":tag")
}

// validateGraduationImageRepository 毕业门禁：values 部署镜像仓库必须与平台
// 构建推送仓库一致。毕业后 takeover 清空，标签列表与后续构建都按平台规则定位
// 仓库；两者不一致时毕业即把应用指向错误仓库（标签列表取错、部署沿用旧镜像）
func (s *ApplicationService) validateGraduationImageRepository(ctx context.Context, app, updated *model.Application) error {
	repo, err := s.ValuesImageRepository(ctx, app.ID)
	if err != nil {
		return err
	}
	want := platformImageRepository(updated)
	if !sameImageRepository(repo, want) {
		return errx.Conflict("毕业前置校验失败：部署配置镜像仓库 " + repo + " 与平台构建推送仓库 " + want +
			" 不一致；请先在部署配置把主容器镜像仓库改为 " + want + " 并完成一次成功发布，再毕业")
	}
	return nil
}
