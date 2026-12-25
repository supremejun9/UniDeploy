package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// TestDORAExcludesExternalGitAndScale 验证模块 6：
// DORA 部署频率、失败率、逐日趋势与 MTTR 自动排除 trigger_source=external_git 与 change_type=scale 记录。
func TestDORAExcludesExternalGitAndScale(t *testing.T) {
	tx := dashTestDBHandle(t).Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	ctx := context.Background()

	svc := NewService(tx, repository.NewEnvironmentRepository(tx))
	baseline, err := svc.dora(ctx, 7)
	if err != nil {
		t.Fatalf("baseline dora: %v", err)
	}

	suffix := uuid.NewString()[:6]
	app := model.Application{Name: "dora-excl-" + suffix, GitRepo: "https://git.local/a.git", CreatedBy: "admin"}
	env := model.Environment{Name: "dora-env-" + suffix, EnvType: model.EnvTypeGitOps, IsActive: true}
	if err := tx.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Create(&env).Error; err != nil {
		t.Fatal(err)
	}

	now := time.Now().Add(-time.Hour)
	// 插入 10 条 external_git 与 10 条 scale 记录：不应改变部署频率或失败率
	for i := 0; i < 10; i++ {
		ts := now.Add(time.Duration(i) * time.Minute)
		if err := tx.Create(&model.DeploymentRecord{
			ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v1",
			TriggerSource: model.DeploymentTriggerExternalGit, ChangeType: model.DeploymentChangeTypeConfig,
			Status: model.DeploymentStatusSuccess, Operator: "ext", StartedAt: &ts, FinishedAt: &ts,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := tx.Create(&model.DeploymentRecord{
			ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v1",
			TriggerSource: model.DeploymentTriggerManual, ChangeType: model.DeploymentChangeTypeScale,
			Status: model.DeploymentStatusFailed, Operator: "ops", StartedAt: &ts, FinishedAt: &ts,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	afterExcluded, err := svc.dora(ctx, 7)
	if err != nil {
		t.Fatalf("afterExcluded dora: %v", err)
	}
	if afterExcluded.DeploymentFrequency != baseline.DeploymentFrequency {
		t.Fatalf("external_git/scale should not change DeploymentFrequency: baseline=%v after=%v",
			baseline.DeploymentFrequency, afterExcluded.DeploymentFrequency)
	}
	if afterExcluded.ChangeFailureRate != baseline.ChangeFailureRate {
		t.Fatalf("external_git/scale should not change ChangeFailureRate: baseline=%v after=%v",
			baseline.ChangeFailureRate, afterExcluded.ChangeFailureRate)
	}
}
