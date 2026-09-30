package service

import (
	"context"
	"testing"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func seedPodApp(t *testing.T, db *gorm.DB, name string, binding *model.TakeoverBinding) *model.Application {
	app := &model.Application{Name: name, GitRepo: "https://git.example.com/t/p.git"}
	if err := db.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(app) })
	if binding != nil {
		if err := db.Model(app).Select("takeover").Updates(&model.Application{Takeover: binding}).Error; err != nil {
			t.Fatal(err)
		}
	}
	return app
}

func seedPodEnv(t *testing.T, db *gorm.DB, id string) *model.Environment {
	env := &model.Environment{ID: id, Name: "ut-pod-env", K8sClusterURL: "https://k8s.example.com", K8sKubeconfig: "k", ArgoCDURL: "https://argo.example.com", ArgoCDToken: "t", RegistryURL: "https://reg.example.com"}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(env) })
	return env
}

func TestAppScopedEnvAcceptsTakeoverNamespace(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	env := seedPodEnv(t, db, "00000000-0000-0000-0000-00000000e011")
	app := seedPodApp(t, db, "ut-pod-app", &model.TakeoverBinding{
		Status: "registered", EnvironmentID: env.ID, Namespace: "takeover-ns", ArgoCDApplication: "ut-pod-app-ut-pod-env",
	})
	svc := NewPodService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db), false)

	// 接管应用:binding.namespace 可过
	if _, err := svc.appScopedEnv(context.Background(), app.ID, "takeover-ns", env.Name); err != nil {
		t.Fatalf("接管应用应允许 binding.namespace: %v", err)
	}
	// 应用名不再放行
	if _, err := svc.appScopedEnv(context.Background(), app.ID, "ut-pod-app", env.Name); err == nil || errx.Code(err) != errx.Code(errx.Forbidden("")) {
		t.Fatalf("接管应用传应用名 namespace 应 403,实际: %v", err)
	}
}

func TestAppScopedEnvPlainAppUnchanged(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	env := seedPodEnv(t, db, "00000000-0000-0000-0000-00000000e012")
	app := seedPodApp(t, db, "ut-pod-plain", nil)
	svc := NewPodService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db), false)

	if _, err := svc.appScopedEnv(context.Background(), app.ID, "ut-pod-plain", env.Name); err != nil {
		t.Fatalf("普通应用应用名 namespace 应放行: %v", err)
	}
	if _, err := svc.appScopedEnv(context.Background(), app.ID, "other-ns", env.Name); err == nil {
		t.Fatal("普通应用其他 namespace 应拒绝")
	}
}
