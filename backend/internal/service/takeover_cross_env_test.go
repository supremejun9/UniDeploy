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

// 跨环境接管生命周期（route ①）：已毕业应用在其他环境接管 → 挂靠登记 → 位置双环境 → 跨环境毕业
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
	envA, envB := model.NewUUID(), model.NewUUID()
	gitops := &model.GitOpsBinding{
		EnvironmentID: envA, Namespace: "ns-a", ArgoCDApplication: name + "-a", Project: "p",
		RepoURL: "https://git.example/gitops.git", Revision: "master", ChartPath: "templates/generic",
		ValuesPath: "apps/" + name + "/values.yaml",
	}
	app := model.Application{Name: name, CreatedBy: "admin", GitOps: gitops,
		// 应用级 registry 为首毕业环境确定的运维兜底值，跨环境毕业不得覆盖
		RegistryType: "harbor", RegistryURL: "https://ops.example.com", RegistryProject: "ops", RegistryCredentialID: "cred-ops"}
	mustCreate(t, tx, &app)

	binding := model.TakeoverBinding{Status: model.TakeoverBindingStatusRegistered, EnvironmentID: envB, Namespace: "ns-b",
		ArgoCDApplication: name + "-b", Project: "p", RepoURL: gitops.RepoURL, Revision: gitops.Revision,
		ChartPath: gitops.ChartPath, ValuesPath: "apps/dev/" + name + "/values.yaml"}
	task := model.TakeoverTask{EnvID: envB, CreatedBy: "admin", Status: model.TakeoverStatusSuccess}
	mustCreate(t, tx, &task)
	item := model.TakeoverItem{TaskID: task.ID, AppName: name, Namespace: "ns-b", Template: "generic",
		Status: model.TakeoverStatusSuccess, ArgoCDAppName: binding.ArgoCDApplication, EnvironmentID: envB,
		ArgoProject: binding.Project, RepoURL: binding.RepoURL, Revision: binding.Revision,
		ChartPath: binding.ChartPath, ValuesPath: binding.ValuesPath, ArgoUID: "cross-env-uid", ArgoURL: "https://argo.example"}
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
	if saved.Takeover == nil || saved.Takeover.EnvironmentID != envB {
		t.Fatalf("挂靠应写入接管绑定(env-b): %+v", saved.Takeover)
	}
	if saved.GitOps == nil || saved.GitOps.EnvironmentID != envA {
		t.Fatalf("挂靠不应改动既有毕业绑定(env-a): %+v", saved.GitOps)
	}
	var savedItem model.TakeoverItem
	if err := tx.First(&savedItem, "id = ?", item.ID).Error; err != nil {
		t.Fatal(err)
	}
	if savedItem.ApplicationID != app.ID {
		t.Fatalf("item 应回填既有应用 ID: %+v", savedItem)
	}

	appsRepo := repository.NewApplicationRepository(tx)
	if err := appsRepo.AttachDeploymentLocationsByID(ctx, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.DeploymentLocations) != 2 {
		t.Fatalf("挂靠期间应展示双环境位置: %+v", saved.DeploymentLocations)
	}
	envIDs := map[string]bool{}
	for _, loc := range saved.DeploymentLocations {
		envIDs[loc.EnvironmentID] = true
	}
	if !envIDs[envA] || !envIDs[envB] {
		t.Fatalf("位置应含 env-a 与 env-b: %+v", saved.DeploymentLocations)
	}

	// service 层会用本次毕业环境的环境化构建配置预计算 seen 的 registry 四字段
	seen := saved
	seen.RegistryType, seen.RegistryURL = "harbor", "https://env-b.example.com"
	seen.RegistryProject, seen.RegistryCredentialID = "env-b", "cred-b"
	graduated, err := takeovers.GraduateRegistration(ctx, &seen, seen.RegistryURL, nil, repository.NewPlatformEventRepository(tx), false)
	if err != nil || !graduated {
		t.Fatalf("跨环境毕业失败: %v %v", graduated, err)
	}
	var after model.Application
	if err := tx.First(&after, "id = ?", app.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.Takeover != nil {
		t.Fatalf("毕业后应解除接管: %+v", after.Takeover)
	}
	if after.GitOps == nil || after.GitOps.EnvironmentID != envA {
		t.Fatalf("跨环境毕业应保留首毕业绑定(env-a): %+v", after.GitOps)
	}
	// 核心：跨环境毕业应登记本环境(env-b)绑定行，dev 不消失
	var envBBinding model.ApplicationGitOpsBinding
	if err := tx.Where("application_id = ? AND environment_id = ?", app.ID, envB).First(&envBBinding).Error; err != nil {
		t.Fatalf("跨环境毕业应登记 env-b 绑定行: %v", err)
	}
	if envBBinding.ArgoCDApplication != name+"-b" || envBBinding.Namespace != "ns-b" ||
		envBBinding.ValuesPath != "apps/dev/"+name+"/values.yaml" {
		t.Fatalf("env-b 绑定行字段不符: %+v", envBBinding)
	}
	// R4：应用级 registry 兜底值不被本次毕业环境覆盖
	if after.RegistryURL != "https://ops.example.com" || after.RegistryProject != "ops" || after.RegistryCredentialID != "cred-ops" {
		t.Fatalf("跨环境毕业不应覆盖应用级 registry，实际: %+v", after)
	}
	var graduatedItem model.TakeoverItem
	if err := tx.First(&graduatedItem, "id = ?", item.ID).Error; err != nil {
		t.Fatal(err)
	}
	if graduatedItem.GraduatedAt == nil {
		t.Fatal("毕业应标记 item graduated_at")
	}
	var events int64
	if err := tx.Model(&model.PlatformEvent{}).Where("topic = ? AND aggregate_id = ?",
		model.TopicTakeoverGraduated, app.ID).Count(&events).Error; err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("跨环境毕业应发布一条审计事件，实际 %d", events)
	}
}

