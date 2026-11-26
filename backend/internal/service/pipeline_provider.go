package service

import (
	"context"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/safego"
)

// TriggerResult 触发构建的结果：BuildID 为引擎侧数字构建号（Jenkins 语义，
// 无法立即解析时为 0，由 GetLastBuild 兜底）；ExternalRef 为引擎侧外部引用
// （native 存 namespace/job-name，jenkins 为空串），PipelineService 据此回填
// pipeline_runs 的 jenkins_build_id / external_ref 两列
type TriggerResult struct {
	BuildID     int
	ExternalRef string
	ImageRef    string
	// DockerfileSnapshot 平台托管 Dockerfile 的构建快照（JSON：来源/模板 ID+版本/
	// 参数/内容 hash），native template/inline 模式非空；执行器落节点 outputs 留痕
	DockerfileSnapshot string
}

// PipelineProvider 构建引擎抽象：PipelineService 只面向该接口编程，
// Jenkins / GitLab CI / Tekton 等引擎以适配器形式注入，互不感知。
// 约定：
//   - TriggerBuild 返回引擎侧构建标识（见 TriggerResult）
//   - GetBuildStatus/GetBuildLogs/GetBuildLog 的 job 参数为引擎侧定位符：
//     Jenkins 传 Job 名，native 传 external_ref
//   - GetBuildStatus 返回标准状态：BuildStatusQueued / Running / Success / Failure / Aborted
//   - GetBuildLogs 按 since 字节偏移增量返回新增日志行与下一次偏移
type PipelineProvider interface {
	// ProviderName 引擎标识（日志与审计留痕）
	ProviderName() string
	// Configured 引擎连接配置是否就绪；未就绪时触发构建应被拒绝
	Configured() bool
	// TriggerBuild 触发一次参数化构建，返回引擎侧构建标识。
	// pipeline 携带引擎选型与配置（native 引擎经此读取应用/凭证等关联数据），
	// runID 为本地运行记录 ID（native 引擎据此派生 Job 名与资源标签）；
	// sourceArchiveURL 非空时走上游工作区模式（DAG git_clone 产出的压缩包
	// 预签名下载 URL），空串保持原生 git 克隆行为
	TriggerBuild(ctx context.Context, pipeline *model.Pipeline, runID string, params map[string]string, sourceArchiveURL string) (*TriggerResult, error)
	// GetBuildStatus 查询构建状态（标准状态常量）
	GetBuildStatus(ctx context.Context, job string, buildID int) (string, error)
	// GetBuildLogs 增量拉取构建日志：返回新增行与下一次偏移
	GetBuildLogs(ctx context.Context, job string, buildID int, since int) ([]string, int, error)
	// GetBuildLog 拉取构建完整日志（终态快照用）
	GetBuildLog(ctx context.Context, job string, buildID int) (string, error)
	// GetLastBuild 返回 Job 最近一次构建号与时间戳（秒）；无构建时构建号为 0
	GetLastBuild(ctx context.Context, job string) (int, int64, error)
}

// 标准构建状态（Provider 实现须归一化到该集合）
const (
	BuildStatusQueued  = "QUEUED"
	BuildStatusRunning = "RUNNING"
	BuildStatusSuccess = "SUCCESS"
	BuildStatusFailure = "FAILURE"
	BuildStatusAborted = "ABORTED"
)

// NormalizeCIStatus CI 状态单一映射表（R10）：Provider 标准大写状态（QUEUED/RUNNING/
// SUCCESS/FAILURE/ABORTED）与回调渠道的小写平台状态（pending/running/success/failed/aborted）
// 大小写不敏感地统一映射为平台运行记录状态；未知/空值返回空串，由调用方决定兜底语义
func NormalizeCIStatus(status string) string {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case BuildStatusQueued, strings.ToUpper(model.PipelineRunStatusPending):
		return model.PipelineRunStatusPending
	case BuildStatusRunning, strings.ToUpper(model.PipelineRunStatusRunning):
		return model.PipelineRunStatusRunning
	case BuildStatusSuccess, strings.ToUpper(model.PipelineRunStatusSuccess):
		return model.PipelineRunStatusSuccess
	case BuildStatusAborted, strings.ToUpper(model.PipelineRunStatusAborted):
		return model.PipelineRunStatusAborted
	case BuildStatusFailure, strings.ToUpper(model.PipelineRunStatusFailed):
		return model.PipelineRunStatusFailed
	default:
		return ""
	}
}

// JenkinsProvider 将 Jenkins REST 客户端适配为 PipelineProvider。
// 后续接入 GitLab CI / Tekton 时按同样方式实现 PipelineProvider 即可注入。
type JenkinsProvider struct {
	client *jenkins.Client
	// onBuildResolved 构建号后台解析完成回调（批次 3.3）：main 装配为
	// PipelineService.BackfillBuildID；nil = 不回填（仅轮询 GetLastBuild 兜底）
	onBuildResolved func(runID string, buildID int)
}

// 编译期接口满足性检查
var _ PipelineProvider = (*JenkinsProvider)(nil)

func NewJenkinsProvider(client *jenkins.Client) *JenkinsProvider {
	return &JenkinsProvider{client: client}
}

func (p *JenkinsProvider) ProviderName() string {
	return "jenkins"
}

func (p *JenkinsProvider) Configured() bool {
	return p.client != nil && p.client.Configured()
}

// SetBuildResolver 装配构建号异步回填回调（main 装配为 PipelineService.BackfillBuildID）
func (p *JenkinsProvider) SetBuildResolver(fn func(runID string, buildID int)) {
	p.onBuildResolved = fn
}

func (p *JenkinsProvider) TriggerBuild(ctx context.Context, pipeline *model.Pipeline, runID string, params map[string]string, sourceArchiveURL string) (*TriggerResult, error) {
	// 快返回（批次 3.3）：SubmitBuild 拿到 queue URL 即认为提交成功，立即返回 pending run，
	// 构建号由后台解析或轮询 GetLastBuild 兜底回填，触发接口不再阻塞在 queue→executable
	queueURL, err := p.client.SubmitBuild(ctx, pipeline.JenkinsJob, params)
	if err != nil {
		return nil, err
	}
	if queueURL != "" {
		// 后台只对该 queue URL 解析构建号（不得重新 BuildJob——会二次触发构建）；
		// 独立 ctx：请求返回后仍需解析，请求取消不影响后台
		safego.Go("pipeline.jenkins.resolveQueue", func() {
			resolveCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			buildID, err := p.client.ResolveQueue(resolveCtx, queueURL)
			if err != nil || buildID <= 0 {
				// 解析失败/超时：交由轮询 GetLastBuild 兜底
				return
			}
			if p.onBuildResolved != nil {
				p.onBuildResolved(runID, buildID)
			}
		})
	}
	return &TriggerResult{BuildID: 0}, nil
}

func (p *JenkinsProvider) GetBuildStatus(ctx context.Context, job string, buildID int) (string, error) {
	return p.client.GetBuildStatus(ctx, job, buildID)
}

func (p *JenkinsProvider) GetBuildLogs(ctx context.Context, job string, buildID int, since int) ([]string, int, error) {
	return p.client.GetBuildConsoleOutput(ctx, job, buildID, since)
}

func (p *JenkinsProvider) GetBuildLog(ctx context.Context, job string, buildID int) (string, error) {
	return p.client.GetBuildLog(ctx, job, buildID)
}

func (p *JenkinsProvider) GetLastBuild(ctx context.Context, job string) (int, int64, error) {
	return p.client.GetLastBuild(ctx, job)
}
