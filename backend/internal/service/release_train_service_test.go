package service

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func hasErrHTTPStatus(err error, status int) bool {
	var ae *errx.AppError
	return errx.As(err, &ae) && ae.HTTPStatus == status
}

// TestReleaseTrainSecurityCASResumeAndRollback 验证 P1-6 全部缺陷修复：
// 1) Create / ListForUser / GetForUser 强制应用可见性隔离；
// 2) DeleteForUser 强制创建人或管理员校验；
// 3) Start / Advance 原子 CAS 防并发重复启动；
// 4) Start 恢复 paused 状态时保留既有 CurrentWave 进度，不回退到 Wave 1；
// 5) Rollback 出现失败项时不吞错误、不误标 rolled_back，而是标记失败并返回错误。
func TestReleaseTrainSecurityCASResumeAndRollback(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := model.NewUUID()[:6]

	envRepo := repository.NewEnvironmentRepository(db)
	appRepo := repository.NewApplicationRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)
	trainRepo := repository.NewReleaseTrainRepository(db)
	memberRepo := repository.NewApplicationMemberRepository(db)
	pipelineRepo := repository.NewPipelineRepository(db)
	userRepo := repository.NewUserRepository(db)

	memberSvc := NewApplicationMemberService(memberRepo, appRepo, deployRepo, pipelineRepo, userRepo)
	deploySvc := NewDeploymentService(appRepo, envRepo, deployRepo, DefaultArgoCDClientFactory, nil, nil, time.Hour)
	deploySvc.SetMemberService(memberSvc)
	trainSvc := NewReleaseTrainService(trainRepo, envRepo, appRepo, deployRepo, deploySvc)

	argoSrv := newFakeAbsentArgoServer(t)
	env := &model.Environment{
		Name:          "rt-sec-env-" + suffix,
		EnvType:       model.EnvTypeGitOps,
		IsActive:      true,
		K8sClusterURL: "https://k8s.local",
		ArgoCDURL:     argoSrv.URL,
		ArgoCDToken:   "tok",
		RegistryURL:   "https://harbor.local",
	}
	appA := &model.Application{Name: "rt-sec-a-" + suffix, GitRepo: "https://git.local/a.git", CreatedBy: "admin"}
	appB := &model.Application{Name: "rt-sec-b-" + suffix, GitRepo: "https://git.local/b.git", CreatedBy: "admin"}
	uAlice := &model.User{Username: "rt-alice-" + suffix, Email: "rt-alice-" + suffix + "@test.local", Role: model.RoleDeveloper}
	uBob := &model.User{Username: "rt-bob-" + suffix, Email: "rt-bob-" + suffix + "@test.local", Role: model.RoleDeveloper}
	for _, row := range []any{env, appA, appB, uAlice, uBob} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed row: %v", err)
		}
	}
	// Alice 仅拥有 appA；Bob 拥有 appA 与 appB
	if err := db.Create(&model.ApplicationMember{ApplicationID: appA.ID, UserID: uAlice.ID, Role: model.AppMemberRoleOwner}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ApplicationMember{ApplicationID: appA.ID, UserID: uBob.ID, Role: model.AppMemberRoleOwner}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ApplicationMember{ApplicationID: appB.ID, UserID: uBob.ID, Role: model.AppMemberRoleOwner}).Error; err != nil {
		t.Fatal(err)
	}

	adminUser := middleware.CurrentUser{ID: model.NewUUID(), Username: "admin-" + suffix, Role: model.RoleAdmin}
	aliceUser := middleware.CurrentUser{ID: uAlice.ID, Username: uAlice.Username, Role: model.RoleDeveloper}
	bobUser := middleware.CurrentUser{ID: uBob.ID, Username: uBob.Username, Role: model.RoleDeveloper}

	// 1. Create 鉴权：Alice 无 appB 权限，包含 appB 的创建必须被拒绝（403）
	if _, err := trainSvc.Create(ctx, CreateReleaseTrainInput{
		Name:          "alice-forbidden-" + suffix,
		EnvironmentID: env.ID,
		Items: []CreateReleaseTrainItemInput{
			{ApplicationID: appA.ID, ImageTag: "v1.0.0", WaveOrder: 1},
			{ApplicationID: appB.ID, ImageTag: "v1.0.0", WaveOrder: 2},
		},
	}, aliceUser); !hasErrHTTPStatus(err, http.StatusForbidden) {
		t.Fatalf("expected 403 when non-admin includes inaccessible app, got %v", err)
	}

	// Alice 可创建仅含 appA 的发版单；Bob 可创建含 appA+appB 的发版单
	aliceTrain, err := trainSvc.Create(ctx, CreateReleaseTrainInput{
		Name:          "alice-only-" + suffix,
		EnvironmentID: env.ID,
		Items:         []CreateReleaseTrainItemInput{{ApplicationID: appA.ID, ImageTag: "v1.0.1", WaveOrder: 1}},
	}, aliceUser)
	if err != nil {
		t.Fatalf("alice create train for own app failed: %v", err)
	}
	bobTrain, err := trainSvc.Create(ctx, CreateReleaseTrainInput{
		Name:          "bob-ab-" + suffix,
		EnvironmentID: env.ID,
		Items: []CreateReleaseTrainItemInput{
			{ApplicationID: appA.ID, ImageTag: "v1.1.0", WaveOrder: 1},
			{ApplicationID: appB.ID, ImageTag: "v2.0.0", WaveOrder: 2},
		},
	}, bobUser)
	if err != nil {
		t.Fatalf("bob create train for accessible apps failed: %v", err)
	}

	// GetForUser / ListForUser 隔离：Alice 看不到 bobTrain（含无权访问的 appB），但能看到 aliceTrain
	if _, err := trainSvc.GetForUser(ctx, bobTrain.ID, aliceUser); !hasErrHTTPStatus(err, http.StatusNotFound) {
		t.Fatalf("expected 404 when alice gets train containing inaccessible appB, got %v", err)
	}
	aliceList, err := trainSvc.ListForUser(ctx, repository.ReleaseTrainListFilter{EnvironmentID: env.ID}, aliceUser)
	if err != nil {
		t.Fatalf("ListForUser alice: %v", err)
	}
	if aliceList.Total != 1 || len(aliceList.Items) != 1 || aliceList.Items[0].ID != aliceTrain.ID {
		t.Fatalf("alice should only see aliceTrain, got total=%d items=%+v", aliceList.Total, aliceList.Items)
	}

	// 2. DeleteForUser 归属校验：Bob（虽有 appA 权限但非创建人且非 admin）不得删除 aliceTrain；创建人 Alice 可删
	if err := trainSvc.DeleteForUser(ctx, aliceTrain.ID, bobUser); !hasErrHTTPStatus(err, http.StatusForbidden) {
		t.Fatalf("expected 403 when non-creator non-admin deletes train, got %v", err)
	}
	if err := trainSvc.DeleteForUser(ctx, aliceTrain.ID, aliceUser); err != nil {
		t.Fatalf("creator should be able to delete own draft train: %v", err)
	}

	// 3. Start 并发 CAS：多个并发 Start 仅能有 1 个成功，其余拿到 409 Conflict
	var wg sync.WaitGroup
	var mu sync.Mutex
	successes := 0
	conflicts := 0
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, serr := trainSvc.Start(ctx, bobTrain.ID, adminUser)
			mu.Lock()
			defer mu.Unlock()
			if serr == nil {
				successes++
			} else if hasErrHTTPStatus(serr, http.StatusConflict) {
				conflicts++
			}
		}()
	}
	wg.Wait()
	if successes != 1 || conflicts != 2 {
		t.Fatalf("concurrent Start CAS expected 1 success + 2 conflicts, got successes=%d conflicts=%d", successes, conflicts)
	}

	// 4. Paused 恢复保留既有 CurrentWave：
	// 标记 Wave 1 已成功并将发版单置 paused 且 CurrentWave=2，调用 Start 后不得回退 Wave 1，且直接推进 Wave 2
	loaded, err := trainSvc.GetForUser(ctx, bobTrain.ID, adminUser)
	if err != nil {
		t.Fatal(err)
	}
	wave1DepID := loaded.Items[0].DeploymentID
	if wave1DepID == nil {
		t.Fatalf("expected wave 1 deployment created on Start")
	}
	now := time.Now().UTC()
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", *wave1DepID).
		Updates(map[string]any{"status": model.DeploymentStatusSuccess, "finished_at": &now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.ReleaseTrain{}).Where("id = ?", bobTrain.ID).
		Updates(map[string]any{"status": model.ReleaseTrainStatusPaused, "current_wave": 2}).Error; err != nil {
		t.Fatal(err)
	}

	resumed, err := trainSvc.Start(ctx, bobTrain.ID, adminUser)
	if err != nil {
		t.Fatalf("resume paused train failed: %v", err)
	}
	if resumed.CurrentWave != 2 {
		t.Fatalf("resuming paused train must preserve CurrentWave=2, got %d", resumed.CurrentWave)
	}
	if resumed.Items[0].DeploymentID == nil || *resumed.Items[0].DeploymentID != *wave1DepID {
		t.Fatalf("wave 1 deployment must not be re-launched when resuming at wave 2")
	}
	if resumed.Items[1].DeploymentID == nil {
		t.Fatalf("expected wave 2 item to be launched when resuming paused train at wave 2")
	}

	// 4b. Advance 并发 CAS：Wave 2 完成后并发推进仅允许 1 次成功收敛，其余返 409
	wave2DepID := resumed.Items[1].DeploymentID
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", *wave2DepID).
		Updates(map[string]any{"status": model.DeploymentStatusSuccess, "finished_at": &now}).Error; err != nil {
		t.Fatal(err)
	}
	var advWG sync.WaitGroup
	var advMu sync.Mutex
	advOK, advConflict := 0, 0
	for i := 0; i < 3; i++ {
		advWG.Add(1)
		go func() {
			defer advWG.Done()
			_, aerr := trainSvc.Advance(ctx, bobTrain.ID, adminUser)
			advMu.Lock()
			defer advMu.Unlock()
			if aerr == nil {
				advOK++
			} else if hasErrHTTPStatus(aerr, http.StatusConflict) {
				advConflict++
			}
		}()
	}
	advWG.Wait()
	if advOK != 1 || advConflict != 2 {
		t.Fatalf("concurrent Advance CAS expected 1 success + 2 conflicts, got ok=%d conflict=%d", advOK, advConflict)
	}

	// 5. Rollback 错误不吞且不误标 rolled_back：
	// 写入一个不存在的 previous_deployment_id 触发 RollbackDeployment 失败，验证返回 error 且 train.Status=failed
	badPrevID := model.NewUUID()
	if err := db.Model(&model.ReleaseTrainItem{}).Where("id = ?", resumed.Items[1].ID).
		Update("previous_deployment_id", badPrevID).Error; err != nil {
		t.Fatal(err)
	}
	rbTrain, rbErr := trainSvc.Rollback(ctx, bobTrain.ID, "verify rollback error handling", adminUser)
	if rbErr == nil {
		t.Fatalf("Rollback with failing item must return error, got nil (train=%+v)", rbTrain)
	}
	afterRB, err := trainSvc.GetForUser(ctx, bobTrain.ID, adminUser)
	if err != nil {
		t.Fatal(err)
	}
	if afterRB.Status != model.ReleaseTrainStatusFailed {
		t.Fatalf("train with rollback failure must be marked failed (NOT rolled_back), got %q", afterRB.Status)
	}
	if afterRB.Items[1].Status != model.ReleaseTrainItemStatusFailed || afterRB.Items[1].ErrorMessage == "" {
		t.Fatalf("failing rollback item must record failed status and error_message, got %+v", afterRB.Items[1])
	}
}

