package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func TestValidateApplicationValues(t *testing.T) {
	valid := "# keep comments\napp:\n  name: office-bpm\n  namespace: kr-local\nreplicas: 1\n"
	for _, tc := range []struct {
		name, body string
		bad        bool
	}{
		{"valid", valid, false},
		{"duplicate", valid + "replicas: 2\n", true},
		{"multiple documents", valid + "---\nfoo: bar\n", true},
		{"list", "- a\n- b", true},
		{"renamed", strings.Replace(valid, "office-bpm", "other", 1), true},
		{"namespace", strings.Replace(valid, "kr-local", "prod", 1), true},
		{"empty", "", true},
		{"oversized", strings.Repeat("x", 1<<20+1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateValues(tc.body, "office-bpm", "kr-local")
			if (err != nil) != tc.bad {
				t.Fatalf("error: %v", err)
			}
		})
	}
}

// R1/R3：存量共享 values 文件（所有环境同一文件）下，请求携带非生产 environment_id
// 也不能绕过生产审批门禁；同时读取接口应返回只读原因，避免 UI 可编辑但保存必失败。
func TestSaveValuesSharedFileBlocksProdUnapprovedEnv(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}, &model.Environment{}, &model.DeploymentRecord{}); err != nil {
		t.Fatal(err)
	}
	suffix := model.NewUUID()[:8]
	name := "ut-shared-gate-" + suffix
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/repository/branches/") {
			_ = json.NewEncoder(w).Encode(map[string]string{"name": "master"})
			return
		}
		_ = json.NewEncoder(w).Encode(gitlab.File{
			Content:      base64.StdEncoding.EncodeToString([]byte(valuesYAML(name, 1))),
			LastCommitID: "file-sha",
			CommitID:     "repo-sha",
		})
	}))
	defer server.Close()
	repo := model.GitLabRepo{Name: "ut-shared-repo-" + suffix, URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	dev := model.Environment{Name: name + "-dev"}
	prod := model.Environment{Name: name + "-prod", IsProduction: true, RequireApproval: false}
	for _, target := range []any{&repo, &dev, &prod} {
		if err := db.Create(target).Error; err != nil {
			t.Fatal(err)
		}
	}
	app := model.Application{Name: name, CreatedBy: "admin", Takeover: &model.TakeoverBinding{
		Status:        model.TakeoverBindingStatusRegistered,
		RepoURL:       repo.URL,
		Revision:      "master",
		ChartPath:     "templates/generic",
		ValuesPath:    "apps/" + name + "/values.yaml",
		Namespace:     name,
		EnvironmentID: "", // 存量单文件：所有环境共享
	}}
	if err := db.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	// 生产环境存在部署记录：共享文件写入会直接影响该环境
	record := model.DeploymentRecord{ApplicationID: app.ID, EnvironmentID: prod.ID, ImageTag: "v1", Status: "success", Operator: "admin"}
	if err := db.Create(&record).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", record.ID).Delete(&model.DeploymentRecord{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Where("id IN ?", []string{dev.ID, prod.ID}).Delete(&model.Environment{})
		db.Unscoped().Where("id = ?", repo.ID).Delete(&model.GitLabRepo{})
	})
	svc := &ApplicationService{
		apps:    repository.NewApplicationRepository(db),
		gitlabs: repository.NewGitLabRepoRepository(db),
		envs:    repository.NewEnvironmentRepository(db),
		deploys: repository.NewDeploymentRepository(db),
	}
	_, err := svc.SaveValues(context.Background(), app.ID,
		SaveApplicationValues{Content: valuesYAML(name, 1), LastCommitID: "file-sha"}, "admin", dev.ID)
	if errx.Code(err) != 40301 {
		t.Fatalf("共享文件写入应以生产审批未开启拒绝，实际: %v", err)
	}
	values, err := svc.GetValues(context.Background(), app.ID, dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(values.ReadOnlyReason, "生产环境禁止直接编辑") {
		t.Fatalf("读取接口应返回生产只读原因，实际: %q", values.ReadOnlyReason)
	}
}

