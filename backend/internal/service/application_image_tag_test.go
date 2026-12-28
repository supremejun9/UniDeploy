package service

import (
	"context"
	"encoding/base64"
	"errors"
	"path"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func newImageTagFixture(t *testing.T) (*ApplicationService, *model.Application, model.DeploymentTarget, *kustomizeTestGitRepo) {
	t.Helper()
	db := testServiceDB(t)
	tx := db.Begin()
	t.Cleanup(func() { tx.Rollback() })

	gitSrv, gitRepo := newKustomizeTestGitRepo(t)
	dir := kustomize.EnvAppDir("dev", "office-bpm")
	header := kustomize.HeaderMeta{
		EnvName:      "dev",
		Namespace:    "kr-local",
		AppName:      "office-bpm",
		WorkloadKind: model.WorkloadKindDeployment,
		WorkloadName: "office-bpm",
	}
	files, _, err := kustomize.BuildGreenfieldManifests(kustomize.GreenfieldInput{
		Header:          header,
		WorkloadName:    "office-bpm",
		TargetContainer: "office-bpm",
		InitialImage:    "example.com/office-bpm:current",
		Replicas:        2,
		CPURequest:      "100m",
		CPULimit:        "500m",
	})
	if err != nil {
		t.Fatal(err)
	}
	// 构造含 sidecar 容器的基线 Deployment，验证仅覆盖 TargetContainer 的 image
	var r2 int32 = 2
	_, depWithSidecar, _, err := kustomize.SanitizeDeployment(&appsv1.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{Name: "office-bpm", Namespace: "kr-local", Labels: map[string]string{"app": "office-bpm"}},
		Spec: appsv1.DeploymentSpec{
			Replicas: &r2,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "office-bpm"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "office-bpm"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "office-bpm", Image: "example.com/office-bpm:current"},
						{Name: "sidecar", Image: "example.com/sidecar:current"},
					},
				},
			},
		},
	}, header)
	if err != nil {
		t.Fatal(err)
	}
	files["deployment.yaml"] = depWithSidecar
	gitRepo.setDirFiles(dir, files, "file-sha")

	repo := model.GitLabRepo{
		Name:          "image-tag-config",
		URL:           gitSrv.URL + "/team/config.git",
		Purpose:       model.GitLabRepoPurposeTemplate,
		Token:         "fixture-token",
		DefaultBranch: "master",
	}
	if err := tx.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	app := model.Application{Name: "office-bpm", CreatedBy: "admin"}
	if err := tx.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	target := model.DeploymentTarget{
		RepoURL:         repo.URL,
		Revision:        "master",
		Path:            dir,
		ValuesPath:      path.Join(dir, "kustomization.yaml"),
		Namespace:       "kr-local",
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    "office-bpm",
		TargetContainer: "office-bpm",
	}
	svc := &ApplicationService{
		apps:    repository.NewApplicationRepository(tx),
		gitlabs: repository.NewGitLabRepoRepository(tx),
	}
	return svc, &app, target, gitRepo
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
		t.Fatalf("wrong file path: got %v, want %s", action["file_path"], wantPath)
	}
	if action["last_commit_id"] == "" {
		t.Fatalf("optimistic lock missing: %v", action)
	}
	enc, _ := action["content"].(string)
	if aEnc, _ := action["encoding"].(string); aEnc == "base64" {
		raw, _ := base64.StdEncoding.DecodeString(enc)
		return string(raw)
	}
	return enc
}

func committedValuesTag(t *testing.T, commits []map[string]any, valuesPath, want, notWant string) {
	t.Helper()
	if len(commits) != 1 {
		t.Fatalf("expected exactly 1 kustomization commit, got %d", len(commits))
	}
	content := commitContentOf(t, commits[0], valuesPath)
	if !strings.Contains(content, want) || (notWant != "" && strings.Contains(content, notWant)) {
		t.Fatalf("committed kustomization should contain %q without %q:\n%s", want, notWant, content)
	}
}

