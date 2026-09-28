package service

import (
	"context"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func TestDeleteEnvironmentGuards(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Environment{}, &model.Application{}, &model.DeploymentRecord{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	svc := NewEnvironmentService(repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), repository.NewApplicationRepository(db))
	ctx := context.Background()
	seq := 0
	mkEnv := func() *model.Environment {
		seq++
		env := &model.Environment{Name: time.Now().Format("150405") + "-ut-env-" + string(rune('a'+seq)), K8sClusterURL: "https://k8s.example.com", K8sKubeconfig: "k", ArgoCDURL: "https://argo.example.com", ArgoCDToken: "t", RegistryURL: "https://reg.example.com"}
		if err := db.Create(env).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Unscoped().Delete(env) })
		return env
	}

	// 干净环境可删
	clean := mkEnv()
	if err := svc.Delete(ctx, clean.ID); err != nil {
		t.Fatalf("无关联环境应可删除: %v", err)
	}

	// 在途部署阻塞
	busy := mkEnv()
	busyApp := &model.Application{Name: "ut-env-del-busy", GitRepo: "https://git.example.com/t/b.git"}
	if err := db.Create(busyApp).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(busyApp) })
	rec := &model.DeploymentRecord{ApplicationID: busyApp.ID, EnvironmentID: busy.ID, ImageTag: "1.0", Status: model.DeploymentStatusPendingApproval, Operator: "ut"}
	if err := db.Create(rec).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(rec) })
	if err := svc.Delete(ctx, busy.ID); err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("存在在途部署应拒绝删除(409),实际: %v", err)
	}

	// registered 接管绑定阻塞
	bound := mkEnv()
	app := &model.Application{Name: "ut-env-del-app", GitRepo: "https://git.example.com/t/e.git"}
	if err := db.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(app) })
	binding := model.TakeoverBinding{Status: "registered", EnvironmentID: bound.ID, Namespace: "ns", ArgoCDApplication: "ut-env-del-app-zh"}
	if err := db.Model(app).Select("takeover").Updates(&model.Application{Takeover: &binding}).Error; err != nil {
		t.Fatal(err)
	}
	err := svc.Delete(ctx, bound.ID)
	if err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("存在接管绑定应拒绝删除(409),实际: %v", err)
	}
}
