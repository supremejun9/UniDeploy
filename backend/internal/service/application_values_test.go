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
	if !strings.Contains(values.ReadOnlyReason, "生产环境未开启部署审批") {
		t.Fatalf("读取接口应返回生产只读原因，实际: %q", values.ReadOnlyReason)
	}
}