// 部署镜像写入：kustomization.yaml Strategic Merge Patch 仅覆盖目标容器镜像，保留基线 deployment.yaml 与 sidecar
func TestCommitImageTagUpdatesKustomizationPatch(t *testing.T) {
	svc, app, target, gitRepo := newImageTagFixture(t)

	committed, err := svc.CommitImageTag(context.Background(), app.ID, target, "v2", "admin", "dep-1", nil)
	if err != nil || !committed {
		t.Fatalf("commit image tag: committed=%v err=%v", committed, err)
	}
	commits := gitRepo.commits()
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
	content := commitContentOf(t, commit, "envs/dev/office-bpm/kustomization.yaml")
	if !strings.Contains(content, "example.com/office-bpm:v2") {
		t.Fatalf("committed kustomization missing target image:\n%s", content)
	}
	// 基线 deployment.yaml 中的 sidecar 保持原样且渲染无误
	rendered, err := kustomize.InspectManifests(map[string]string{
		"kustomization.yaml": content,
		"deployment.yaml":    gitRepo.fileContent("envs/dev/office-bpm/deployment.yaml"),
	}, "office-bpm", "office-bpm")
	if err != nil {
		t.Fatalf("rendered kustomize failed: %v", err)
	}
	if rendered.Image != "example.com/office-bpm:v2" || rendered.Replicas != 2 || !strings.Contains(rendered.RenderedYAML, "example.com/sidecar:current") {
		t.Fatalf("unexpected rendered summary: image=%s replicas=%d\n%s", rendered.Image, rendered.Replicas, rendered.RenderedYAML)
	}
}

func TestCommitImageTagRejectedBeforeCommit(t *testing.T) {
	svc, app, target, gitRepo := newImageTagFixture(t)
	drift := errors.New("original application changed")
	checks := 0
	committed, err := svc.CommitImageTag(context.Background(), app.ID, target, "v2", "admin", "dep-1", func(context.Context) error {
		checks++
		return drift
	})
	if !errors.Is(err, drift) || committed || checks != 1 || len(gitRepo.commits()) != 0 {
		t.Fatalf("rejected evidence must not commit: committed=%v checks=%d writes=%d err=%v", committed, checks, len(gitRepo.commits()), err)
	}
}

// tag 已是目标值时默认 no-op；非生产同名 Tag 重发（restartOnSameTag=true）自动写入新 restartedAt 触发滚动
func TestCommitImageTagNoOpAndSameTagRestart(t *testing.T) {
	svc, app, target, gitRepo := newImageTagFixture(t)

	committed, err := svc.CommitImageTag(context.Background(), app.ID, target, "current", "admin", "dep-1", nil)
	if err != nil || committed || len(gitRepo.commits()) != 0 {
		t.Fatalf("expected no-op when tag matches and restartOnSameTag=false: committed=%v commits=%d err=%v", committed, len(gitRepo.commits()), err)
	}

	committed, sha, err := svc.CommitImageTagForDeploy(context.Background(), app.ID, target, "current", "admin", "dep-2", true, false)
	if err != nil || !committed || sha == "" || len(gitRepo.commits()) != 1 {
		t.Fatalf("expected non-prod same-tag deploy to write restartedAt: committed=%v sha=%q err=%v", committed, sha, err)
	}
	content := commitContentOf(t, gitRepo.commits()[0], "envs/dev/office-bpm/kustomization.yaml")
	if !strings.Contains(content, "kubectl.kubernetes.io/restartedAt") {
		t.Fatalf("expected restartedAt annotation in kustomization.yaml:\n%s", content)
	}
}

// 支持 tag@sha256:... 不可变镜像摘要引用
func TestCommitImageTagSupportsDigestRef(t *testing.T) {
	svc, app, target, gitRepo := newImageTagFixture(t)
	tagWithDigest := "v2.1.0@sha256:" + strings.Repeat("d", 64)
	committed, err := svc.CommitImageTag(context.Background(), app.ID, target, tagWithDigest, "admin", "dep-digest", nil)
	if err != nil || !committed {
		t.Fatalf("commit digest image tag failed: committed=%v err=%v", committed, err)
	}
	content := commitContentOf(t, gitRepo.commits()[0], "envs/dev/office-bpm/kustomization.yaml")
	if !strings.Contains(content, "example.com/office-bpm:"+tagWithDigest) {
		t.Fatalf("digest image not written:\n%s", content)
	}
}

// 流水线构建产物切换了新镜像仓库（如从存量 dist 迁移至 uat）时，Kustomize 补丁自动更新目标仓库并保留基线 deployment.yaml
func TestCommitImageTagSupportsRepositoryOverride(t *testing.T) {
	svc, app, target, gitRepo := newImageTagFixture(t)
	target.ImageRepository = "registry.example.com/uat/office-bpm"
	committed, err := svc.CommitImageTag(context.Background(), app.ID, target, "v3.0.0", "admin", "dep-repo-switch", nil)
	if err != nil || !committed {
		t.Fatalf("commit with image repository override failed: committed=%v err=%v", committed, err)
	}
	content := commitContentOf(t, gitRepo.commits()[0], "envs/dev/office-bpm/kustomization.yaml")
	if !strings.Contains(content, "registry.example.com/uat/office-bpm:v3.0.0") {
		t.Fatalf("expected new repo image in kustomization.yaml, got:\n%s", content)
	}
}
