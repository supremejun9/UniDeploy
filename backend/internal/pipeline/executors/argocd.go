package executors

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// pipelineOperator DAG 部署节点的系统操作人身份：admin 角色仅为满足服务层
// 鉴权（非生产环境），不意味着越过生产限制——生产环境由执行器以
// productionDeployGate 强制要求开启部署审批，经审批人放行后才会执行
var pipelineOperator = middleware.CurrentUser{Username: "pipeline", Role: model.RoleAdmin}

const (
	defaultArgoCDWaitTimeoutHours = 24 // 等待部署终态默认上限（小时）
	// argoCDDeployPollInterval 部署记录轮询间隔（测试注入短间隔覆盖）
	argoCDDeployPollInterval = 5 * time.Second
)

// ArgoCDDeployExecutor 部署节点：消费上游产出的 Variables["IMAGE_REF"]，
// 复用 DeploymentService.CreateDeployment 全链路（落部署记录、app+env 互斥、
// EnsureApplicationSafe 干跑校验与 upsert、事件与通知）。
// 提交成功后轮询部署记录直至终态（wait_timeout_hours=0 时不等待，保持旧行为）：
// success → 节点 success；failed/rejected/rollback → 节点 failed。
// config: app_name、env_name（必填）、wait_timeout_hours（可选，字符串，默认 24）
type ArgoCDDeployExecutor struct {
	deploys *service.DeploymentService
	apps    *repository.ApplicationRepository
	envs    *repository.EnvironmentRepository
	// PollInterval 部署记录轮询节奏（默认 argoCDDeployPollInterval；测试注入短间隔）
	PollInterval time.Duration
	// queryRecord 部署记录查询钩子（默认走 DeploymentService.FindDeploymentRecord；测试注入 fake）
	queryRecord func(ctx context.Context, id string) (*model.DeploymentRecord, error)
}

// 编译期接口满足性检查
var _ pipeline.TaskExecutor = (*ArgoCDDeployExecutor)(nil)

func NewArgoCDDeployExecutor(
	deploys *service.DeploymentService,
	apps *repository.ApplicationRepository,
	envs *repository.EnvironmentRepository,
) *ArgoCDDeployExecutor {
	e := &ArgoCDDeployExecutor{deploys: deploys, apps: apps, envs: envs, PollInterval: argoCDDeployPollInterval}
	e.queryRecord = deploys.FindDeploymentRecord
	return e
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
	// 等待终态时长（小时）：默认 24；"0" 表示不等待，提交成功即节点成功（旧行为）
	waitHours := defaultArgoCDWaitTimeoutHours
	if raw := configStr(tc.Node.Config, "wait_timeout_hours"); raw != "" {
		n, convErr := strconv.Atoi(raw)
		if convErr != nil || n < 0 {
			return fmt.Errorf("wait_timeout_hours 非法（非负整数小时）: %q", raw)
		}
		waitHours = n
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
	if err := productionDeployGate(env); err != nil {
		return err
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
	tc.ReportOutput("DEPLOYMENT_ID", record.ID)
	if waitHours == 0 {
		return nil
	}
	return e.waitForTerminal(ctx, tc, record.ID, waitHours)
}

// productionDeployGate 流水线生产部署门禁：流水线以系统 admin 身份提交，
// 服务层 authorize 对 admin 直接放行，任何能触发运行的人都可借此直达生产；
// 因此生产环境必须开启部署审批（CreateDeployment 对所有角色落 pending_approval），
// 否则节点失败且不创建部署记录
func productionDeployGate(env *model.Environment) error {
	if env.IsProduction && !env.RequireApproval {
		return fmt.Errorf("生产环境 %s 需开启部署审批后流水线才能部署（流水线以系统身份提交，必须经审批人放行）", env.Name)
	}
	return nil
}

// waitForTerminal 轮询部署记录直至终态：success → 节点成功；
// failed/rejected/rollback → 节点报错（含部署状态与语义原因）；等待超时报错。
// 查询连续失败超阈值判死（防平台侧故障节点无限悬挂），
// pending_approval 等中间态仅在状态变化时写一次日志（避免刷屏）
func (e *ArgoCDDeployExecutor) waitForTerminal(ctx context.Context, tc *pipeline.TaskContext, recordID string, waitHours int) error {
	deadline := time.Now().Add(time.Duration(waitHours) * time.Hour)
	tc.WriteLog(fmt.Sprintf("等待部署终态（最长 %d 小时，轮询间隔 %s）", waitHours, e.poll()))

	poll := e.poll()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	lastStatus := ""
	guard := &jobPollGuard{target: recordID}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等待部署终态超时（%d 小时），部署记录 %s 仍未收敛（当前状态 %s），请到部署页确认", waitHours, recordID, lastStatus)
		}
		record, err := e.queryRecord(ctx, recordID)
		if err != nil {
			if ferr := guard.onErr(err); ferr != nil {
				return fmt.Errorf("轮询部署记录失败: %w", ferr)
			}
			continue
		}
		guard.ok()
		if record.Status != lastStatus {
			switch record.Status {
			case model.DeploymentStatusPendingApproval:
				tc.WriteLog("部署等待审批中…")
			case model.DeploymentStatusApproved:
				tc.WriteLog("部署审批已通过，等待执行")
			case model.DeploymentStatusPending, model.DeploymentStatusRunning:
				tc.WriteLog("部署执行中…")
			}
			lastStatus = record.Status
		}
		if !model.IsTerminalDeploymentStatus(record.Status) {
			continue
		}
		if record.Status == model.DeploymentStatusSuccess {
			tc.WriteLog("部署完成")
			tc.ReportOutput("DEPLOYMENT_ID", record.ID)
			return nil
		}
		return fmt.Errorf("部署 %s 以状态 %s 结束（%s）", recordID, record.Status, deploymentTerminalSummary(record.Status))
	}
}

// poll 轮询节奏兜底：未设置或非法时回落默认值
func (e *ArgoCDDeployExecutor) poll() time.Duration {
	if e.PollInterval > 0 {
		return e.PollInterval
	}
	return argoCDDeployPollInterval
}

// deploymentTerminalSummary 非成功终态的语义说明（部署记录不落失败原因文本，
// 按状态给出固定说明，详情到部署页/日志排查）
func deploymentTerminalSummary(status string) string {
	switch status {
	case model.DeploymentStatusFailed:
		return "部署失败，详情见部署记录与节点日志"
	case model.DeploymentStatusRejected:
		return "部署审批被拒绝（含审批超时收敛）"
	case model.DeploymentStatusRollback:
		return "部署已被后续回滚撤销"
	default:
		return "非成功终态"
	}
}
