package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// kustomizeTestGitServer 内存态 GitLab 模拟服务：完整支持 /branches/、/tree、/files/ 与带乐观锁的 /commits。
type kustomizeTestGitRepo struct {
	mu       sync.Mutex
	files    map[string]string
	versions map[string]string
	seq      int
	history  []map[string]any
}

func newKustomizeTestGitRepo(t *testing.T) (*httptest.Server, *kustomizeTestGitRepo) {
	t.Helper()
	r := &kustomizeTestGitRepo{
		files:    map[string]string{},
		versions: map[string]string{},
		seq:      1,
	}
	srv := httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(srv.Close)
	return srv, r
}

func (r *kustomizeTestGitRepo) seedDir(t *testing.T, envName, appName, namespace, image string, replicas int32) string {
	t.Helper()
	dir := kustomize.EnvAppDir(envName, appName)
	built, _, err := kustomize.BuildGreenfieldManifests(kustomize.GreenfieldInput{
		Header: kustomize.HeaderMeta{
			EnvName:      envName,
			Namespace:    namespace,
			AppName:      appName,
			WorkloadKind: model.WorkloadKindDeployment,
			WorkloadName: appName,
		},
		WorkloadName:    appName,
		TargetContainer: appName,
		InitialImage:    image,
		Replicas:        replicas,
		CPURequest:      "100m",
		MemoryRequest:   "128Mi",
		CPULimit:        "500m",
		MemoryLimit:     "1Gi",
	})
	if err != nil {
		t.Fatal(err)
	}
	r.setDirFiles(dir, built, "sha-init")
	return dir
}

func (r *kustomizeTestGitRepo) setDirFiles(dir string, files map[string]string, sha string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, content := range files {
		fp := path.Join(dir, name)
		r.files[fp] = content
		r.versions[fp] = sha
	}
}

func (r *kustomizeTestGitRepo) fileContent(fp string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.files[fp]
}

func (r *kustomizeTestGitRepo) commits() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]map[string]any(nil), r.history...)
}

