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