// 挂靠拒绝场景：同环境已管理 / 他环境接管中 / 无绑定普通应用保守占用
func TestCrossEnvTakeoverRejections(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Environment{}, &model.Application{}, &model.ApplicationMember{},
		&model.TakeoverTask{}, &model.TakeoverItem{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tx := db.Begin()
	defer tx.Rollback()
	takeovers := repository.NewTakeoverRepository(tx)
	envA, envB := model.NewUUID(), model.NewUUID()

	newTask := func(envID string) *model.TakeoverTask {
		task := model.TakeoverTask{EnvID: envID, CreatedBy: "admin", Status: model.TakeoverStatusSuccess}
		mustCreate(t, tx, &task)
		return &task
	}
	newItem := func(task *model.TakeoverTask, name string) *model.TakeoverItem {
		item := model.TakeoverItem{TaskID: task.ID, AppName: name, Namespace: "ns-b", Template: "generic",
			Status: model.TakeoverStatusSuccess, ArgoCDAppName: name + "-b", EnvironmentID: task.EnvID,
			ArgoProject: "p", RepoURL: "https://git.example/gitops.git", Revision: "master",
			ChartPath: "templates/generic", ValuesPath: "apps/dev/" + name + "/values.yaml",
			ArgoUID: "uid-" + name, ArgoURL: "https://argo.example"}
		mustCreate(t, tx, &item)
		return &item
	}
	bindingFor := func(task *model.TakeoverTask, item *model.TakeoverItem) model.TakeoverBinding {
		return model.TakeoverBinding{Status: model.TakeoverBindingStatusRegistered, EnvironmentID: task.EnvID,
			Namespace: item.Namespace, ArgoCDApplication: item.ArgoCDAppName, Project: item.ArgoProject,
			RepoURL: item.RepoURL, Revision: item.Revision, ChartPath: item.ChartPath, ValuesPath: item.ValuesPath}
	}

	for _, tc := range []struct {
		name    string
		app     model.Application
		wantErr string
	}{
		{
			name:    "同环境毕业绑定占用",
			app:     model.Application{Name: fmt.Sprintf("ce-rej-a-%d", time.Now().UnixNano()), GitOps: &model.GitOpsBinding{EnvironmentID: envB, RepoURL: "https://git.example/gitops.git"}},
			wantErr: "已管理该环境",
		},
		{
			name:    "他环境接管中暂锁",
			app:     model.Application{Name: fmt.Sprintf("ce-rej-b-%d", time.Now().UnixNano()), Takeover: &model.TakeoverBinding{Status: model.TakeoverBindingStatusRegistered, EnvironmentID: envA, Namespace: "ns-a", ArgoCDApplication: "x-a", RepoURL: "https://git.example/gitops.git", Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/x/values.yaml"}},
			wantErr: "正在其他环境接管中",
		},
		{
			name:    "无绑定普通应用保守占用",
			app:     model.Application{Name: fmt.Sprintf("ce-rej-c-%d", time.Now().UnixNano())},
			wantErr: "已被本平台普通应用占用",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mustCreate(t, tx, &tc.app)
			task := newTask(envB)
			item := newItem(task, tc.app.Name)
			if _, err := takeovers.RegisterApplication(ctx, item.ID, bindingFor(task, item), item.ArgoUID, item.ArgoURL); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("应拒绝且含「%s」: %v", tc.wantErr, err)
			}
			var saved model.TakeoverItem
			if err := tx.First(&saved, "id = ?", item.ID).Error; err != nil {
				t.Fatal(err)
			}
			if saved.ApplicationID != "" {
				t.Fatalf("被拒登记不应回填 application_id: %+v", saved)
			}
		})
	}
}
