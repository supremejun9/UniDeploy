package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// 跨环境导入生命周期（v2.0 无毕业直落绑定表）：已在 envA 绑定的应用在 envB 存量导入 → 挂靠登记直接写入 envB 绑定行 → 双环境位置并存且不覆盖应用级 registry
func TestCrossEnvTakeoverLifecycle(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Environment{}, &model.Application{}, &model.ApplicationMember{},
		&model.TakeoverTask{}, &model.TakeoverItem{}, &model.PlatformEvent{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tx := db.Begin()
	defer tx.Rollback()

	name := fmt.Sprintf("cross-env-%d", time.Now().UnixNano())
	envA := model.Environment{Name: name + "-a", IsActive: true}
	envB := model.Environment{Name: name + "-b", IsActive: true}
	mustCreate(t, tx, &envA)
	mustCreate(t, tx, &envB)

	app := model.Application{
		Name: name, CreatedBy: "admin",
		RegistryType: "harbor", RegistryURL: "https://ops.example.com", RegistryProject: "ops", RegistryCredentialID: "cred-ops",
	}
	mustCreate(t, tx, &app)

	envABinding := model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     envA.ID,
		Namespace:         "ns-a",
		ArgoCDApplication: name + "-a",
		Project:           "p",
		RepoURL:           "https://git.example/gitops.git",
		Revision:          "master",
		KustomizePath:     "envs/" + envA.Name + "/" + name,
		Origin:            model.GitOpsOriginCreated,
	}
	mustCreate(t, tx, &envABinding)

	kustDirB := "envs/" + envB.Name + "/" + name
	binding := model.TakeoverBinding{
		Status: model.TakeoverBindingStatusRegistered, EnvironmentID: envB.ID, Namespace: "ns-b",
		ArgoCDApplication: name + "-b", Project: "p", RepoURL: envABinding.RepoURL, Revision: envABinding.Revision,
		ChartPath: kustDirB, ValuesPath: kustDirB + "/kustomization.yaml",
	}
	task := model.TakeoverTask{EnvID: envB.ID, CreatedBy: "admin", Status: model.TakeoverStatusSuccess}
	mustCreate(t, tx, &task)
	item := model.TakeoverItem{
		TaskID: task.ID, AppName: name, Namespace: "ns-b",
		Status: model.TakeoverStatusSuccess, ArgoCDAppName: binding.ArgoCDApplication, EnvironmentID: envB.ID,
		ArgoProject: binding.Project, RepoURL: binding.RepoURL, Revision: binding.Revision,
		KustomizePath: kustDirB, ChartPath: binding.ChartPath, ValuesPath: binding.ValuesPath,
		ArgoUID: "cross-env-uid", ArgoURL: "https://argo.example",
	}
	mustCreate(t, tx, &item)

	takeovers := repository.NewTakeoverRepository(tx)
	takeovers.SetGitOpsBindingRepository(repository.NewApplicationGitOpsBindingRepository(tx))
	registered, err := takeovers.RegisterApplication(ctx, item.ID, binding, item.ArgoUID, item.ArgoURL)
	if err != nil {
		t.Fatalf("跨环境挂靠登记失败: %v", err)
	}
	if registered.ID != app.ID {
		t.Fatalf("应挂靠既有应用 %s，实际新建 %s", app.ID, registered.ID)
	}

	var saved model.Application
	if err := tx.First(&saved, "id = ?", app.ID).Error; err != nil {
		t.Fatal(err)
	}
	var envBBinding model.ApplicationGitOpsBinding
	if err := tx.Where("application_id = ? AND environment_id = ?", app.ID, envB.ID).First(&envBBinding).Error; err != nil {
		t.Fatalf("跨环境导入应直接写入 env-b 绑定行: %v", err)
	}
	if envBBinding.ArgoCDApplication != name+"-b" || envBBinding.Namespace != "ns-b" ||
		envBBinding.KustomizePath != kustDirB || envBBinding.Origin != model.GitOpsOriginImported {
		t.Fatalf("env-b 绑定行字段不符: %+v", envBBinding)
	}

	appsRepo := repository.NewApplicationRepository(tx)
	if err := appsRepo.AttachDeploymentLocationsByID(ctx, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.DeploymentLocations) != 2 {
		t.Fatalf("应展示双环境位置: %+v", saved.DeploymentLocations)
	}
	envIDs := map[string]bool{}
	for _, loc := range saved.DeploymentLocations {
		envIDs[loc.EnvironmentID] = true
	}
	if !envIDs[envA.ID] || !envIDs[envB.ID] {
		t.Fatalf("位置应含 env-a 与 env-b: %+v", saved.DeploymentLocations)
	}
	if saved.RegistryURL != "https://ops.example.com" || saved.RegistryProject != "ops" || saved.RegistryCredentialID != "cred-ops" {
		t.Fatalf("跨环境导入不应覆盖应用级 registry，实际: %+v", saved)
	}
}