// P0-9：生产环境无论 RequireApproval 为 true 还是 false，valuesProdEditGate 都应直接返回明确
// 的生产禁止直写提示，不再出现「未开审批让开审批、开了审批又让关审批」的 Catch-22 矛盾提示。
func TestValuesProdEditGateConsistent(t *testing.T) {
	for _, requireApproval := range []bool{false, true} {
		env := &model.Environment{Name: "prod", IsProduction: true, RequireApproval: requireApproval}
		err := valuesProdEditGate(env)
		if errx.Code(err) != 40301 {
			t.Fatalf("requireApproval=%v 时生产环境应返回 40301，实际: %v", requireApproval, err)
		}
		if strings.Contains(err.Error(), "开启审批流") || strings.Contains(err.Error(), "开启部署审批") {
			t.Fatalf("不应诱导管理员通过开关审批来绕过生产禁写: %v", err)
		}
	}
	if err := valuesProdEditGate(&model.Environment{Name: "dev", IsProduction: false, RequireApproval: false}); err != nil {
		t.Fatalf("非生产环境不应被生产门禁拦截: %v", err)
	}
}

// P0-10：跨环境多绑定应用调用 ValuesImageRepositoryForEnv 时，应按目标环境从
// application_gitops_bindings 读取对应环境的 values.yaml，而不是回落到主绑定环境。
func TestValuesImageRepositoryForEnvUsesTargetBinding(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	suffix := model.NewUUID()[:8]
	name := "ut-env-repo-" + suffix
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var yamlBody string
		if strings.Contains(r.URL.RawPath, "prod") || strings.Contains(r.URL.Path, "prod") {
			yamlBody = "app:\n  name: " + name + "\n  namespace: " + name + "-prod\ncontainers:\n  - name: " + name + "\n    image: harbor.prod.local/team/" + name + ":v1\n"
		} else {
			yamlBody = "app:\n  name: " + name + "\n  namespace: " + name + "-dev\ncontainers:\n  - name: " + name + "\n    image: harbor.dev.local/team/" + name + ":v1\n"
		}
		_ = json.NewEncoder(w).Encode(gitlab.File{
			Content:      base64.StdEncoding.EncodeToString([]byte(yamlBody)),
			LastCommitID: "sha-1",
			CommitID:     "sha-1",
		})
	}))
	defer server.Close()

	repo := model.GitLabRepo{Name: "ut-env-repo-" + suffix, URL: server.URL + "/team/config.git", DefaultBranch: "main", Purpose: model.GitLabRepoPurposeTemplate, Token: "tok"}
	dev := model.Environment{Name: name + "-dev"}
	prod := model.Environment{Name: name + "-prod", IsProduction: true}
	for _, target := range []any{&repo, &dev, &prod} {
		if err := db.Create(target).Error; err != nil {
			t.Fatal(err)
		}
	}
	app := model.Application{
		Name:      name,
		CreatedBy: "admin",
		GitOps: &model.GitOpsBinding{
			RepoURL:       repo.URL,
			Revision:      "main",
			ChartPath:     "templates/generic",
			ValuesPath:    "apps/" + dev.Name + "/" + name + "/values.yaml",
			EnvironmentID: dev.ID,
			Namespace:     name + "-dev",
		},
	}
	if err := db.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	prodBinding := model.ApplicationGitOpsBinding{
		ApplicationID: app.ID,
		EnvironmentID: prod.ID,
		RepoURL:       repo.URL,
		Revision:      "main",
		ChartPath:     "templates/generic",
		ValuesPath:    "apps/" + prod.Name + "/" + name + "/values.yaml",
		Namespace:     name + "-prod",
	}
	if err := db.Create(&prodBinding).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", prodBinding.ID).Delete(&model.ApplicationGitOpsBinding{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Where("id IN ?", []string{dev.ID, prod.ID}).Delete(&model.Environment{})
		db.Unscoped().Where("id = ?", repo.ID).Delete(&model.GitLabRepo{})
	})

	svc := &ApplicationService{
		apps:           repository.NewApplicationRepository(db),
		gitlabs:        repository.NewGitLabRepoRepository(db),
		envs:           repository.NewEnvironmentRepository(db),
		gitopsBindings: repository.NewApplicationGitOpsBindingRepository(db),
	}

	gotProd, err := svc.ValuesImageRepositoryForEnv(context.Background(), app.ID, prod.ID)
	if err != nil {
		t.Fatalf("ValuesImageRepositoryForEnv(prod) 失败: %v", err)
	}
	wantProd := "harbor.prod.local/team/" + name
	if gotProd != wantProd {
		t.Fatalf("prod 环境镜像仓库期望 %q，实际 %q", wantProd, gotProd)
	}

	gotDev, err := svc.ValuesImageRepositoryForEnv(context.Background(), app.ID, dev.ID)
	if err != nil {
		t.Fatalf("ValuesImageRepositoryForEnv(dev) 失败: %v", err)
	}
	wantDev := "harbor.dev.local/team/" + name
	if gotDev != wantDev {
		t.Fatalf("dev 环境镜像仓库期望 %q，实际 %q", wantDev, gotDev)
	}
}
