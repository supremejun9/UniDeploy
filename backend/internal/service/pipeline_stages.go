package service

import (
	"context"
	"errors"
	"regexp"

	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
)

// Optional capability: other CI providers can keep implementing PipelineProvider.
type stageProvider interface {
	GetBuildStages(context.Context, string, int) ([]jenkins.Stage, error)
	GetStageLog(context.Context, string, int, string) (*jenkins.StageLog, error)
}

func (p *JenkinsProvider) GetBuildStages(ctx context.Context, job string, build int) ([]jenkins.Stage, error) {
	return p.client.GetBuildStages(ctx, job, build)
}
func (p *JenkinsProvider) GetStageLog(ctx context.Context, job string, build int, stage string) (*jenkins.StageLog, error) {
	return p.client.GetStageLog(ctx, job, build, stage)
}

func stageError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, jenkins.ErrUnauthorized) {
		return errx.Validation("Jenkins 认证或权限校验失败，请检查用户名、API Token 与 Job 权限")
	}
	if errors.Is(err, jenkins.ErrBuildNotFound) {
		return errx.Validation("阶段数据不可用：请确认构建仍存在、Job 为 Pipeline 且 Jenkins 已安装 Pipeline: REST API 插件；可查看完整构建日志")
	}
	return errx.ServiceUnavailable("读取 Jenkins 阶段信息失败，请稍后重试或检查 Jenkins 连接")
}

func (s *PipelineService) stageRun(ctx context.Context, id string) (*model.PipelineRun, stageProvider, error) {
	run, err := s.pipelines.FindRunByID(ctx, id)
	if errors.Is(err, model.ErrPipelineRunNotFound) {
		return nil, nil, errx.NotFound("流水线运行记录不存在")
	}
	if err != nil {
		return nil, nil, err
	}
	// 阶段视图是 Jenkins 专属能力：按记录引擎选路后做能力断言，
	// native 等不支持阶段视图的引擎统一返回不可用提示
	base := s.providerFor(run.Provider)
	if base == nil || !base.Configured() {
		return nil, nil, errx.Validation("当前构建引擎未配置或不支持阶段视图")
	}
	provider, ok := base.(stageProvider)
	if !ok {
		return nil, nil, errx.Validation("当前构建引擎未配置或不支持阶段视图")
	}
	if run.Pipeline == nil {
		return nil, nil, errx.NotFound("流水线配置不存在")
	}
	return run, provider, nil
}

func (s *PipelineService) GetRunStages(ctx context.Context, id string) ([]jenkins.Stage, error) {
	run, provider, err := s.stageRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if run.JenkinsBuildID <= 0 {
		return []jenkins.Stage{}, nil
	}
	stages, err := provider.GetBuildStages(ctx, run.Pipeline.JenkinsJob, run.JenkinsBuildID)
	return stages, stageError(err)
}

var stageIDPattern = regexp.MustCompile(`^[0-9]+$`)

func (s *PipelineService) GetRunStageLog(ctx context.Context, id, stageID string) (*jenkins.StageLog, error) {
	if !stageIDPattern.MatchString(stageID) {
		return nil, errx.Validation("阶段 ID 无效")
	}
	run, provider, err := s.stageRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if run.JenkinsBuildID <= 0 {
		return nil, errx.Validation("尚未创建 Jenkins 构建")
	}
	stages, err := provider.GetBuildStages(ctx, run.Pipeline.JenkinsJob, run.JenkinsBuildID)
	if err != nil {
		return nil, stageError(err)
	}
	for _, stage := range stages {
		if stage.ID == stageID {
			log, err := provider.GetStageLog(ctx, run.Pipeline.JenkinsJob, run.JenkinsBuildID, stageID)
			return log, stageError(err)
		}
	}
	return nil, errx.NotFound("构建中不存在该阶段")
}
