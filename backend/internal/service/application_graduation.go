package service

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// Graduate 接管应用毕业（归属转移）：绑定六元组迁 GitOps（保留既有 ArgoCD 应用名）、
// 清 takeover，此后全部行为与普通应用一致且不可逆。
// 前置校验镜像仓库配置（毕业后 Tag 列表与构建走普通分支，缺配置会在毕业瞬间失去可用性）。
// 手动入口经 handler 归属判定（owner/admin）；部署成功自动毕业经 finish 钩子调用本方法。
func (s *ApplicationService) Graduate(ctx context.Context, id string) (*model.Application, error) {
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	if app.Takeover == nil {
		return nil, errx.Conflict("应用未处于接管登记状态")
	}
	if app.Takeover.Status != model.TakeoverBindingStatusRegistered {
		return nil, errx.Conflict("接管绑定已回滚，无需毕业")
	}
	if app.GitOps != nil {
		return nil, errx.Conflict("应用已初始化 GitOps 绑定，无法重复毕业")
	}
	if s.takeovers == nil {
		return nil, errx.ServiceUnavailable("毕业功能未装配，请稍后重试")
	}
	if app.RegistryType == "" || app.RegistryCredentialID == "" {
		return nil, errx.Validation("毕业前置校验失败:请先在应用中配置镜像仓库类型与凭证（毕业后镜像 Tag 列表与构建依赖该配置）")
	}
	// Harbor/SWR 地址由「凭证地址 + 项目」派生，与编辑保存同一规则
	if err := s.applyRegistryProject(ctx, app); err != nil {
		return nil, errx.Validation("毕业前置校验失败:" + err.Error())
	}
	if err := model.ValidateRegistryConfig(app.RegistryType, app.RegistryURL); err != nil {
		return nil, errx.Validation("毕业前置校验失败:" + err.Error())
	}
	if err := s.validateCredentialLink(ctx, app.RegistryCredentialID, app.RegistryType); err != nil {
		return nil, errx.Validation("毕业前置校验失败:" + err.Error())
	}
	b := app.Takeover
	gitops := model.GitOpsBinding{
		EnvironmentID:     b.EnvironmentID,
		Namespace:         b.Namespace,
		RepoURL:           b.RepoURL,
		Revision:          b.Revision,
		ChartPath:         b.ChartPath,
		ValuesPath:        b.ValuesPath,
		ArgoCDApplication: b.ArgoCDApplication,
	}
	graduated, err := s.takeovers.GraduateRegistration(ctx, app.ID, gitops, app.RegistryURL)
	if err != nil {
		return nil, err
	}
	if graduated {
		s.publishGraduatedEvent(ctx, app, gitops)
	}
	// 并发/重复触发经仓储行锁幂等收敛（graduated=false），统一返回毕业后状态
	return s.apps.FindByID(ctx, id)
}

// publishGraduatedEvent 毕业审计留痕（R27 事件总线）；发布失败仅记日志不影响毕业
func (s *ApplicationService) publishGraduatedEvent(ctx context.Context, app *model.Application, gitops model.GitOpsBinding) {
	if s.events == nil {
		return
	}
	payload := model.JSONValue{
		"application_id":     app.ID,
		"application_name":   app.Name,
		"environment_id":     gitops.EnvironmentID,
		"namespace":          gitops.Namespace,
		"argocd_application": gitops.ArgoCDApplication,
		"graduated_at":       time.Now().Format(time.RFC3339),
	}
	if err := s.events.Publish(ctx, model.TopicTakeoverGraduated, model.AggregateTakeover, app.ID, payload); err != nil {
		logger.L.Warn("毕业事件发布失败", zap.String("application", app.ID), zap.Error(err))
	}
}