type stubPendingBuildProvider struct {
	mu    sync.Mutex
	calls []map[string]string
}

func (s *stubPendingBuildProvider) ProviderName() string { return model.PipelineProviderJenkins }
func (s *stubPendingBuildProvider) Configured() bool     { return true }
func (s *stubPendingBuildProvider) TriggerBuild(_ context.Context, _ *model.Pipeline, _ string, params map[string]string, _ string) (*TriggerResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make(map[string]string, len(params))
	for k, v := range params {
		cp[k] = v
	}
	s.calls = append(s.calls, cp)
	return &TriggerResult{BuildID: len(s.calls)}, nil
}
func (s *stubPendingBuildProvider) GetBuildStatus(context.Context, string, int) (string, error) {
	return model.PipelineRunStatusRunning, nil
}
func (s *stubPendingBuildProvider) GetBuildLogs(context.Context, string, int, int) ([]string, int, error) {
	return nil, 0, nil
}
func (s *stubPendingBuildProvider) GetBuildLog(context.Context, string, int) (string, error) {
	return "", nil
}
func (s *stubPendingBuildProvider) GetLastBuild(context.Context, string) (int, int64, error) {
	return 0, 0, nil
}

// TestReleaseTrainBuildThenDeployByWave 验证组合发版单「先构建再按波次发」完整状态机：
// 1) source_type=build 时校验目标环境必须已配置流水线；
// 2) 混编发版单（Wave 1 build + Wave 2 image）启动后先进入 building（current_wave=0）并触发带 UNIDEPLOY_BUILD_ONLY=true 的流水线；
// 3) 构建进行中不提前部署任何波次；
// 4) 构建成功产出 IMAGE_REF 后，自动提取镜像 Tag 并 CAS 切入 running 启动 Wave 1（Wave 2 保持 pending）；
// 5) 任一构建失败直接熔断为 failed，永不启动 Wave 1。
func TestReleaseTrainBuildThenDeployByWave(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := model.NewUUID()[:6]

	envRepo := repository.NewEnvironmentRepository(db)
	appRepo := repository.NewApplicationRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)
	trainRepo := repository.NewReleaseTrainRepository(db)
	pipelineRepo := repository.NewPipelineRepository(db)

	deploySvc := NewDeploymentService(appRepo, envRepo, deployRepo, DefaultArgoCDClientFactory, nil, nil, time.Hour)
	stubProvider := &stubPendingBuildProvider{}
	pipelineSvc := NewPipelineService(appRepo, pipelineRepo, stubProvider)
	trainSvc := NewReleaseTrainService(trainRepo, envRepo, appRepo, deployRepo, deploySvc)
	trainSvc.SetPipelineDeps(pipelineRepo, pipelineSvc)

	argoSrv := newFakeAbsentArgoServer(t)
	env := &model.Environment{
		Name:          "rt-build-env-" + suffix,
		EnvType:       model.EnvTypeGitOps,
		IsActive:      true,
		K8sClusterURL: "https://k8s.local",
		ArgoCDURL:     argoSrv.URL,
		ArgoCDToken:   "tok",
		RegistryURL:   "https://harbor.local",
	}
	appA := &model.Application{Name: "rt-build-a-" + suffix, GitRepo: "https://git.local/a.git", CreatedBy: "admin"}
	appB := &model.Application{Name: "rt-build-b-" + suffix, GitRepo: "https://git.local/b.git", CreatedBy: "admin"}
	for _, row := range []any{env, appA, appB} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	adminUser := middleware.CurrentUser{ID: model.NewUUID(), Username: "admin", Role: model.RoleAdmin, Roles: []string{model.RoleAdmin}}

	// 1. 应用未配置流水线时，source_type=build 必须在创建期拒绝
	if _, err := trainSvc.Create(ctx, CreateReleaseTrainInput{
		Name:          "missing-pipeline-" + suffix,
		EnvironmentID: env.ID,
		Items: []CreateReleaseTrainItemInput{
			{ApplicationID: appA.ID, SourceType: model.ReleaseTrainItemSourceBuild, GitRef: "release/1.0", WaveOrder: 1},
		},
	}, adminUser); !hasErrHTTPStatus(err, http.StatusBadRequest) {
		t.Fatalf("expected 400 when app has no pipeline in env, got %v", err)
	}

	// 为 appA 在 env 下配置流水线（使用 stubRecordingProvider 的 jenkins provider，避免测试内真实拉起 BuildKit Job）
	envID := env.ID
	plA := &model.Pipeline{
		ApplicationID: appA.ID,
		EnvironmentID: &envID,
		JenkinsJob:    "rt-build-job-" + suffix,
		Provider:      model.PipelineProviderJenkins,
	}
	if err := db.Create(plA).Error; err != nil {
		t.Fatal(err)
	}

	// 2. 创建混编发版单：Wave 1 appA (build) + Wave 2 appB (image)
	train, err := trainSvc.Create(ctx, CreateReleaseTrainInput{
		Name:          "build-then-wave-" + suffix,
		EnvironmentID: env.ID,
		AutoAdvance:   true,
		Items: []CreateReleaseTrainItemInput{
			{ApplicationID: appA.ID, SourceType: model.ReleaseTrainItemSourceBuild, GitRef: "release/1.0", WaveOrder: 1},
			{ApplicationID: appB.ID, SourceType: model.ReleaseTrainItemSourceImage, ImageTag: "v2.0.0", WaveOrder: 2},
		},
	}, adminUser)
	if err != nil {
		t.Fatalf("Create mixed release train failed: %v", err)
	}
	if train.Items[0].SourceType != model.ReleaseTrainItemSourceBuild || train.Items[0].PipelineID == nil || *train.Items[0].PipelineID != plA.ID {
		t.Fatalf("unexpected build item metadata: %+v", train.Items[0])
	}

	// 3. 启动发版单 → 进入 building（current_wave=0），触发 appA 构建且不启动部署
	started, err := trainSvc.Start(ctx, train.ID, adminUser)
	if err != nil {
		t.Fatalf("Start build-mode train failed: %v", err)
	}
	if started.Status != model.ReleaseTrainStatusBuilding || started.CurrentWave != 0 {
		t.Fatalf("expected building status & wave 0, got status=%s wave=%d", started.Status, started.CurrentWave)
	}
	if started.Items[0].Status != model.ReleaseTrainItemStatusBuilding || started.Items[0].PipelineRunID == nil {
		t.Fatalf("expected wave 1 item building with pipeline_run_id, got %+v", started.Items[0])
	}
	if started.Items[0].DeploymentID != nil || started.Items[1].DeploymentID != nil {
		t.Fatalf("must not launch any deployment while builds are still running")
	}
	stubProvider.mu.Lock()
	var lastParams map[string]string
	if len(stubProvider.calls) > 0 {
		lastParams = stubProvider.calls[len(stubProvider.calls)-1]
	}
	stubProvider.mu.Unlock()
	if got := lastParams["UNIDEPLOY_BUILD_ONLY"]; got != "true" {
		t.Fatalf("expected UNIDEPLOY_BUILD_ONLY=true passed to pipeline, got %q", got)
	}
	if got := lastParams["GIT_REF"]; got != "release/1.0" {
		t.Fatalf("expected GIT_REF=release/1.0 passed to pipeline, got %q", got)
	}
	if got := lastParams["TAG"]; got == "" {
		t.Fatalf("expected auto-generated TAG passed to pipeline, got empty")
	}

	// 4. 模拟 appA 构建完成为 DAG 风格（写入 buildkit 节点 IMAGE_REF 产出与 run=success），对账应自动切入 Wave 1 部署
	runID := *started.Items[0].PipelineRunID
	nodeDef := &model.PipelineNode{
		PipelineID: plA.ID,
		NodeName:   "buildkit-1",
		NodeType:   model.NodeTypeBuildKit,
	}
	if err := db.Create(nodeDef).Error; err != nil {
		t.Fatal(err)
	}
	runNode := &model.PipelineRunNode{
		RunID:    runID,
		NodeID:   nodeDef.ID,
		NodeName: "buildkit-1",
		NodeType: model.NodeTypeBuildKit,
		Status:   model.NodeStatusSuccess,
		Outputs:  model.JSONMap{"IMAGE_REF": "harbor.local/uat/rt-build-a:v20261230-built1"},
	}
	if err := db.Create(runNode).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.PipelineRun{}).Where("id = ?", runID).
		Updates(map[string]any{"provider": model.PipelineProviderDAG, "status": model.PipelineRunStatusSuccess}).Error; err != nil {
		t.Fatal(err)
	}

	if err := trainSvc.ReconcileRunningTrains(ctx); err != nil {
		t.Fatalf("ReconcileRunningTrains failed: %v", err)
	}
	afterBuild, err := trainSvc.GetForUser(ctx, train.ID, adminUser)
	if err != nil {
		t.Fatal(err)
	}
	if afterBuild.Status != model.ReleaseTrainStatusRunning || afterBuild.CurrentWave != 1 {
		t.Fatalf("expected train to advance to running wave 1 after build, got status=%s wave=%d", afterBuild.Status, afterBuild.CurrentWave)
	}
	if afterBuild.Items[0].ImageTag != "v20261230-built1" || afterBuild.Items[0].BuiltImageRef != "harbor.local/uat/rt-build-a:v20261230-built1" {
		t.Fatalf("expected built image tag extracted from IMAGE_REF, got tag=%q ref=%q", afterBuild.Items[0].ImageTag, afterBuild.Items[0].BuiltImageRef)
	}
	if afterBuild.Items[0].DeploymentID == nil {
		t.Fatalf("expected wave 1 deployment created after build completed")
	}
	if afterBuild.Items[1].DeploymentID != nil || afterBuild.Items[1].Status != model.ReleaseTrainItemStatusPending {
		t.Fatalf("wave 2 must remain pending until wave 1 finishes, got %+v", afterBuild.Items[1])
	}

	// 5. 构建失败熔断测试：构建 run 失败后发版单必须落 failed 且绝不触发 Wave 1 部署
	failTrain, err := trainSvc.Create(ctx, CreateReleaseTrainInput{
		Name:          "build-fail-" + suffix,
		EnvironmentID: env.ID,
		Items: []CreateReleaseTrainItemInput{
			{ApplicationID: appA.ID, SourceType: model.ReleaseTrainItemSourceBuild, GitRef: "main", WaveOrder: 1},
		},
	}, adminUser)
	if err != nil {
		t.Fatalf("Create failTrain failed: %v", err)
	}
	failStarted, err := trainSvc.Start(ctx, failTrain.ID, adminUser)
	if err != nil {
		t.Fatalf("Start failTrain failed: %v", err)
	}
	if err := db.Model(&model.PipelineRun{}).Where("id = ?", *failStarted.Items[0].PipelineRunID).
		Update("status", model.PipelineRunStatusFailed).Error; err != nil {
		t.Fatal(err)
	}
	afterFail, err := trainSvc.GetForUser(ctx, failTrain.ID, adminUser)
	if err != nil {
		t.Fatal(err)
	}
	if afterFail.Status != model.ReleaseTrainStatusFailed {
		t.Fatalf("expected failed train when build fails, got %s", afterFail.Status)
	}
	if afterFail.Items[0].DeploymentID != nil {
		t.Fatalf("failed build must never trigger wave 1 deployment")
	}
}

func TestTrainHasUnlaunchedBuilds(t *testing.T) {
	runID := "run-123"
	train := &model.ReleaseTrain{
		Status: model.ReleaseTrainStatusBuilding,
		Items: []model.ReleaseTrainItem{
			{SourceType: model.ReleaseTrainItemSourceBuild, Status: model.ReleaseTrainItemStatusBuilding, PipelineRunID: &runID},
			{SourceType: model.ReleaseTrainItemSourceImage, Status: model.ReleaseTrainItemStatusPending},
		},
	}
	if trainHasUnlaunchedBuilds(train) {
		t.Fatal("expected false when all build items are already bound to a pipeline run")
	}

	// 模拟 TriggerBuild 后崩溃/回写失败：子项停留在 pending 且无 PipelineRunID
	train.Items = append(train.Items, model.ReleaseTrainItem{
		SourceType: model.ReleaseTrainItemSourceBuild,
		Status:     model.ReleaseTrainItemStatusPending,
	})
	if !trainHasUnlaunchedBuilds(train) {
		t.Fatal("expected true when a build item remains pending with nil PipelineRunID")
	}
}