func (r *kustomizeTestGitRepo) serve(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	unescaped, _ := url.PathUnescape(req.URL.EscapedPath())
	r.mu.Lock()
	defer r.mu.Unlock()

	switch {
	case req.Method == http.MethodGet && strings.Contains(unescaped, "/repository/branches/"):
		_, branch, _ := strings.Cut(unescaped, "/repository/branches/")
		_ = json.NewEncoder(w).Encode(map[string]any{"name": branch})

	case req.Method == http.MethodGet && strings.HasSuffix(unescaped, "/repository/tree"):
		if pg := req.URL.Query().Get("page"); pg != "" && pg != "1" {
			_ = json.NewEncoder(w).Encode([]map[string]string{})
			return
		}
		dir := strings.Trim(req.URL.Query().Get("path"), "/")
		prefix := dir
		if prefix != "" {
			prefix += "/"
		}
		keys := make([]string, 0, len(r.files))
		for k := range r.files {
			if prefix == "" || strings.HasPrefix(k, prefix) {
				rel := strings.TrimPrefix(k, prefix)
				if !strings.Contains(rel, "/") {
					keys = append(keys, k)
				}
			}
		}
		sort.Strings(keys)
		nodes := make([]map[string]string, 0, len(keys))
		for _, k := range keys {
			nodes = append(nodes, map[string]string{
				"type": "blob",
				"name": path.Base(k),
				"path": k,
			})
		}
		_ = json.NewEncoder(w).Encode(nodes)

	case req.Method == http.MethodGet && strings.Contains(unescaped, "/repository/files/"):
		_, fp, _ := strings.Cut(unescaped, "/repository/files/")
		body, ok := r.files[fp]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		ver := r.versions[fp]
		if ver == "" {
			ver = "sha-init"
		}
		_ = json.NewEncoder(w).Encode(gitlab.File{
			Content:      base64.StdEncoding.EncodeToString([]byte(body)),
			LastCommitID: ver,
			CommitID:     ver,
		})

	case req.Method == http.MethodPost && strings.HasSuffix(unescaped, "/repository/commits"):
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		actions, _ := body["actions"].([]any)
		if len(actions) == 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, raw := range actions {
			a, _ := raw.(map[string]any)
			act, _ := a["action"].(string)
			fp, _ := a["file_path"].(string)
			lastID, _ := a["last_commit_id"].(string)
			switch act {
			case "create":
				if _, exists := r.files[fp]; exists {
					w.WriteHeader(http.StatusConflict)
					return
				}
			case "update", "delete":
				curVer, exists := r.versions[fp]
				if !exists || (lastID != "" && lastID != curVer) {
					w.WriteHeader(http.StatusConflict)
					return
				}
			default:
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		r.seq++
		newSHA := "sha-commit-" + jsonInt(r.seq)
		for _, raw := range actions {
			a, _ := raw.(map[string]any)
			act, _ := a["action"].(string)
			fp, _ := a["file_path"].(string)
			if act == "delete" {
				delete(r.files, fp)
				delete(r.versions, fp)
				continue
			}
			enc, _ := a["content"].(string)
			content := enc
			if a["encoding"] == "base64" || enc != "" {
				if dec, err := base64.StdEncoding.DecodeString(enc); err == nil && a["encoding"] == "base64" {
					content = string(dec)
				} else if a["encoding"] == nil {
					if dec2, err2 := base64.StdEncoding.DecodeString(enc); err2 == nil && !strings.Contains(enc, "apiVersion") && !strings.Contains(enc, "kind:") {
						content = string(dec2)
					}
				}
			}
			r.files[fp] = content
			r.versions[fp] = newSHA
		}
		r.history = append(r.history, body)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"id": newSHA})

	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestNormalizeAndRenderGateApplicationValues(t *testing.T) {
	valid, _, err := kustomize.BuildGreenfieldManifests(kustomize.GreenfieldInput{
		Header: kustomize.HeaderMeta{
			EnvName:      "dev",
			Namespace:    "kr-local",
			AppName:      "office-bpm",
			WorkloadKind: model.WorkloadKindDeployment,
			WorkloadName: "office-bpm",
		},
		WorkloadName:    "office-bpm",
		TargetContainer: "office-bpm",
		InitialImage:    "harbor.local/team/office-bpm:v1",
		Replicas:        1,
	})
	if err != nil {
		t.Fatal(err)
	}
	norm, err := normalizeEnvAppFiles(valid)
	if err != nil {
		t.Fatalf("valid greenfield manifests rejected: %v", err)
	}
	if _, err := renderGate(norm); err != nil {
		t.Fatalf("renderGate rejected valid manifests: %v", err)
	}
	if _, err := normalizeEnvAppFiles(map[string]string{"kustomization.yaml": valid["kustomization.yaml"]}); err == nil {
		t.Fatal("missing deployment.yaml must be rejected")
	}
	if _, err := normalizeEnvAppFiles(map[string]string{
		"kustomization.yaml": valid["kustomization.yaml"],
		"deployment.yaml":    valid["deployment.yaml"],
		"../escape.yaml":     "foo: bar",
	}); err == nil {
		t.Fatal("path traversal filename must be rejected")
	}
	if _, err := renderGate(map[string]string{
		"kustomization.yaml": "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - missing.yaml\n",
		"deployment.yaml":    valid["deployment.yaml"],
	}); err == nil {
		t.Fatal("broken kustomization reference must fail renderGate")
	}
}

// 生产环境配置变更审批闭环：SaveValues 生成 pending_approval 单且零 GitLab 写入 →
// 审批通过进入执行时核验 BaseCommitSHA 乐观锁并原子落盘 PendingFiles 到 GitLab。
func TestProductionConfigChangeApprovalClosedLoop(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}, &model.Environment{},
		&model.ApplicationGitOpsBinding{}, &model.DeploymentRecord{}, &model.DeploymentApproval{}, &model.ApprovalStep{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	suffix := model.NewUUID()[:8]
	appName := "ut-prod-cfg-" + suffix
	envName := "prod-" + suffix

	gitSrv, gitRepo := newKustomizeTestGitRepo(t)
	dir := gitRepo.seedDir(t, envName, appName, appName+"-prod", "harbor.prod.local/team/"+appName+":v1", 2)

	argoSrv, argoState := newFakeArgoWriter(t, "v1", "Healthy", "Synced")
	argoManifest, err := argocd.RenderApplicationMap(argocd.ApplicationSpec{
		Kustomize:            true,
		Name:                 kustomize.ArgoCDApplicationName(appName, envName),
		Project:              envName,
		DestinationNamespace: appName + "-prod",
		DestinationServer:    "https://kubernetes.default.svc",
		RepoURL:              gitSrv.URL + "/team/config.git",
		TargetRevision:       "main",
		Path:                 dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	argoState.mu.Lock()
	argoState.save(kustomize.ArgoCDApplicationName(appName, envName), argoManifest)
	argoState.mu.Unlock()

	repo := model.GitLabRepo{Name: "ut-prod-cfg-repo-" + suffix, URL: gitSrv.URL + "/team/config.git", DefaultBranch: "main", Purpose: model.GitLabRepoPurposeTemplate, Token: "tok"}
	prod := model.Environment{
		Name:             envName,
		IsActive:         true,
		IsProduction:     true,
		RequireApproval:  true,
		DefaultApprovers: model.StringList{"ops-approver"},
		ArgoCDURL:        argoSrv.URL,
		K8sClusterURL:    "https://k8s.prod.local",
	}
	app := model.Application{Name: appName, CreatedBy: "admin"}
	for _, row := range []any{&repo, &prod, &app} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	binding := model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     prod.ID,
		Namespace:         appName + "-prod",
		RepoURL:           repo.URL,
		Revision:          "main",
		KustomizePath:     dir,
		WorkloadKind:      model.WorkloadKindDeployment,
		WorkloadName:      appName,
		TargetContainer:   appName,
		ArgoCDApplication: kustomize.ArgoCDApplicationName(appName, envName),
		Project:           envName,
		AutoSync:          true,
		SelfHeal:          true,
	}
	if err := db.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}

	appsRepo := repository.NewApplicationRepository(db)
	envsRepo := repository.NewEnvironmentRepository(db)
	deploysRepo := repository.NewDeploymentRepository(db)
	approvalsRepo := repository.NewApprovalRepository(db)
	bindingsRepo := repository.NewApplicationGitOpsBindingRepository(db)

	appSvc := &ApplicationService{
		apps:           appsRepo,
		gitlabs:        repository.NewGitLabRepoRepository(db),
		envs:           envsRepo,
		deploys:        deploysRepo,
		gitopsBindings: bindingsRepo,
		argo:           DefaultArgoCDClientFactory,
	}
	deploySvc := NewDeploymentService(appsRepo, envsRepo, deploysRepo, DefaultArgoCDClientFactory, approvalsRepo, nil, time.Hour)
	deploySvc.SetApplicationService(appSvc)
	deploySvc.SetPollingGate(func() bool { return false })
	appSvc.SetConfigChangeSubmitter(deploySvc)

	t.Cleanup(func() {
		waitUntil(t, 3*time.Second, func() bool {
			empty := true
			deploySvc.executing.Range(func(_, _ any) bool { empty = false; return false })
			return empty
		}, "config change background goroutines drained")
		db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.DeploymentRecord{})
		db.Unscoped().Where("id = ?", binding.ID).Delete(&model.ApplicationGitOpsBinding{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Where("id = ?", prod.ID).Delete(&model.Environment{})
		db.Unscoped().Where("id = ?", repo.ID).Delete(&model.GitLabRepo{})
	})

	// 1. GetValues：生产环境允许加载（不返回阻断性 read_only_reason），标记 RequiresApproval=true
	view, err := appSvc.GetValues(ctx, app.ID, prod.ID)
	if err != nil {
		t.Fatalf("GetValues failed: %v", err)
	}
	if !view.RequiresApproval || view.ReadOnlyReason != "" {
		t.Fatalf("prod GetValues should mark requires_approval=true without read_only_reason, got %+v", view)
	}

	// 2. SaveValues：修改副本数为 4，生成 pending_approval 配置变更单，绝不提前写 GitLab
	var four int32 = 4
	nextKust, _, _, err := kustomize.ApplyPatchUpdate(view.Files, kustomize.PatchUpdateRequest{
		Header: kustomize.HeaderMeta{
			EnvName:      envName,
			Namespace:    binding.Namespace,
			AppName:      appName,
			WorkloadKind: model.WorkloadKindDeployment,
			WorkloadName: appName,
		},
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    appName,
		TargetContainer: appName,
		Replicas:        &four,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := appSvc.SaveValues(ctx, app.ID, SaveApplicationValues{
		Content:       nextKust,
		BaseCommitSHA: view.LastCommitID,
		Message:       "scale prod replicas to 4",
	}, "alice", prod.ID)
	if err != nil {
		t.Fatalf("SaveValues in prod failed: %v", err)
	}
	if !res.PendingApproval || res.DeploymentID == "" || res.CommitID != "" || !strings.Contains(res.RenderedDiff, "replicas: 4") {
		t.Fatalf("unexpected ConfigChangeResult: %+v", res)
	}
	if len(gitRepo.commits()) != 0 {
		t.Fatalf("must NOT write GitLab before approval, got %d commits", len(gitRepo.commits()))
	}

	rec, err := deploysRepo.FindByID(ctx, res.DeploymentID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != model.DeploymentStatusPendingApproval || rec.ChangeType != model.DeploymentChangeTypeConfig ||
		len(rec.PendingFiles) == 0 || rec.BaseCommitSHA != view.LastCommitID {
		t.Fatalf("unexpected pending config deployment record: %+v", rec)
	}

	// 3. 审批通过并执行：校验 BaseCommitSHA 乐观锁未冲突后原子提交 PendingFiles 到 GitLab
	reviewer := seedApprovalActor(t, db, "ops-approver", model.RoleOps)
	if approved, err := approvalsRepo.ApproveTx(ctx, rec.ID, reviewer.ID, "LGTM"); err != nil || !approved {
		t.Fatalf("approve failed: approved=%v err=%v", approved, err)
	}
	if _, err := deploySvc.ExecuteApprovedDeployment(ctx, rec.ID); err != nil {
		t.Fatalf("ExecuteApprovedDeployment failed: %v", err)
	}
	waitForBackgroundChain(t, deploySvc, rec.ID)

	if len(gitRepo.commits()) != 1 {
		t.Fatalf("expected 1 atomic GitLab commit after approval, got %d", len(gitRepo.commits()))
	}
	afterRec, err := deploysRepo.FindByID(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterRec.GitCommitSHA == "" || afterRec.AppliedAt == nil {
		t.Fatalf("expected GitCommitSHA and AppliedAt populated after execution: %+v", afterRec)
	}
	if !strings.Contains(gitRepo.fileContent(path.Join(dir, "kustomization.yaml")), "replicas: 4") {
		t.Fatalf("committed kustomization.yaml missing replicas: 4:\n%s", gitRepo.fileContent(path.Join(dir, "kustomization.yaml")))
	}
}

// P0-10：跨环境多绑定应用调用 ValuesImageRepositoryForEnv 时，应按目标环境从
// application_gitops_bindings 读取对应环境的 Kustomize 目录，而不是回落到主绑定环境。
func TestValuesImageRepositoryForEnvUsesTargetBinding(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	suffix := model.NewUUID()[:8]
	name := "ut-env-repo-" + suffix
	gitSrv, gitRepo := newKustomizeTestGitRepo(t)

	repo := model.GitLabRepo{Name: "ut-env-repo-" + suffix, URL: gitSrv.URL + "/team/config.git", DefaultBranch: "main", Purpose: model.GitLabRepoPurposeTemplate, Token: "tok"}
	dev := model.Environment{Name: name + "-dev", IsActive: true}
	prod := model.Environment{Name: name + "-prod", IsActive: true, IsProduction: true}
	for _, target := range []any{&repo, &dev, &prod} {
		if err := db.Create(target).Error; err != nil {
			t.Fatal(err)
		}
	}
	devDir := gitRepo.seedDir(t, dev.Name, name, name+"-dev", "harbor.dev.local/team/"+name+":v1", 1)
	prodDir := gitRepo.seedDir(t, prod.Name, name, name+"-prod", "harbor.prod.local/team/"+name+":v1", 2)

	app := model.Application{
		Name:      name,
		CreatedBy: "admin",
		GitOps: &model.GitOpsBinding{
			RepoURL:       repo.URL,
			Revision:      "main",
			KustomizePath: devDir,
			ValuesPath:    devDir + "/kustomization.yaml",
			EnvironmentID: dev.ID,
			Namespace:     name + "-dev",
		},
	}
	if err := db.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	devBinding := model.ApplicationGitOpsBinding{
		ApplicationID:   app.ID,
		EnvironmentID:   dev.ID,
		RepoURL:         repo.URL,
		Revision:        "main",
		KustomizePath:   devDir,
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    name,
		TargetContainer: name,
		Namespace:       name + "-dev",
	}
	prodBinding := model.ApplicationGitOpsBinding{
		ApplicationID:   app.ID,
		EnvironmentID:   prod.ID,
		RepoURL:         repo.URL,
		Revision:        "main",
		KustomizePath:   prodDir,
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    name,
		TargetContainer: name,
		Namespace:       name + "-prod",
	}
	for _, b := range []*model.ApplicationGitOpsBinding{&devBinding, &prodBinding} {
		if err := db.Create(b).Error; err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationGitOpsBinding{})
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
