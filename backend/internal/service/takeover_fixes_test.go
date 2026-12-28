package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// takeoverFixuresSuffix 每测试唯一后缀，避免并发跑测撞唯一索引
func takeoverFixturesSuffix() string {
	return fmt.Sprintf("%d", time.Now().UnixNano())
}

// newTakeoverScanFixture 搭建「假 K8s 集群 + 假共用 ArgoCD + 平台应用表」的扫描/执行夹具：
// 假 ArgoCD 应用列表含裸名 appName（他环境自家产物），假 K8s 存在未纳管同名 Deployment
func newTakeoverScanFixture(t *testing.T) (svc *TakeoverService, tx *gorm.DB, env, envOther *model.Environment, appName string, argoCalls *int64) {
	t.Helper()
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Environment{}, &model.Application{}, &model.TakeoverTask{}, &model.TakeoverItem{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	gtx := db.Begin()
	t.Cleanup(func() { gtx.Rollback() })
	suffix := takeoverFixturesSuffix()
	appName = "tf-" + suffix
	argoCalls = new(int64)
	argoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(argoCalls, 1)
		if r.URL.Path == "/api/v1/applications" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"` + appName + `"}}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(argoSrv.Close)
	dep := takeoverFixtureDeployment(appName, "ns-x")
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apis/apps/v1/deployments" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(appsv1.DeploymentList{Items: []appsv1.Deployment{*dep}})
			return
		}
		if r.URL.Path == "/apis/autoscaling/v2/horizontalpodautoscalers" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"apiVersion":"autoscaling/v2","kind":"HorizontalPodAutoscalerList","items":[]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(k8sSrv.Close)
	kubeconfig := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: test\n  cluster:\n    server: %s\ncontexts:\n- name: test\n  context:\n    cluster: test\n    user: test\ncurrent-context: test\nusers:\n- name: test\n  user: {}\n", k8sSrv.URL)
	env = &model.Environment{Name: appName + "-scan", K8sKubeconfig: kubeconfig, ArgoCDURL: argoSrv.URL, ArgoCDToken: "tok", IsActive: true}
	mustCreate(t, gtx, env)
	// 他环境已绑定（GitOps 绑定指向 envOther），其 ArgoCD 应用为裸名 appName（共用 ArgoCD 命中）
	envOther = &model.Environment{Name: appName + "-other", IsActive: true}
	mustCreate(t, gtx, envOther)
	app := model.Application{Name: appName, CreatedBy: "admin"}
	mustCreate(t, gtx, &app)
	otherBinding := model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     envOther.ID,
		ArgoCDApplication: appName,
		RepoURL:           "https://git.example/gitops.git",
		Revision:          "master",
		KustomizePath:     "envs/" + envOther.Name + "/" + appName,
		Origin:            model.GitOpsOriginImported,
	}
	mustCreate(t, gtx, &otherBinding)
	svc = NewTakeoverService(repository.NewEnvironmentRepository(gtx), repository.NewGitLabRepoRepository(gtx), repository.NewTakeoverRepository(gtx))
	svc.SetApplicationRepository(repository.NewApplicationRepository(gtx))
	svc.SetGitOpsBindingRepository(repository.NewApplicationGitOpsBindingRepository(gtx))
	return svc, gtx, env, envOther, appName, argoCalls
}

func takeoverFixtureDeployment(name, namespace string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: types.UID("uid-" + name)},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": name}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "registry.example.com/team/" + name + ":v1"}}},
			},
		},
	}
}

