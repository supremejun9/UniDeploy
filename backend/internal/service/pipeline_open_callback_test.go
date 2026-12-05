package service

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// seedPipelineFixture 创建满足外键约束的应用+流水线（可选预置运行记录），
// 并注册 t.Cleanup 硬删清理。params 为流水线默认参数。
func seedPipelineFixture(t *testing.T, db *gorm.DB, params model.ParamMap) (*model.Application, *model.Pipeline) {
	t.Helper()
	if err := db.AutoMigrate(&model.Application{}, &model.Pipeline{}, &model.PipelineRun{}); err != nil {
		t.Fatalf("迁移流水线表失败: %v", err)
	}
	app := &model.Application{
		Name:      fmt.Sprintf("ut-pipe-%d", time.Now().UnixNano()),
		GitRepo:   "https://git.example.com/team/ut-pipe.git",
		CreatedBy: "ut",
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	pipeline := &model.Pipeline{
		ApplicationID: app.ID,
		JenkinsJob:    "team/ut-job",
		JenkinsParams: params,
		AutoTrigger:   false,
	}
	if err := db.Create(pipeline).Error; err != nil {
		t.Fatalf("创建流水线失败: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("pipeline_id = ?", pipeline.ID).Delete(&model.PipelineRun{})
		db.Unscoped().Where("id = ?", pipeline.ID).Delete(&model.Pipeline{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
	})
	return app, pipeline
}

func newPendingRun(t *testing.T, repo *repository.PipelineRepository, pipelineID string) *model.PipelineRun {
	t.Helper()
	now := time.Now()
	run := &model.PipelineRun{
		PipelineID:  pipelineID,
		Status:      model.PipelineRunStatusPending,
		TriggeredBy: "ut",
		Parameters:  model.ParamMap{"BRANCH": "main"},
		StartedAt:   &now,
	}
	if err := repo.CreateRun(context.Background(), run); err != nil {
		t.Fatalf("创建运行记录失败: %v", err)
	}
	return run
}

// HandleCICallback：success 回调推进终态，image_tag 合并进运行参数，build_log 保存为日志快照
func TestHandleCICallbackSuccess(t *testing.T) {
	db := testServiceDB(t)
	repo := repository.NewPipelineRepository(db)
	_, pipeline := seedPipelineFixture(t, db, model.ParamMap{"BRANCH": "main"})
	run := newPendingRun(t, repo, pipeline.ID)

	svc := NewPipelineService(nil, repo, nil)
	updated, err := svc.HandleCICallback(context.Background(), pipeline.ID, model.PipelineRunStatusSuccess, "v1.0.0", "step 1 ok\nstep 2 ok\n")
	if err != nil {
		t.Fatalf("回调处理失败: %v", err)
	}
	if !updated {
		t.Fatal("应成功更新运行记录")
	}
	got, err := repo.FindRunByID(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("查询运行记录失败: %v", err)
	}
	if got.Status != model.PipelineRunStatusSuccess {
		t.Fatalf("期望状态 success，实际 %s", got.Status)
	}
	if got.FinishedAt == nil {
		t.Fatal("终态记录应写入 finished_at")
	}
	if got.Parameters["IMAGE_TAG"] != "v1.0.0" {
		t.Fatalf("IMAGE_TAG 未写入参数，实际 %v", got.Parameters)
	}
	if got.Parameters["BRANCH"] != "main" {
		t.Fatalf("既有参数不应丢失，实际 %v", got.Parameters)
	}
	if got.LogSnapshot == nil || !strings.Contains(*got.LogSnapshot, "step 2 ok") {
		t.Fatalf("构建日志未保存为快照，实际 %v", got.LogSnapshot)
	}
}

// HandleCICallback：failed 回调推进终态；终态后重复回调不再覆盖（幂等收敛）
func TestHandleCICallbackFailedAndIdempotent(t *testing.T) {
	db := testServiceDB(t)
	repo := repository.NewPipelineRepository(db)
	_, pipeline := seedPipelineFixture(t, db, nil)
	run := newPendingRun(t, repo, pipeline.ID)

	svc := NewPipelineService(nil, repo, nil)
	updated, err := svc.HandleCICallback(context.Background(), pipeline.ID, model.PipelineRunStatusFailed, "v0.9.0", "build error")
	if err != nil {
		t.Fatalf("回调处理失败: %v", err)
	}
	if !updated {
		t.Fatal("应成功更新运行记录")
	}
	got, _ := repo.FindRunByID(context.Background(), run.ID)
	if got.Status != model.PipelineRunStatusFailed {
		t.Fatalf("期望状态 failed，实际 %s", got.Status)
	}

	// 终态后的重复回调：无进行中记录可推进，updated=false
	updated, err = svc.HandleCICallback(context.Background(), pipeline.ID, model.PipelineRunStatusSuccess, "v1.0.0", "")
	if err != nil {
		t.Fatalf("终态后重复回调不应报错: %v", err)
	}
	if updated {
		t.Fatal("终态后重复回调不应再更新记录")
	}
}

// HandleCICallback：无进行中记录时返回 updated=false，不报错
func TestHandleCICallbackNoActiveRun(t *testing.T) {
	db := testServiceDB(t)
	repo := repository.NewPipelineRepository(db)
	_, pipeline := seedPipelineFixture(t, db, nil)

	svc := NewPipelineService(nil, repo, nil)
	updated, err := svc.HandleCICallback(context.Background(), pipeline.ID, model.PipelineRunStatusSuccess, "", "")
	if err != nil {
		t.Fatalf("无在途记录时不应报错: %v", err)
	}
	if updated {
		t.Fatal("无在途记录时不应报告已更新")
	}
}

// fakePipelineProvider 可编程假构建引擎：验证 PipelineService 只依赖 PipelineProvider 接口
type fakePipelineProvider struct {
	mu         sync.Mutex
	nextBuild  int
	statuses   map[int]string
	logs       map[int]string
	lastParams map[string]string
	triggerErr error
}

var _ PipelineProvider = (*fakePipelineProvider)(nil)

func newFakePipelineProvider() *fakePipelineProvider {
	return &fakePipelineProvider{
		nextBuild:  100,
		statuses:   map[int]string{},
		logs:       map[int]string{},
		lastParams: map[string]string{},
	}
}

func (f *fakePipelineProvider) ProviderName() string { return "fake" }
func (f *fakePipelineProvider) Configured() bool     { return true }

func (f *fakePipelineProvider) TriggerBuild(ctx context.Context, pipeline *model.Pipeline, runID string, params map[string]string, sourceArchiveURL string) (*TriggerResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.triggerErr != nil {
		return nil, f.triggerErr
	}
	f.nextBuild++
	for k, v := range params {
		f.lastParams[k] = v
	}
	return &TriggerResult{BuildID: f.nextBuild}, nil
}

func (f *fakePipelineProvider) GetBuildStatus(ctx context.Context, job string, buildID int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.statuses[buildID]; ok {
		return s, nil
	}
	return BuildStatusRunning, nil
}

func (f *fakePipelineProvider) GetBuildLogs(ctx context.Context, job string, buildID int, since int) ([]string, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	log := f.logs[buildID]
	if since >= len(log) {
		return []string{}, len(log), nil
	}
	text := strings.TrimSuffix(log[since:], "\n")
	lines := []string{}
	if text != "" {
		lines = strings.Split(text, "\n")
	}
	return lines, len(log), nil
}

func (f *fakePipelineProvider) GetBuildLog(ctx context.Context, job string, buildID int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.logs[buildID], nil
}

func (f *fakePipelineProvider) GetLastBuild(ctx context.Context, job string) (int, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nextBuild, 0, nil
}

func (f *fakePipelineProvider) setTerminal(buildID int, status string, log string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses[buildID] = status
	f.logs[buildID] = log
}

// Provider 依赖注入：PipelineService 经接口驱动 fake 引擎完成 触发→刷新收敛→日志 全链
func TestPipelineServiceWithInjectedProvider(t *testing.T) {
	db := testServiceDB(t)
	repo := repository.NewPipelineRepository(db)
	app, pipeline := seedPipelineFixture(t, db, model.ParamMap{"BRANCH": "main"})

	fake := newFakePipelineProvider()
	svc := NewPipelineService(repository.NewApplicationRepository(db), repo, fake)

	// 参数合并：流水线默认参数 + 手动覆盖
	run, err := svc.TriggerBuild(context.Background(), pipeline.ID, model.ParamMap{"BRANCH": "release/1.0"}, "ut")
	if err != nil {
		t.Fatalf("触发构建失败: %v", err)
	}
	t.Cleanup(func() { svc.pollers.Drain(context.Background()) })
	if run.Status != model.PipelineRunStatusPending {
		t.Fatalf("触发后应为 pending，实际 %s", run.Status)
	}
	if fake.lastParams["BRANCH"] != "release/1.0" {
		t.Fatalf("参数覆盖未生效: %v", fake.lastParams)
	}
	if run.JenkinsBuildID == 0 {
		t.Fatal("触发成功后应回填构建号")
	}
	// 应用名快照：应用删除后历史构建记录仍可展示归属应用
	if run.ApplicationName != app.Name {
		t.Fatalf("运行应带应用名快照 %q，实际 %q", app.Name, run.ApplicationName)
	}
	stored, err := repo.FindRunByID(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("读取运行记录失败: %v", err)
	}
	if stored.ApplicationName != app.Name {
		t.Fatalf("落库的应用名快照应为 %q，实际 %q", app.Name, stored.ApplicationName)
	}

	// 状态刷新：引擎 RUNNING → running；SUCCESS → success
	fake.setTerminal(run.JenkinsBuildID, BuildStatusSuccess, "build line 1\nbuild line 2\n")
	if !svc.refreshRun(context.Background(), run) {
		t.Fatal("刷新应成功收敛终态")
	}
	if run.Status != model.PipelineRunStatusSuccess {
		t.Fatalf("期望收敛 success，实际 %s", run.Status)
	}

	// 日志增量读取走 Provider 接口
	result, err := svc.GetRunLogs(context.Background(), run.ID, 0)
	if err != nil {
		t.Fatalf("拉取日志失败: %v", err)
	}
	if len(result.Lines) != 2 || result.Lines[1] != "build line 2" {
		t.Fatalf("增量日志不符合预期: %v", result.Lines)
	}
}

// 未注入任何 Provider（nil）时触发构建被拒绝（503），不留运行记录
func TestPipelineServiceWithoutProviderRejectsTrigger(t *testing.T) {
	db := testServiceDB(t)
	repo := repository.NewPipelineRepository(db)
	_, pipeline := seedPipelineFixture(t, db, nil)

	svc := NewPipelineService(repository.NewApplicationRepository(db), repo, nil)
	if _, err := svc.TriggerBuild(context.Background(), pipeline.ID, nil, "ut"); err == nil {
		t.Fatal("未配置构建引擎时应拒绝触发")
	}
	var count int64
	db.Model(&model.PipelineRun{}).Where("pipeline_id = ?", pipeline.ID).Count(&count)
	if count != 0 {
		t.Fatalf("拒绝触发时不应创建运行记录，实际 %d 条", count)
	}
}
