package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// imageTagGitServer 假 GitLab：GET 返回 fileContent，POST /repository/commits
// 记录提交体（含 branch/message/actions），其余请求视为异常
func imageTagGitServer(t *testing.T, fileContent string, commits *[]map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p, _ := url.PathUnescape(r.URL.EscapedPath())
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/repository/commits"):
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode commit body: %v", err)
				w.WriteHeader(400)
				return
			}
			*commits = append(*commits, body)
			_, _ = w.Write([]byte(`{}`))
		case strings.Contains(p, "/repository/files/"):
			_ = json.NewEncoder(w).Encode(gitlab.File{
				Content:      base64.StdEncoding.EncodeToString([]byte(fileContent)),
				LastCommitID: "file-sha",
				CommitID:     "repo-sha",
			})
		default:
			t.Errorf("unexpected git request: %s %s", r.Method, p)
			w.WriteHeader(404)
		}
	}))
}

func newImageTagApp(t *testing.T, gitURL string) (*ApplicationService, *model.Application) {
	t.Helper()
	db := testServiceDB(t)
	tx := db.Begin()
	t.Cleanup(func() { tx.Rollback() })
	repo := model.GitLabRepo{Name: "image-tag-config", URL: gitURL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
	if err := tx.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	app := model.Application{Name: "office-bpm", CreatedBy: "admin", Takeover: &model.TakeoverBinding{Status: "registered", RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/office-bpm/values.yaml", Namespace: "kr-local"}}
	if err := tx.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	return &ApplicationService{apps: repository.NewApplicationRepository(tx), gitlabs: repository.NewGitLabRepoRepository(tx)}, &app
}

func imageTagTarget(app *model.Application) model.DeploymentTarget {
	b := app.Takeover
	return model.DeploymentTarget{RepoURL: b.RepoURL, Revision: b.Revision, Path: b.ChartPath, ValuesPath: b.ValuesPath, Namespace: b.Namespace}
}

func commitActionOf(t *testing.T, commit map[string]any) map[string]any {
	t.Helper()
	actions, _ := commit["actions"].([]any)
	if len(actions) != 1 {
		t.Fatalf("expected single action, got %d", len(actions))
	}
	action, _ := actions[0].(map[string]any)
	return action
}

func commitContentOf(t *testing.T, commit map[string]any, wantPath string) string {
	t.Helper()
	action := commitActionOf(t, commit)
	if action["file_path"] != wantPath {
		t.Fatalf("wrong file path: %v", action["file_path"])
	}
	if action["last_commit_id"] == "" {
		t.Fatalf("optimistic lock missing: %v", action)
	}
	raw, _ := base64.StdEncoding.DecodeString(action["content"].(string))
	return string(raw)
}

// gitCommitsHandler 假 GitLab 的提交分支：记录 POST /repository/commits 请求体
func gitCommitsHandler(t *testing.T, commits *[]map[string]any, r *http.Request, p string, w http.ResponseWriter) bool {
	if r.Method == http.MethodPost && strings.HasSuffix(p, "/repository/commits") {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode commit body: %v", err)
			w.WriteHeader(400)
			return true
		}
		*commits = append(*commits, body)
		_, _ = w.Write([]byte(`{}`))
		return true
	}
	return false
}

func committedValuesTag(t *testing.T, commits []map[string]any, valuesPath, want, notWant string) {
	t.Helper()
	if len(commits) != 1 {
		t.Fatalf("expected exactly 1 values commit, got %d", len(commits))
	}
	content := commitContentOf(t, commits[0], valuesPath)
	if !strings.Contains(content, want) || strings.Contains(content, notWant) {
		t.Fatalf("committed values should contain %q without %q:\n%s", want, notWant, content)
	}
}

// 部署成功后 values 文件双写：image.tag 更新为新版本，注释/键序/其余字段原样保留
func TestCommitImageTagUpdatesValuesFile(t *testing.T) {
	var commits []map[string]any
	server := imageTagGitServer(t, configFixture, &commits)
	t.Cleanup(server.Close)
	svc, app := newImageTagApp(t, server.URL)

	committed, err := svc.CommitImageTag(context.Background(), app.ID, imageTagTarget(app), "v2", "admin", "dep-1", nil)
	if err != nil || !committed {
		t.Fatalf("commit image tag: committed=%v err=%v", committed, err)
	}
	if len(commits) != 1 {
		t.Fatalf("expected 1 commit, got %d", len(commits))
	}
	commit := commits[0]
	if commit["branch"] != "master" {
		t.Fatalf("wrong branch: %v", commit["branch"])
	}
	if commitActionOf(t, commit)["last_commit_id"] != "file-sha" {
		t.Fatalf("optimistic lock must pass through file version")
	}
	msg, _ := commit["commit_message"].(string)
	if !strings.Contains(msg, "office-bpm") || !strings.Contains(msg, "v2") || !strings.Contains(msg, "dep-1") || !strings.Contains(msg, "admin") {
		t.Fatalf("commit message missing context: %q", msg)
	}
	content := commitContentOf(t, commit, "apps/office-bpm/values.yaml")
	for _, want := range []string{
		"# retained comment",                 // 文件头注释保留
		"repository: example.com/office-bpm", // 仓库地址不变
		"tag: v2",                            // tag 更新
		"replicas: 0 # scaled down",          // 行内注释保留
		"image: example.com/sidecar:current", // sidecar 不受影响
		"cpu: 500m # CPU comment",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("committed values lost %q:\n%s", want, content)
		}
	}
	if strings.Contains(content, "tag: current") {
		t.Fatalf("old tag still present:\n%s", content)
	}
}

func TestCommitImageTagRejectedBeforeCommit(t *testing.T) {
	var commits []map[string]any
	server := imageTagGitServer(t, configFixture, &commits)
	t.Cleanup(server.Close)
	svc, app := newImageTagApp(t, server.URL)
	drift := errors.New("original application changed")
	checks := 0
	committed, err := svc.CommitImageTag(context.Background(), app.ID, imageTagTarget(app), "v2", "admin", "dep-1", func(context.Context) error {
		checks++
		return drift
	})
	if !errors.Is(err, drift) || committed || checks != 1 || len(commits) != 0 {
		t.Fatalf("rejected evidence must not commit: committed=%v checks=%d writes=%d err=%v", committed, checks, len(commits), err)
	}
}

// tag 已是目标值时 no-op：不发提交
func TestCommitImageTagNoOpWhenTagMatches(t *testing.T) {
	var commits []map[string]any
	server := imageTagGitServer(t, configFixture, &commits)
	t.Cleanup(server.Close)
	svc, app := newImageTagApp(t, server.URL)

	committed, err := svc.CommitImageTag(context.Background(), app.ID, imageTagTarget(app), "current", "admin", "dep-1", nil)
	if err != nil || committed {
		t.Fatalf("expected no-op: committed=%v err=%v", committed, err)
	}
	if len(commits) != 0 {
		t.Fatalf("no-op must not commit: %d", len(commits))
	}
}

// 整串镜像结构（容器 image 标量）：改写 tag 段，仓库地址保留
func TestCommitImageTagScalarContainerForm(t *testing.T) {
	content := "app:\n  name: office-bpm\n  namespace: kr-local\nreplicas: 1\ncontainers:\n  - name: office-bpm\n    image: example.com/office-bpm:1.0.0\n"
	var commits []map[string]any
	server := imageTagGitServer(t, content, &commits)
	t.Cleanup(server.Close)
	svc, app := newImageTagApp(t, server.URL)

	committed, err := svc.CommitImageTag(context.Background(), app.ID, imageTagTarget(app), "v2", "admin", "dep-1", nil)
	if err != nil || !committed {
		t.Fatalf("commit image tag: committed=%v err=%v", committed, err)
	}
	got := commitContentOf(t, commits[0], "apps/office-bpm/values.yaml")
	if !strings.Contains(got, "image: example.com/office-bpm:v2") {
		t.Fatalf("scalar image not rewritten:\n%s", got)
	}
	if strings.Contains(got, "1.0.0") {
		t.Fatalf("old version still present:\n%s", got)
	}
}