// 修复 1：Scan 与 executeItem 对 AlreadyManaged 判定同口径——
// 他环境已毕业产物（裸名命中共用 ArgoCD）触发 already_managed 时，扫描可选且执行不被跳过
func TestScanAndExecuteItemShareAlreadyManagedRelax(t *testing.T) {
	svc, tx, env, _, appName, argoCalls := newTakeoverScanFixture(t)
	ctx := context.Background()

	// 预检：底层扫描（未标注）确实因裸名命中共用 ArgoCD 标记了 already_managed，确保后续清除非平凡
	raw, err := svc.scan(ctx, env.ID)
	if err != nil {
		t.Fatalf("底层扫描失败: %v", err)
	}
	if len(raw) != 1 || !raw[0].Info.AlreadyManaged {
		t.Fatalf("裸名命中应标记 already_managed: %+v", raw)
	}
	if atomic.LoadInt64(argoCalls) == 0 {
		t.Fatal("ArgoCD 应用列表未被查询，夹具失效")
	}

	result, err := svc.Scan(ctx, env.ID)
	if err != nil {
		t.Fatalf("Scan 失败: %v", err)
	}
	if len(result) != 1 || result[0].Name != appName {
		t.Fatalf("扫描结果不符: %+v", result)
	}
	// 放宽已生效：扫描可选（already_managed 清除 + 可跨环境挂靠）
	if result[0].AlreadyManaged || !result[0].PlatformCrossEnvAvailable {
		t.Fatalf("自家产物应放宽 already_managed 并标注可跨环境挂靠: %+v", result[0])
	}

	// executeItem 使用同一口径：不再因 AlreadyManaged 被跳过，而是推进到后续流水线（此处因无模板仓配置失败）
	task := model.TakeoverTask{EnvID: env.ID, CreatedBy: "admin", Status: model.TakeoverStatusPending}
	mustCreate(t, tx, &task)
	item := model.TakeoverItem{TaskID: task.ID, AppName: appName, Namespace: "ns-x", Status: model.TakeoverStatusPending, SyncStatus: "pending"}
	mustCreate(t, tx, &item)
	svc.executeItem(ctx, &item, env.ID, "admin", model.TakeoverTaskOptions{}, nil)
	if item.Status != model.TakeoverStatusFailed {
		t.Fatalf("预期推进到模板仓读取失败，实际 status=%s error=%s", item.Status, item.Error)
	}
	if strings.Contains(item.Error, "已被 ArgoCD 纳管") {
		t.Fatalf("executeItem 不应因 AlreadyManaged 跳过: %s", item.Error)
	}
	if !strings.Contains(item.Error, "仓") && !strings.Contains(item.Error, "GitLab") {
		t.Fatalf("应推进到配置仓读取步骤，实际: %s", item.Error)
	}
}

// 修复 4：executeItem 在触碰 GitLab/ArgoCD 前复检平台占用——
// 未绑定普通应用或本环境已有 GitOps 绑定时直接失败，不产生外部写入
func TestExecuteItemRechecksPlatformOccupied(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		seed    func(tx *gorm.DB, env *model.Environment, app *model.Application)
		wantErr string
	}{
		{
			name:    "未绑定普通应用保守占用",
			seed:    func(_ *gorm.DB, _ *model.Environment, _ *model.Application) {},
			wantErr: "已被本平台普通应用占用",
		},
		{
			name: "本环境已有 GitOps 绑定",
			seed: func(tx *gorm.DB, env *model.Environment, app *model.Application) {
				row := model.ApplicationGitOpsBinding{
					ApplicationID:     app.ID,
					EnvironmentID:     env.ID,
					ArgoCDApplication: app.Name + "-scan",
					RepoURL:           "https://git.example/gitops.git",
					Revision:          "master",
					KustomizePath:     "envs/" + env.Name + "/" + app.Name,
				}
				mustCreate(t, tx, &row)
			},
			wantErr: "已被本平台应用管理",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, tx, env, _, appName, argoCalls := newTakeoverScanFixture(t)
			// 清理夹具默认应用与绑定，按用例重建占用形态
			if err := tx.Unscoped().Where("1 = 1").Delete(&model.ApplicationGitOpsBinding{}).Error; err != nil {
				t.Fatal(err)
			}
			if err := tx.Unscoped().Where("name = ?", appName).Delete(&model.Application{}).Error; err != nil {
				t.Fatal(err)
			}
			app := model.Application{Name: appName, CreatedBy: "admin"}
			mustCreate(t, tx, &app)
			tc.seed(tx, env, &app)

			task := model.TakeoverTask{EnvID: env.ID, CreatedBy: "admin", Status: model.TakeoverStatusPending}
			mustCreate(t, tx, &task)
			item := model.TakeoverItem{TaskID: task.ID, AppName: appName, Namespace: "ns-x", Status: model.TakeoverStatusPending, SyncStatus: "pending"}
			mustCreate(t, tx, &item)
			dep := takeoverFixtureDeployment(appName, "ns-x")
			discovered := []takeover.DiscoveredDeployment{{Info: takeover.ScannedDeployment{Name: appName, Namespace: "ns-x"}, Deployment: dep}}
			before := atomic.LoadInt64(argoCalls)
			svc.executeItem(ctx, &item, env.ID, "admin", model.TakeoverTaskOptions{}, discovered)
			if item.Status != model.TakeoverStatusFailed || !strings.Contains(item.Error, tc.wantErr) {
				t.Fatalf("预期占用拒绝（%s），实际 status=%s error=%s", tc.wantErr, item.Status, item.Error)
			}
			if atomic.LoadInt64(argoCalls) != before {
				t.Fatal("占用拒绝后不应触碰 ArgoCD")
			}
			if item.GitCommitSHA != "" {
				t.Fatal("占用拒绝后不应写入 GitLab")
			}
		})
	}
}

