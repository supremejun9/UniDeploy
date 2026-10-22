package executors

import (
	"context"
	"fmt"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// pipelineOperator DAG 部署节点的系统操作人身份：admin 角色越过生产环境
// 角色限制，审批流仍按环境配置独立生效（CreateDeployment 内部落部署记录）
var pipelineOperator = middleware.CurrentUser{Username: "pipeline", Role: model.RoleAdmin}

// ArgoCDDeployExecutor 部署节点：消费上游产出的 Variables["IMAGE_REF"]，
// 复用 DeploymentService.CreateDeployment 全链路（落部署记录、app+env 互斥、
// EnsureApplicationSafe 干跑校验与 upsert、事件与通知）。
// 部署创建成功即节点成功；ArgoCD sync 的后续状态由既有部署轮询/事件链路跟踪，
// 生产环境审批阻塞也不会挂住流水线。config: app_name、env_name（必填）
type ArgoCDDeployExecutor struct {
	deploys *service.DeploymentService
	apps    *repository.ApplicationRepository
	envs    *repository.EnvironmentRepository
}

// 编译期接口满足性检查
var _ pipeline.TaskExecutor = (*ArgoCDDeployExecutor)(nil)

func NewArgoCDDeployExecutor(
	deploys *service.DeploymentService,
	apps *repository.ApplicationRepository,
	envs *repository.EnvironmentRepository,
) *ArgoCDDeployExecutor {
	return &ArgoCDDeployExecutor{deploys: deploys, apps: apps, envs: envs}
}

func (e *ArgoCDDeployExecutor) Type() string { return "argocd_deploy" }

func (e *ArgoCDDeployExecutor) Execute(ctx context.Context, tc *pipeline.TaskContext) error {
	appName, err := requireConfig(tc.Node.Config, "app_name")
	if err != nil {
		return err
	}
	envName, err := requireConfig(tc.Node.Config, "env_name")
	if err != nil {
		return err
	}
	imageRef := tc.Variables["IMAGE_REF"]
	if imageRef == "" {
		return fmt.Errorf("上游未提供 IMAGE_REF（前置构建节点未产出或变量名不符），无法部署")
	}
	tag, err := imageTagOf(imageRef)
	if err != nil {
		return err
	}

	app, err := e.apps.FindByName(ctx, appName)
	if err != nil {
		return fmt.Errorf("目标应用不存在: %s", appName)
	}
	env, err := e.envs.FindByName(ctx, envName)
	if err != nil {
		return fmt.Errorf("目标环境不存在: %s", envName)
	}

	record, err := e.deploys.CreateDeployment(ctx, service.CreateDeploymentInput{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		ImageTag:      tag,
		Description:   fmt.Sprintf("DAG 流水线节点 %q 自动部署（run %s）", tc.Node.NodeName, tc.RunID),
	}, pipelineOperator)
	if err != nil {
		return fmt.Errorf("创建部署失败: %w", err)
	}
	tc.SetExternalRef(record.ID)
	tc.WriteLog(fmt.Sprintf("部署记录 %s 已创建（应用 %s / 环境 %s / 镜像 %s，状态 %s）",
		record.ID, appName, envName, imageRef, record.Status))
	return nil
}