// 挂靠拒绝场景：同环境不同部署源占用 / 无绑定空壳应用保守占用
func TestCrossEnvTakeoverRejections(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Environment{}, &model.Application{}, &model.ApplicationMember{},
		&model.TakeoverTask{}, &model.TakeoverItem{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tx := db.Begin()
	defer tx.Rollback()
	takeovers := repository.NewTakeoverRepository(tx)
	envB := model.NewUUID()

	newTask := func(envID string) *model.TakeoverTask {
		task := model.TakeoverTask{EnvID: envID, CreatedBy: "admin", Status: model.TakeoverStatusSuccess}
		mustCreate(t, tx, &task)
		return &task
	}
	newItem := func(task *model.TakeoverTask, name string) *model.TakeoverItem {
		kustDir := "envs/dev/" + name
		item := model.TakeoverItem{
			TaskID: task.ID, AppName: name, Namespace: "ns-b",
			Status: model.TakeoverStatusSuccess, ArgoCDAppName: name + "-b", EnvironmentID: task.EnvID,
			ArgoProject: "p", RepoURL: "https://git.example/gitops.git", Revision: "master",
			KustomizePath: kustDir, ChartPath: kustDir, ValuesPath: kustDir + "/kustomization.yaml",
			ArgoUID: "uid-" + name, ArgoURL: "https://argo.example",
		}
		mustCreate(t, tx, &item)
		return &item
	}
	bindingFor := func(task *model.TakeoverTask, item *model.TakeoverItem) model.TakeoverBinding {
		return model.TakeoverBinding{
			Status: model.TakeoverBindingStatusRegistered, EnvironmentID: task.EnvID,
			Namespace: item.Namespace, ArgoCDApplication: item.ArgoCDAppName, Project: item.ArgoProject,
			RepoURL: item.RepoURL, Revision: item.Revision, ChartPath: item.ChartPath, ValuesPath: item.ValuesPath,
		}
	}

	t.Run("同环境已绑定不同部署源占用", func(t *testing.T) {
		app := model.Application{Name: fmt.Sprintf("ce-rej-a-%d", time.Now().UnixNano()), CreatedBy: "admin"}
		mustCreate(t, tx, &app)
		row := model.ApplicationGitOpsBinding{
			ApplicationID:     app.ID,
			EnvironmentID:     envB,
			Namespace:         "ns-existing",
			ArgoCDApplication: app.Name + "-existing",
			RepoURL:           "https://git.example/gitops.git",
			Revision:          "master",
			KustomizePath:     "envs/dev/" + app.Name,
		}
		mustCreate(t, tx, &row)
		task := newTask(envB)
		item := newItem(task, app.Name)
		if _, err := takeovers.RegisterApplication(ctx, item.ID, bindingFor(task, item), item.ArgoUID, item.ArgoURL); err == nil || !strings.Contains(err.Error(), "已绑定该环境") {
			t.Fatalf("应拒绝同环境不同源覆盖: %v", err)
		}
	})

	t.Run("无绑定普通应用保守占用", func(t *testing.T) {
		app := model.Application{Name: fmt.Sprintf("ce-rej-c-%d", time.Now().UnixNano()), CreatedBy: "admin"}
		mustCreate(t, tx, &app)
		task := newTask(envB)
		item := newItem(task, app.Name)
		if _, err := takeovers.RegisterApplication(ctx, item.ID, bindingFor(task, item), item.ArgoUID, item.ArgoURL); err == nil || !strings.Contains(err.Error(), "未绑定同名应用占用") {
			t.Fatalf("应拒绝抢占未绑定同名应用: %v", err)
		}
	})
}