// 修复 4（加分）：Execute 入口在途去重——同一 (env_id, app_name) 已有 pending/running 明细时返 409
func TestExecuteRejectsInFlightTask(t *testing.T) {
	svc, tx, env, _, appName, _ := newTakeoverScanFixture(t)
	task := model.TakeoverTask{EnvID: env.ID, CreatedBy: "admin", Status: model.TakeoverStatusRunning}
	mustCreate(t, tx, &task)
	item := model.TakeoverItem{TaskID: task.ID, AppName: appName, Namespace: "ns-x", Status: model.TakeoverStatusPending, SyncStatus: "pending"}
	mustCreate(t, tx, &item)

	_, err := svc.Execute(context.Background(), ExecuteRequest{EnvID: env.ID, Deployments: []string{"ns-x/" + appName}}, "admin", model.RoleAdmin)
	if errx.Code(err) != 40901 {
		t.Fatalf("预期 409 Conflict，实际: %v", err)
	}
	if !strings.Contains(err.Error(), "已有进行中的接管任务") {
		t.Fatalf("应提示在途任务，实际: %v", err)
	}
}

// 修复 2：SyncItem 生产环境岗位门禁——IsProduction && !RequireApproval 时 developer 403、admin/ops 放行
func TestSyncItemProductionRoleGate(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Environment{}, &model.TakeoverTask{}, &model.TakeoverItem{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	argoCalls := new(int64)
	argoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(argoCalls, 1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer argoSrv.Close()
	suffix := takeoverFixturesSuffix()
	env := model.Environment{Name: "tf-sync-" + suffix, IsProduction: true, RequireApproval: false,
		ArgoCDURL: argoSrv.URL, ArgoCDToken: "tok", IsActive: true}
	mustCreate(t, tx, &env)
	task := model.TakeoverTask{EnvID: env.ID, CreatedBy: "admin", Status: model.TakeoverStatusSuccess}
	mustCreate(t, tx, &task)
	item := model.TakeoverItem{TaskID: task.ID, AppName: "api", Namespace: "ns", Status: model.TakeoverStatusSuccess,
		ApplicationID: model.NewUUID(), SyncStatus: model.TakeoverSyncPending, EnvironmentID: env.ID,
		ArgoCDAppName: "api-prod", ArgoProject: env.Name, ArgoUID: "uid-1", ArgoURL: argoSrv.URL}
	mustCreate(t, tx, &item)
	svc := &TakeoverService{envRepo: repository.NewEnvironmentRepository(tx), takeoverRepo: repository.NewTakeoverRepository(tx)}

	_, err := svc.SyncItem(context.Background(), item.ID, model.RoleDeveloper)
	if errx.Code(err) != 40301 {
		t.Fatalf("developer 触发生产同步应 403，实际: %v", err)
	}
	if atomic.LoadInt64(argoCalls) != 0 {
		t.Fatal("岗位门禁拒绝前不应触达 ArgoCD")
	}
	for _, role := range []string{model.RoleAdmin, model.RoleOps} {
		if _, err := svc.SyncItem(context.Background(), item.ID, role); errx.Code(err) == 40301 {
			t.Fatalf("%s 应通过岗位门禁，实际 403: %v", role, err)
		}
	}
}

// 修复 3：UpdateTakeoverIgnoreFields 项目域查询必须带 ?project=<b.Project>，缺失应用 404 时返 409 提示
func TestUpdateTakeoverIgnoreFieldsUsesProjectQuery(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Environment{}, &model.Application{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	var missing int32
	argoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/applications/api-prod" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodGet {
			if got := r.URL.Query().Get("project"); got != "proj-x" {
				t.Errorf("读应用必须携带 project 参数，实际 %q", got)
			}
			if atomic.LoadInt32(&missing) == 1 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"metadata":{"name":"api-prod"},"spec":{}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer argoSrv.Close()
	suffix := takeoverFixturesSuffix()
	env := model.Environment{Name: "tf-ign-" + suffix, ArgoCDURL: argoSrv.URL, ArgoCDToken: "tok", IsActive: true}
	mustCreate(t, tx, &env)
	app := model.Application{Name: "tf-ign-app-" + suffix, CreatedBy: "admin"}
	mustCreate(t, tx, &app)
	bindingRow := model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     env.ID,
		Namespace:         "ns",
		ArgoCDApplication: "api-prod",
		Project:           "proj-x",
		RepoURL:           "https://git.example/gitops.git",
		Revision:          "master",
		KustomizePath:     "envs/" + env.Name + "/" + app.Name,
		Origin:            model.GitOpsOriginImported,
	}
	mustCreate(t, tx, &bindingRow)
	svc := NewApplicationService(repository.NewApplicationRepository(tx), registry.NewManager("", "", "", ""), nil, repository.NewEnvironmentRepository(tx), nil, nil, nil)
	svc.SetTakeoverRepository(repository.NewTakeoverRepository(tx))
	svc.SetGitOpsBindingRepo(repository.NewApplicationGitOpsBindingRepository(tx))

	fields := []string{"/spec/template/metadata/annotations/checksum"}
	if _, err := svc.UpdateTakeoverIgnoreFields(context.Background(), app.ID, fields); err != nil {
		t.Fatalf("项目域读取+写入应成功: %v", err)
	}
	atomic.StoreInt32(&missing, 1)
	_, err := svc.UpdateTakeoverIgnoreFields(context.Background(), app.ID, fields)
	if errx.Code(err) != 40901 {
		t.Fatalf("缺失应用应返 409 提示，实际: %v", err)
	}
	if !strings.Contains(err.Error(), "不存在或已被删除") {
		t.Fatalf("应提示核实应用归属，实际: %v", err)
	}
}

// 修复 5：envNamesFor 覆盖历史回滚（任意非空 Takeover.EnvironmentID）与绑定表行环境
func TestEnvNamesForCoversRollbackAndBindingRows(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Environment{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	suffix := takeoverFixturesSuffix()
	envProd := model.Environment{Name: "prod-" + suffix, IsActive: true}
	envDev := model.Environment{Name: "dev-" + suffix, IsActive: true}
	mustCreate(t, tx, &envProd)
	mustCreate(t, tx, &envDev)
	svc := &TakeoverService{envRepo: repository.NewEnvironmentRepository(tx)}

	apps := []model.Application{
		{ID: "app-rb-" + suffix, Name: "svc-rb", Takeover: &model.TakeoverBinding{
			Status: model.TakeoverBindingStatusRolledBack, EnvironmentID: envProd.ID}},
	}
	// 多环境绑定表行：第 2 个环境（主绑定之外），ArgoCDApplication 为空 → 按命名规则派生
	rows := []model.ApplicationGitOpsBinding{{ApplicationID: apps[0].ID, EnvironmentID: envDev.ID}}

	envNames := svc.envNamesFor(context.Background(), apps, rows)
	if envNames[envProd.ID] != envProd.Name || envNames[envDev.ID] != envDev.Name {
		t.Fatalf("历史回滚环境与绑定表行环境均应解析: %+v", envNames)
	}

	// (a) 跨环境 rolled_back 标注能带出原环境名
	items := []takeover.ScannedDeployment{{Name: "svc-rb", Namespace: "ns-x"}}
	annotatePlatformManaged(items, apps, envNames, "other-env-"+suffix, nil)
	if items[0].PlatformBindingStatus != model.TakeoverBindingStatusRolledBack || items[0].PlatformManagedEnv != envProd.Name {
		t.Fatalf("跨环境回滚标注应带出原环境名: %+v", items[0])
	}

	// (b) 绑定表行第 2 个环境在 platformArgoAppNames 中派生 <appName>-<envName>
	owned := platformArgoAppNames(apps, rows, envNames)
	if _, ok := owned["svc-rb-"+envDev.Name]; !ok {
		t.Fatalf("绑定表行环境应派生 <appName>-<envName>: %+v", owned)
	}
}

// 修复 6：已绑定 GitOps（含存量导入）应用禁止改名
func TestUpdateTakeoverAppRenameMessage(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	suffix := takeoverFixturesSuffix()
	app := model.Application{Name: "tf-rename-" + suffix, CreatedBy: "admin"}
	mustCreate(t, tx, &app)
	row := model.ApplicationGitOpsBinding{
		ApplicationID: app.ID,
		EnvironmentID: model.NewUUID(),
		Namespace:     "ns",
		Origin:        model.GitOpsOriginImported,
	}
	mustCreate(t, tx, &row)
	svc := NewApplicationService(repository.NewApplicationRepository(tx), registry.NewManager("", "", "", ""), nil, nil, nil, nil, nil)
	svc.SetGitOpsBindingRepo(repository.NewApplicationGitOpsBindingRepository(tx))

	newName := app.Name + "-x"
	_, err := svc.Update(context.Background(), app.ID, UpdateApplicationInput{Name: &newName})
	if errx.Code(err) != 40901 {
		t.Fatalf("已绑定应用重命名应被拒绝(40901): %v", err)
	}
	if !strings.Contains(err.Error(), "不支持重命名") {
		t.Fatalf("文案应明确禁止重命名，实际: %v", err)
	}
}
