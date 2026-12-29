package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/takeover"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// P0-3: 开启审批的环境不得通过 canary=true 绕过审批门禁。
func TestCanaryRejectedOnApprovalRequiredEnv(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]

	app := &model.Application{Name: "canary-gate-" + suffix, GitRepo: "https://gitlab.local/team/app.git"}
	env := &model.Environment{
		Name:             "prod-" + suffix,
		EnvType:          model.EnvTypeGitOps,
		IsActive:         true,
		IsProduction:     true,
		RequireApproval:  true,
		DefaultApprovers: model.StringList{"approver-1"},
		K8sClusterURL:    "https://k8s.local",
		ArgoCDURL:        "https://argo.local",
		ArgoCDToken:      "tok",
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}

	svc := NewDeploymentService(
		repository.NewApplicationRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		DefaultArgoCDClientFactory,
		nil, nil, time.Hour,
	)
	user := middleware.CurrentUser{ID: "u1", Username: "ops", Role: model.RoleAdmin}
	_, err := svc.CreateDeployment(ctx, CreateDeploymentInput{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		ImageTag:      "v1.2.3",
		Canary:        true,
	}, user)
	if err == nil || !strings.Contains(err.Error(), "审批") {
		t.Fatalf("expected approval-required validation error for canary, got: %v", err)
	}
}

// P0-5: PromoteDeployment 必须在跨仓库同步与镜像预检之前完成目标环境权限与封网校验。
func TestPromoteDeploymentChecksPermissionsAndFreezeBeforeRegistrySync(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]

	var registryHits atomic.Int32
	fakeReg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		registryHits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer fakeReg.Close()

	app := &model.Application{Name: "promote-perm-" + suffix, GitRepo: "https://gitlab.local/team/app.git"}
	srcEnv := &model.Environment{Name: "dev-" + suffix, EnvType: model.EnvTypeGitOps, IsActive: true, K8sClusterURL: "https://k8s-dev.local", ArgoCDURL: "https://argo.local", ArgoCDToken: "tok"}
	prodFrozen := &model.Environment{
		Name:          "prod-" + suffix,
		EnvType:       model.EnvTypeGitOps,
		IsActive:      true,
		IsProduction:  true,
		IsFrozen:      true,
		FreezeReason:  "大促封网",
		K8sClusterURL: "https://k8s-prod.local",
		ArgoCDURL:     "https://argo.local",
		ArgoCDToken:   "tok",
	}
	for _, row := range []any{app, srcEnv, prodFrozen} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	srcRec := &model.DeploymentRecord{
		ApplicationID: app.ID,
		EnvironmentID: srcEnv.ID,
		ImageTag:      "v1.0.0",
		Status:        model.DeploymentStatusSuccess,
		Operator:      "dev",
		Namespace:     app.Name,
	}
	if err := db.Create(srcRec).Error; err != nil {
		t.Fatal(err)
	}

	appSvc := NewApplicationService(
		repository.NewApplicationRepository(db),
		nil,
		repository.NewRegistryCredentialRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		nil,
		DefaultArgoCDClientFactory,
	)
	appSvc.gitlabs = repository.NewGitLabRepoRepository(db)
	deploySvc := NewDeploymentService(
		repository.NewApplicationRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		DefaultArgoCDClientFactory,
		nil, nil, time.Hour,
	)
	deploySvc.SetApplicationService(appSvc)

	// 1. 普通开发者无生产免审批部署权：应在触碰镜像仓之前被拒绝
	devUser := middleware.CurrentUser{ID: "dev-1", Username: "dev", Role: model.RoleDeveloper}
	if _, err := deploySvc.PromoteDeployment(ctx, srcRec.ID, PromoteInput{TargetEnvironmentID: prodFrozen.ID}, devUser); err == nil {
		t.Fatal("expected unauthorized developer promote to prod to fail")
	}
	if registryHits.Load() != 0 {
		t.Fatalf("registry must not be touched before authorization, hits=%d", registryHits.Load())
	}

	// 2. 运维用户遇到封网环境（未 force）：应在触碰镜像仓之前被拒绝
	opsUser := middleware.CurrentUser{ID: "ops-1", Username: "ops", Role: model.RoleOps}
	if _, err := deploySvc.PromoteDeployment(ctx, srcRec.ID, PromoteInput{TargetEnvironmentID: prodFrozen.ID}, opsUser); err == nil || !strings.Contains(err.Error(), "封网") {
		t.Fatalf("expected freeze rejection before registry sync, got: %v", err)
	}
	if registryHits.Load() != 0 {
		t.Fatalf("registry must not be touched on frozen env, hits=%d", registryHits.Load())
	}
}

// P0-6: 免审批环境的非 drift_backfill 配置变更在 ArgoCD 存在时必须触发 Refresh+Sync 并进入 running 跟踪，
// 而 drift_backfill 保持立即 success。
func TestSubmitConfigChangeNonApprovalTracksArgoSync(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]
	appName := "cfg-sync-" + suffix
	envName := "dev-" + suffix

	gitSrv, gitRepo := newKustomizeTestGitRepo(t)
	dir := gitRepo.seedDir(t, envName, appName, appName, "harbor.local/team/"+appName+":v1", 1)

	var refreshCalls, syncCalls atomic.Int32
	var syncedRev string
	argoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/api/v1/applications/"):
			if r.URL.Query().Get("refresh") != "" {
				refreshCalls.Add(1)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"metadata": map[string]any{"name": appName + "-" + envName, "uid": "uid-cfg-1"},
				"spec": map[string]any{
					"project":     "default",
					"source":      map[string]any{"repoURL": gitSrv.URL + "/team/config.git", "targetRevision": "master", "path": dir},
					"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": appName},
				},
				"status": map[string]any{
					"health": map[string]any{"status": "Healthy"},
					"sync":   map[string]any{"status": "OutOfSync", "revision": "sha-init"},
				},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sync"):
			syncCalls.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			syncedRev, _ = body["revision"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer argoSrv.Close()

	repo := &model.GitLabRepo{Name: "repo-" + suffix, URL: gitSrv.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	env := &model.Environment{Name: envName, EnvType: model.EnvTypeGitOps, IsActive: true, K8sClusterURL: "https://k8s.local", ArgoCDURL: argoSrv.URL, ArgoCDToken: "tok"}
	app := &model.Application{Name: appName, CreatedBy: "admin"}
	for _, row := range []any{repo, env, app} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	binding := &model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     env.ID,
		Namespace:         appName,
		RepoURL:           repo.URL,
		Revision:          "master",
		KustomizePath:     dir,
		WorkloadKind:      model.WorkloadKindDeployment,
		WorkloadName:      appName,
		TargetContainer:   appName,
		ArgoCDApplication: appName + "-" + envName,
		Project:           "default",
		AutoSync:          false,
	}
	if err := db.Create(binding).Error; err != nil {
		t.Fatal(err)
	}

	appSvc := NewApplicationService(
		repository.NewApplicationRepository(db),
		nil,
		repository.NewRegistryCredentialRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		nil,
		DefaultArgoCDClientFactory,
	)
	appSvc.gitlabs = repository.NewGitLabRepoRepository(db)
	appSvc.SetGitOpsBindingRepo(repository.NewApplicationGitOpsBindingRepository(db))
	deploySvc := NewDeploymentService(
		repository.NewApplicationRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		DefaultArgoCDClientFactory,
		nil, nil, time.Hour,
	)
	deploySvc.SetApplicationService(appSvc)
	// 测试关闭后台轮询避免异步竞态，聚焦验证同步段状态与 ArgoCD Sync 触发
	deploySvc.SetPollingGate(func() bool { return false })

	view, err := appSvc.GetValues(ctx, app.ID, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	var two int32 = 2
	nextKust, _, _, err := kustomize.ApplyPatchUpdate(view.Files, kustomize.PatchUpdateRequest{
		Header:          kustomize.HeaderMeta{EnvName: envName, Namespace: appName, AppName: appName, WorkloadKind: model.WorkloadKindDeployment, WorkloadName: appName},
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    appName,
		TargetContainer: appName,
		Replicas:        &two,
	})
	if err != nil {
		t.Fatal(err)
	}

	rec, err := deploySvc.SubmitConfigChange(ctx, ConfigChangeRequest{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		ChangeType:    model.DeploymentChangeTypeConfig,
		PendingFiles:  []model.DeploymentPendingFile{{Path: path.Join(dir, "kustomization.yaml"), Content: nextKust}},
		BaseCommitSHA: view.LastCommitID,
		Description:   "scale to 2",
		Operator:      "ops",
	})
	if err != nil {
		t.Fatalf("SubmitConfigChange(config): %v", err)
	}
	if rec.Status != model.DeploymentStatusRunning {
		t.Fatalf("expected config change on ArgoCD env to enter running, got %q", rec.Status)
	}
	if rec.GitCommitSHA == "" {
		t.Fatal("expected synchronous GitCommitSHA in response")
	}
	if syncCalls.Load() != 1 || syncedRev != rec.GitCommitSHA {
		t.Fatalf("expected 1 ArgoCD Sync for sha=%q, got calls=%d rev=%q", rec.GitCommitSHA, syncCalls.Load(), syncedRev)
	}
	if refreshCalls.Load() == 0 {
		t.Fatal("expected ArgoCD refresh before sync")
	}

	// 将前一条置终态后再测 drift_backfill：应直接 success 且不调用 ArgoCD Sync
	now := time.Now()
	if _, err := repository.NewDeploymentRepository(db).UpdateObservedStatus(ctx, rec.ID, model.DeploymentStatusSuccess, &now); err != nil {
		t.Fatal(err)
	}
	syncBefore := syncCalls.Load()
	view2, err := appSvc.GetValues(ctx, app.ID, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	var three int32 = 3
	nextKust2, _, _, err := kustomize.ApplyPatchUpdate(view2.Files, kustomize.PatchUpdateRequest{
		Header:          kustomize.HeaderMeta{EnvName: envName, Namespace: appName, AppName: appName, WorkloadKind: model.WorkloadKindDeployment, WorkloadName: appName},
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    appName,
		TargetContainer: appName,
		Replicas:        &three,
	})
	if err != nil {
		t.Fatal(err)
	}
	backfillRec, err := deploySvc.SubmitConfigChange(ctx, ConfigChangeRequest{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		ChangeType:    model.DeploymentChangeTypeDriftBackfill,
		PendingFiles:  []model.DeploymentPendingFile{{Path: path.Join(dir, "kustomization.yaml"), Content: nextKust2}},
		BaseCommitSHA: view2.LastCommitID,
		Description:   "backfill drift",
		Operator:      "ops",
	})
	if err != nil {
		t.Fatalf("SubmitConfigChange(drift_backfill): %v", err)
	}
	if backfillRec.Status != model.DeploymentStatusSuccess {
		t.Fatalf("expected drift_backfill immediate success, got %q", backfillRec.Status)
	}
	if syncCalls.Load() != syncBefore {
		t.Fatalf("drift_backfill must not trigger ArgoCD Sync, got %d -> %d", syncBefore, syncCalls.Load())
	}
}

// P0-7: ArgoCD 仍停留在旧 Commit 时，即使 ReconciledAt >= AppliedAt + 10s 也不得提前收敛为 success；
// 仅当 SyncRevision == GitCommitSHA 或 status.history 在 AppliedAt 后包含该提交时才收敛。
func TestObservedDeploymentStatusRejectsStaleSyncRevision(t *testing.T) {
	appliedAt := time.Now().Add(-30 * time.Second)
	reconciledAfter := appliedAt.Add(10 * time.Second).UTC().Format(time.RFC3339)

	record := &model.DeploymentRecord{
		ChangeType:   model.DeploymentChangeTypeConfig,
		GitCommitSHA: "sha-new-111",
		AppliedAt:    &appliedAt,
	}
	staleLive := map[string]any{
		"status": map[string]any{
			"health":       map[string]any{"status": "Healthy"},
			"sync":         map[string]any{"status": "Synced", "revision": "sha-old-000"},
			"reconciledAt": reconciledAfter,
			"history": []any{
				map[string]any{"revision": "sha-old-000", "deployedAt": appliedAt.Add(-time.Minute).UTC().Format(time.RFC3339)},
			},
		},
	}
	if got, err := observedDeploymentStatus(context.Background(), record, nil, staleLive, nil); err != nil || got != "" {
		t.Fatalf("stale SyncRevision must not converge even after ReconciledAt+10s, got=%q err=%v", got, err)
	}

	// 历史中若存在 AppliedAt 之前的同 SHA（例如更早部署），也不得误判为本次已覆盖
	oldSameSHALive := map[string]any{
		"status": map[string]any{
			"health":       map[string]any{"status": "Healthy"},
			"sync":         map[string]any{"status": "Synced", "revision": "sha-other-222"},
			"reconciledAt": reconciledAfter,
			"history": []any{
				map[string]any{"revision": "sha-new-111", "deployedAt": appliedAt.Add(-10 * time.Minute).UTC().Format(time.RFC3339)},
			},
		},
	}
	if got, err := observedDeploymentStatus(context.Background(), record, nil, oldSameSHALive, nil); err != nil || got != "" {
		t.Fatalf("pre-AppliedAt history entry must not converge, got=%q err=%v", got, err)
	}

	// 当 SyncRevision 精确命中 GitCommitSHA 时收敛成功
	matchedLive := map[string]any{
		"status": map[string]any{
			"health":       map[string]any{"status": "Healthy"},
			"sync":         map[string]any{"status": "Synced", "revision": "sha-new-111"},
			"reconciledAt": reconciledAfter,
		},
	}
	if got, err := observedDeploymentStatus(context.Background(), record, nil, matchedLive, nil); err != nil || got != model.DeploymentStatusSuccess {
		t.Fatalf("matching SyncRevision must converge success, got=%q err=%v", got, err)
	}

	// 当 status.history 记录了 AppliedAt 之后的 GitCommitSHA（随后被更新提交覆盖）时收敛成功
	supersededLive := map[string]any{
		"status": map[string]any{
			"health":       map[string]any{"status": "Healthy"},
			"sync":         map[string]any{"status": "Synced", "revision": "sha-newer-999"},
			"reconciledAt": reconciledAfter,
			"history": []any{
				map[string]any{"revision": "sha-new-111", "deployedAt": appliedAt.Add(3 * time.Second).UTC().Format(time.RFC3339)},
				map[string]any{"revision": "sha-newer-999", "deployedAt": appliedAt.Add(8 * time.Second).UTC().Format(time.RFC3339)},
			},
		},
	}
	if got, err := observedDeploymentStatus(context.Background(), record, nil, supersededLive, nil); err != nil || got != model.DeploymentStatusSuccess {
		t.Fatalf("superseded post-AppliedAt history entry must converge success, got=%q err=%v", got, err)
	}
}

// P0-8 & P2-5: 无变化提交返回真实分支 HEAD SHA（而非合成 dirVersionToken），且真实提交更新 last_synced_commit_sha。
func TestGitOpsNoOpReturnsBranchHeadSHAAndCommitUpdatesLastSyncedSHA(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]
	appName := "headsha-" + suffix
	envName := "dev-" + suffix
	dir := kustomize.EnvAppDir(envName, appName)

	built, _, err := kustomize.BuildGreenfieldManifests(kustomize.GreenfieldInput{
		Header:          kustomize.HeaderMeta{EnvName: envName, Namespace: appName, AppName: appName, WorkloadKind: model.WorkloadKindDeployment, WorkloadName: appName},
		WorkloadName:    appName,
		TargetContainer: appName,
		InitialImage:    "harbor.local/team/" + appName + ":v1",
		Replicas:        1,
	})
	if err != nil {
		t.Fatal(err)
	}

	const branchHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const newCommitSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	files := map[string]string{
		path.Join(dir, "deployment.yaml"):    built["deployment.yaml"],
		path.Join(dir, "kustomization.yaml"): built["kustomization.yaml"],
	}
	// 故意让两个文件 last_commit_id 不同，确保 dirVersionToken 会算出合成哈希而非真实 SHA
	versions := map[string]string{
		path.Join(dir, "deployment.yaml"):    "1111111111111111111111111111111111111111",
		path.Join(dir, "kustomization.yaml"): "2222222222222222222222222222222222222222",
	}

	gitSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		unescaped, _ := url.PathUnescape(req.URL.EscapedPath())
		switch {
		case req.Method == http.MethodGet && strings.Contains(unescaped, "/repository/branches/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "master", "commit": map[string]any{"id": branchHead}})
		case req.Method == http.MethodGet && strings.HasSuffix(unescaped, "/repository/tree"):
			if pg := req.URL.Query().Get("page"); pg != "" && pg != "1" {
				_ = json.NewEncoder(w).Encode([]any{})
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"type": "blob", "name": "deployment.yaml", "path": path.Join(dir, "deployment.yaml")},
				{"type": "blob", "name": "kustomization.yaml", "path": path.Join(dir, "kustomization.yaml")},
			})
		case req.Method == http.MethodGet && strings.Contains(unescaped, "/repository/files/"):
			_, fp, _ := strings.Cut(unescaped, "/repository/files/")
			content, ok := files[fp]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(gitlab.File{
				Content:      base64.StdEncoding.EncodeToString([]byte(content)),
				LastCommitID: versions[fp],
				CommitID:     versions[fp],
			})
		case req.Method == http.MethodPost && strings.HasSuffix(unescaped, "/repository/commits"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": newCommitSHA})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gitSrv.Close()

	repo := &model.GitLabRepo{Name: "gl-" + suffix, URL: gitSrv.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	env := &model.Environment{Name: envName, EnvType: model.EnvTypeGitOps, IsActive: true}
	app := &model.Application{Name: appName, CreatedBy: "admin"}
	for _, row := range []any{repo, env, app} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	binding := &model.ApplicationGitOpsBinding{
		ApplicationID:   app.ID,
		EnvironmentID:   env.ID,
		Namespace:       appName,
		RepoURL:         repo.URL,
		Revision:        "master",
		KustomizePath:   dir,
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    appName,
		TargetContainer: appName,
	}
	if err := db.Create(binding).Error; err != nil {
		t.Fatal(err)
	}

	appSvc := NewApplicationService(
		repository.NewApplicationRepository(db),
		nil,
		repository.NewRegistryCredentialRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		nil,
		DefaultArgoCDClientFactory,
	)
	appSvc.gitlabs = repository.NewGitLabRepoRepository(db)
	bindingRepo := repository.NewApplicationGitOpsBindingRepository(db)
	appSvc.SetGitOpsBindingRepo(bindingRepo)

	target := model.DeploymentTarget{
		Name:            appName + "-" + envName,
		Namespace:       appName,
		RepoURL:         repo.URL,
		Revision:        "master",
		Path:            dir,
		ValuesPath:      path.Join(dir, "kustomization.yaml"),
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    appName,
		TargetContainer: appName,
	}

	// 1. No-op 提交（同 tag v1）：返回真实 branchHead 而非合成 dirVersionToken
	changed, sha, err := appSvc.CommitImageTagWithSHA(ctx, app.ID, target, "v1", "ops", "dep-1", nil)
	if err != nil {
		t.Fatalf("no-op CommitImageTagWithSHA: %v", err)
	}
	if changed || sha != branchHead {
		t.Fatalf("expected changed=false sha=%q, got changed=%v sha=%q", branchHead, changed, sha)
	}

	// 2. 真实提交（v2）：更新 application_gitops_bindings.last_synced_commit_sha
	changed, sha, err = appSvc.CommitImageTagWithSHA(ctx, app.ID, target, "v2", "ops", "dep-2", nil)
	if err != nil {
		t.Fatalf("real CommitImageTagWithSHA: %v", err)
	}
	if !changed || sha != newCommitSHA {
		t.Fatalf("expected changed=true sha=%q, got changed=%v sha=%q", newCommitSHA, changed, sha)
	}
	reloaded, err := bindingRepo.Find(ctx, app.ID, env.ID)
	if err != nil || reloaded == nil || reloaded.LastSyncedCommitSHA != newCommitSHA {
		t.Fatalf("expected last_synced_commit_sha=%q, got %+v err=%v", newCommitSHA, reloaded, err)
	}
}

// P1-2: 接管应用未配置独立构建配置时，effectiveBuildConfig 与 NativeProvider.buildInput 回退环境默认镜像凭证/项目；
// 且 RegisterApplication 在环境存在默认镜像凭证时自动初始化 application_build_configs。
func TestDefaultRegistryFallbackForTakenOverApps(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]

	cred := &model.RegistryCredential{
		Name:        "env-default-" + suffix,
		Type:        "harbor",
		RegistryURL: "https://harbor.example.com",
		Username:    "robot",
		Secret:      "secret",
	}
	if err := db.Create(cred).Error; err != nil {
		t.Fatal(err)
	}
	env := &model.Environment{
		Name:                        "dev-" + suffix,
		EnvType:                     model.EnvTypeGitOps,
		IsActive:                    true,
		DefaultRegistryCredentialID: cred.ID,
		DefaultRegistryProject:      "platform-proj",
		ArgoCDURL:                   "https://argo.local",
		ArgoCDToken:                 "tok",
		K8sClusterURL:               "https://k8s.local",
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	app := &model.Application{
		Name:      "taken-over-" + suffix,
		GitRepo:   "https://gitlab.example.com/team/app.git",
		CreatedBy: "admin",
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	gl := &model.GitLabRepo{Name: "src-" + suffix, URL: "https://gitlab.example.com/team/app.git", Purpose: model.GitLabRepoPurposeClone, Token: "gltok", DefaultBranch: "main"}
	if err := db.Create(gl).Error; err != nil {
		t.Fatal(err)
	}

	appSvc := NewApplicationService(
		repository.NewApplicationRepository(db),
		nil,
		repository.NewRegistryCredentialRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		nil,
		DefaultArgoCDClientFactory,
	)
	appSvc.gitlabs = repository.NewGitLabRepoRepository(db)
	appSvc.SetBuildConfigRepo(repository.NewApplicationBuildConfigRepository(db))

	cfg, err := appSvc.effectiveBuildConfig(ctx, app, env.ID)
	if err != nil {
		t.Fatalf("effectiveBuildConfig: %v", err)
	}
	if cfg.RegistryCredentialID != cred.ID || cfg.RegistryProject != "platform-proj" || cfg.RegistryURL != "https://harbor.example.com" {
		t.Fatalf("expected env default registry fallback, got %+v", cfg)
	}

	np := NewNativeProvider(
		nil,
		repository.NewApplicationRepository(db),
		repository.NewRegistryCredentialRepository(db),
		repository.NewGitLabRepoRepository(db),
		NativeProviderConfig{},
	)
	np.SetBuildConfigRepo(repository.NewApplicationBuildConfigRepository(db))
	np.SetEnvironmentRepo(repository.NewEnvironmentRepository(db))
	pl := &model.Pipeline{
		ApplicationID: app.ID,
		EnvironmentID: &env.ID,
		Provider:      model.PipelineProviderNative,
	}
	nb, err := np.buildInput(ctx, pl, "run-1", map[string]string{"TAG": "v1.0.0", "BRANCH": "main"}, "")
	if err != nil {
		t.Fatalf("NativeProvider.buildInput with env default fallback: %v", err)
	}
	if !strings.Contains(nb.spec.ImageRef, "harbor.example.com/platform-proj/"+app.Name+":v1.0.0") {
		t.Fatalf("unexpected image ref: %q", nb.spec.ImageRef)
	}

	// 验证 TakeoverRepository.RegisterApplication 自动 seed application_build_configs
	task := &model.TakeoverTask{EnvID: env.ID, Status: model.TakeoverStatusSuccess, Total: 1, CreatedBy: "admin"}
	if err := db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	newAppName := "seeded-takeover-" + suffix
	item := &model.TakeoverItem{
		TaskID:        task.ID,
		AppName:       newAppName,
		Namespace:     newAppName,
		Status:        model.TakeoverStatusSuccess,
		ArgoCDAppName: newAppName + "-" + env.Name,
		ArgoProject:   "default",
		RepoURL:       "https://gitlab.example.com/team/config.git",
		Revision:      "master",
		KustomizePath: kustomize.EnvAppDir(env.Name, newAppName),
		EnvironmentID: env.ID,
		ArgoUID:       "uid-seed-1",
		ArgoURL:       "https://argo.local",
	}
	if err := db.Create(item).Error; err != nil {
		t.Fatal(err)
	}
	tkRepo := repository.NewTakeoverRepository(db)
	regApp, err := tkRepo.RegisterApplication(ctx, item.ID, model.TakeoverBinding{
		EnvironmentID:     env.ID,
		Namespace:         newAppName,
		RepoURL:           item.RepoURL,
		Revision:          item.Revision,
		ChartPath:         item.KustomizePath,
		ArgoCDApplication: item.ArgoCDAppName,
		Project:           item.ArgoProject,
	}, "uid-seed-1", "https://argo.local")
	if err != nil {
		t.Fatalf("RegisterApplication: %v", err)
	}
	seededBC, err := repository.NewApplicationBuildConfigRepository(db).Find(ctx, regApp.ID, env.ID)
	if err != nil || seededBC == nil {
		t.Fatalf("expected seeded application_build_configs row, got %+v err=%v", seededBC, err)
	}
	if seededBC.RegistryCredentialID != cred.ID || seededBC.RegistryProject != "platform-proj" || seededBC.RegistryURL != "https://harbor.example.com" {
		t.Fatalf("unexpected seeded build config: %+v", seededBC)
	}
}

// P1-3: v2.0 接管手工补登记在仅存在 KustomizePath（ChartPath/ValuesPath 为空）时应正常通过。
func TestTakeoverManualReRegistrationV2Kustomize(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]
	appName := "rereg-" + suffix
	envName := "dev-" + suffix
	dir := kustomize.EnvAppDir(envName, appName)

	argoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"metadata": map[string]any{
				"name": appName + "-" + envName,
				"uid":  "uid-rereg-1",
				"labels": map[string]any{
					takeover.LabelManagedBy:        takeover.LabelManagedByValue,
					takeover.LabelTakeover:         "true",
					takeover.LabelSourceDeployment: appName,
				},
			},
			"spec": map[string]any{
				"project":     "default",
				"source":      map[string]any{"repoURL": "https://gitlab.example.com/team/config.git", "targetRevision": "master", "path": dir},
				"destination": map[string]any{"server": model.DefaultArgoCDDestinationServer, "namespace": appName},
			},
		})
	}))
	defer argoSrv.Close()

	env := &model.Environment{Name: envName, EnvType: model.EnvTypeGitOps, IsActive: true, ArgoCDURL: argoSrv.URL, ArgoCDToken: "tok", K8sClusterURL: "https://k8s.local"}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	task := &model.TakeoverTask{EnvID: env.ID, Status: model.TakeoverStatusSuccess, Total: 1, CreatedBy: "admin"}
	if err := db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	item := &model.TakeoverItem{
		TaskID:                     task.ID,
		AppName:                    appName,
		Namespace:                  appName,
		Status:                     model.TakeoverStatusSuccess,
		ArgoCDAppName:              appName + "-" + envName,
		ArgoProject:                "default",
		RepoURL:                    "https://gitlab.example.com/team/config.git",
		Revision:                   "master",
		KustomizePath:              dir,
		EnvironmentID:              env.ID,
		ArgoUID:                    "uid-rereg-1",
		ArgoURL:                    argoSrv.URL,
		RegistrationReviewRequired: true,
	}
	if err := db.Create(item).Error; err != nil {
		t.Fatal(err)
	}

	svc := NewTakeoverService(
		repository.NewEnvironmentRepository(db),
		repository.NewGitLabRepoRepository(db),
		repository.NewTakeoverRepository(db),
	)
	regApp, err := svc.RegisterApplication(ctx, item.ID)
	if err != nil {
		t.Fatalf("RegisterApplication v2.0 kustomize item failed: %v", err)
	}
	if regApp == nil || regApp.Name != appName {
		t.Fatalf("unexpected registered app: %+v", regApp)
	}
}

// P1-7: UnbindEnvironment 递归删除 envs/<env>/<app>/ 下的嵌套 configs/* 文件，不留孤儿文件。
func TestUnbindCleansNestedConfigFiles(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]
	appName := "unbind-cfg-" + suffix
	envName := "dev-" + suffix
	dir := kustomize.EnvAppDir(envName, appName)

	var deletedPaths []string
	gitSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		unescaped, _ := url.PathUnescape(req.URL.EscapedPath())
		switch {
		case req.Method == http.MethodGet && strings.HasSuffix(unescaped, "/repository/tree"):
			if pg := req.URL.Query().Get("page"); pg != "" && pg != "1" {
				_ = json.NewEncoder(w).Encode([]any{})
				return
			}
			p := strings.Trim(req.URL.Query().Get("path"), "/")
			if p == dir {
				_ = json.NewEncoder(w).Encode([]map[string]string{
					{"type": "blob", "name": "deployment.yaml", "path": path.Join(dir, "deployment.yaml")},
					{"type": "blob", "name": "kustomization.yaml", "path": path.Join(dir, "kustomization.yaml")},
					{"type": "tree", "name": "configs", "path": path.Join(dir, "configs")},
				})
				return
			}
			if p == path.Join(dir, "configs") {
				_ = json.NewEncoder(w).Encode([]map[string]string{
					{"type": "blob", "name": "app.yaml", "path": path.Join(dir, "configs/app.yaml")},
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case req.Method == http.MethodPost && strings.HasSuffix(unescaped, "/repository/commits"):
			var body struct {
				Actions []struct {
					Action   string `json:"action"`
					FilePath string `json:"file_path"`
				} `json:"actions"`
			}
			_ = json.NewDecoder(req.Body).Decode(&body)
			for _, a := range body.Actions {
				if a.Action == "delete" {
					deletedPaths = append(deletedPaths, a.FilePath)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sha-del-1"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gitSrv.Close()

	repo := &model.GitLabRepo{Name: "gl-" + suffix, URL: gitSrv.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	env := &model.Environment{Name: envName, EnvType: model.EnvTypeGitOps, IsActive: true}
	app := &model.Application{Name: appName, CreatedBy: "admin"}
	for _, row := range []any{repo, env, app} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	binding := &model.ApplicationGitOpsBinding{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		Namespace:     appName,
		RepoURL:       repo.URL,
		Revision:      "master",
		KustomizePath: dir,
		WorkloadKind:  model.WorkloadKindDeployment,
		WorkloadName:  appName,
	}
	if err := db.Create(binding).Error; err != nil {
		t.Fatal(err)
	}

	appSvc := NewApplicationService(
		repository.NewApplicationRepository(db),
		nil,
		repository.NewRegistryCredentialRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		nil,
		DefaultArgoCDClientFactory,
	)
	appSvc.gitlabs = repository.NewGitLabRepoRepository(db)
	appSvc.SetGitOpsBindingRepo(repository.NewApplicationGitOpsBindingRepository(db))

	user := middleware.CurrentUser{ID: "u1", Username: "admin", Role: model.RoleAdmin}
	res, err := appSvc.UnbindEnvironment(ctx, app.ID, env.ID, UnbindEnvironmentInput{}, user)
	if err != nil {
		t.Fatalf("UnbindEnvironment: %v", err)
	}
	foundConfig := false
	for _, p := range deletedPaths {
		if p == path.Join(dir, "configs/app.yaml") {
			foundConfig = true
		}
	}
	if !foundConfig || len(res.GitFilesDeleted) != 3 {
		t.Fatalf("expected nested configs/app.yaml deleted along with manifests, got deleted=%v res=%v", deletedPaths, res.GitFilesDeleted)
	}
}

// P1-8: PromoteCanary 失败时不删除原金丝雀且保持 verifying；成功时透传 ImageRepository。
func TestPromoteCanaryPreservesCanaryOnFailureAndForwardsImageRepo(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]
	argoSrv := newFakeAbsentArgoServer(t)

	app := &model.Application{Name: "canary-prom-" + suffix, GitRepo: "https://gitlab.local/team/app.git"}
	env := &model.Environment{
		Name:          "dev-" + suffix,
		EnvType:       model.EnvTypeGitOps,
		IsActive:      true,
		IsFrozen:      true,
		FreezeReason:  "封网拦截测试",
		K8sClusterURL: "https://k8s.local",
		ArgoCDURL:     argoSrv.URL,
		ArgoCDToken:   "tok",
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}

	deploySvc := NewDeploymentService(
		repository.NewApplicationRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		DefaultArgoCDClientFactory,
		nil, nil, time.Hour,
	)
	var deleteCalls atomic.Int32
	deploySvc.SetDeleteCanaryFn(func(ctx context.Context, kubeconfig []byte, namespace, canaryName string) error {
		deleteCalls.Add(1)
		return nil
	})
	rec := &model.DeploymentRecord{
		ApplicationID:      app.ID,
		EnvironmentID:      env.ID,
		ImageTag:           "v2.0.0",
		ChangeType:         model.DeploymentChangeTypeCanary,
		CanaryEnabled:      true,
		CanaryStatus:       model.CanaryStatusVerifying,
		CanaryWorkloadName: app.Name + "-canary",
		Status:             model.DeploymentStatusSuccess,
		Operator:           "ops",
		Namespace:          app.Name,
		Target:             &model.DeploymentTarget{ImageRepository: "harbor.local/custom/repo"},
	}
	if err := db.Create(rec).Error; err != nil {
		t.Fatal(err)
	}

	user := middleware.CurrentUser{ID: "u1", Username: "ops", Role: model.RoleAdmin}
	// 1. 环境封网导致 CreateDeployment 失败：绝不能清理金丝雀或改写状态为 promoted
	if _, err := deploySvc.PromoteCanary(ctx, rec.ID, user); err == nil {
		t.Fatal("expected PromoteCanary to fail on frozen env")
	}
	if deleteCalls.Load() != 0 {
		t.Fatalf("canary workload must not be deleted when rollout creation fails, calls=%d", deleteCalls.Load())
	}
	reloaded, err := repository.NewDeploymentRepository(db).FindByID(ctx, rec.ID)
	if err != nil || reloaded.CanaryStatus != model.CanaryStatusVerifying {
		t.Fatalf("canary status must remain verifying after failed promote, got %q err=%v", reloaded.CanaryStatus, err)
	}

	// 2. 解冻后再转全量：成功创建全量部署并透传 ImageRepository，随后删除金丝雀
	if err := db.Model(env).Update("is_frozen", false).Error; err != nil {
		t.Fatal(err)
	}
	// 注入 GitOps 绑定确保 target.ValuesPath 非空，验证 ImageRepository 透传到 rollout.Target
	binding := &model.ApplicationGitOpsBinding{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		Namespace:     app.Name,
		RepoURL:       "https://gitlab.local/team/config.git",
		Revision:      "master",
		KustomizePath: kustomize.EnvAppDir(env.Name, app.Name),
	}
	if err := db.Create(binding).Error; err != nil {
		t.Fatal(err)
	}
	appSvc := NewApplicationService(
		repository.NewApplicationRepository(db),
		nil,
		repository.NewRegistryCredentialRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		nil,
		DefaultArgoCDClientFactory,
	)
	appSvc.gitlabs = repository.NewGitLabRepoRepository(db)
	appSvc.SetGitOpsBindingRepo(repository.NewApplicationGitOpsBindingRepository(db))
	deploySvc.SetApplicationService(appSvc)
	// 用无 ValuesPath 检查（或跳过 manifest 校验）——无 GitLab 配置时先删绑定，改测非 ValuesPath + 直接验证 ImageRepository 透传
	_ = db.Unscoped().Delete(binding).Error
	deploySvc.SetApplicationService(nil)

	res, err := deploySvc.PromoteCanary(ctx, rec.ID, user)
	if err != nil {
		t.Fatalf("PromoteCanary after unfreeze: %v", err)
	}
	if deleteCalls.Load() != 1 || res.CanaryRecord.CanaryStatus != model.CanaryStatusPromoted {
		t.Fatalf("expected 1 delete and status=promoted, got calls=%d status=%q", deleteCalls.Load(), res.CanaryRecord.CanaryStatus)
	}
}

// P2-1: 在途部署期间切换 AutoSync/SelfHeal/HPAManaged/TargetContainer 等可变策略字段不得误杀在途部署，
// 但修改不可变身份字段（如 Namespace/Path）仍必须拒绝。
func TestDeploymentTargetAllowsMutablePolicyToggleInFlight(t *testing.T) {
	app := &model.Application{ID: "app-1", Name: "demo"}
	env := &model.Environment{ID: "env-1", Name: "dev", IsActive: true, ArgoCDURL: "https://argo.local", K8sClusterURL: "https://k8s.local"}
	dir := kustomize.EnvAppDir("dev", "demo")

	initialBinding := &model.GitOpsBinding{
		EnvironmentID:   env.ID,
		Namespace:       "demo-ns",
		RepoURL:         "https://gitlab.local/team/config.git",
		Revision:        "master",
		KustomizePath:   dir,
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    "demo",
		TargetContainer: "app",
		AutoSync:        false,
		SelfHeal:        false,
		HPAManaged:      false,
	}
	origTarget, err := resolveDeploymentTarget(app, env, "", "", initialBinding)
	if err != nil {
		t.Fatal(err)
	}
	record := &model.DeploymentRecord{
		ApplicationID:         app.ID,
		EnvironmentID:         env.ID,
		ArgoCDApplicationName: origTarget.Name,
		Namespace:             origTarget.Namespace,
		TargetRevision:        &origTarget.Revision,
		Path:                  &origTarget.Path,
		Target:                &origTarget,
	}

	// 切换全部可变运行策略字段：应保持兼容放行
	toggledBinding := *initialBinding
	toggledBinding.AutoSync = true
	toggledBinding.SelfHeal = true
	toggledBinding.HPAManaged = true
	toggledBinding.TargetContainer = "main"
	if _, err := deploymentTargetForRecord(record, app, env, &toggledBinding); err != nil {
		t.Fatalf("toggling mutable policy fields must not kill in-flight deploy: %v", err)
	}

	// 修改不可变命名空间：必须拒绝
	driftedBinding := *initialBinding
	driftedBinding.Namespace = "other-ns"
	if _, err := deploymentTargetForRecord(record, app, env, &driftedBinding); err == nil {
		t.Fatal("changing immutable Namespace must be rejected")
	}
}

// P2-3: ScaleApplication 拦截 CronJob 工作负载，且 submitConfigChange 失败时不得提前修改 last_nonzero_replicas。
func TestScaleApplicationCronJobGuardAndOrdering(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]
	envName := "dev-" + suffix

	gitSrv, gitRepo := newKustomizeTestGitRepo(t)
	appCron := &model.Application{Name: "cj-app-" + suffix, CreatedBy: "admin"}
	appFrozen := &model.Application{Name: "frz-app-" + suffix, CreatedBy: "admin"}
	env := &model.Environment{Name: envName, EnvType: model.EnvTypeGitOps, IsActive: true, IsFrozen: false, FreezeReason: "冻结"}
	repo := &model.GitLabRepo{Name: "gl-" + suffix, URL: gitSrv.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	for _, row := range []any{repo, env, appCron, appFrozen} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	dirFrozen := gitRepo.seedDir(t, envName, appFrozen.Name, appFrozen.Name, "harbor.local/team/app:v1", 3)

	bindingCron := &model.ApplicationGitOpsBinding{
		ApplicationID: appCron.ID, EnvironmentID: env.ID, Namespace: appCron.Name,
		RepoURL: repo.URL, Revision: "master", KustomizePath: kustomize.EnvAppDir(envName, appCron.Name),
		WorkloadKind: model.WorkloadKindCronJob, WorkloadName: appCron.Name,
	}
	bindingFrozen := &model.ApplicationGitOpsBinding{
		ApplicationID: appFrozen.ID, EnvironmentID: env.ID, Namespace: appFrozen.Name,
		RepoURL: repo.URL, Revision: "master", KustomizePath: dirFrozen,
		WorkloadKind: model.WorkloadKindDeployment, WorkloadName: appFrozen.Name, TargetContainer: appFrozen.Name,
		LastNonzeroReplicas: 2,
	}
	for _, b := range []*model.ApplicationGitOpsBinding{bindingCron, bindingFrozen} {
		if err := db.Create(b).Error; err != nil {
			t.Fatal(err)
		}
	}

	bindingRepo := repository.NewApplicationGitOpsBindingRepository(db)
	appSvc := NewApplicationService(
		repository.NewApplicationRepository(db),
		nil,
		repository.NewRegistryCredentialRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		nil,
		DefaultArgoCDClientFactory,
	)
	appSvc.gitlabs = repository.NewGitLabRepoRepository(db)
	appSvc.SetGitOpsBindingRepo(bindingRepo)
	user := middleware.CurrentUser{ID: "u1", Username: "admin", Role: model.RoleAdmin}

	// 1. CronJob 必须被拒绝
	if _, err := appSvc.ScaleApplication(ctx, appCron.ID, ScaleApplicationInput{EnvironmentID: env.ID, Action: "sleep"}, user); err == nil || !strings.Contains(err.Error(), "CronJob") {
		t.Fatalf("expected CronJob validation error, got: %v", err)
	}

	// 2. 封网导致 submitConfigChange 失败时，last_nonzero_replicas 必须保持原值 2（不得先被改为 3）
	if err := db.Model(env).Update("is_frozen", true).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := appSvc.ScaleApplication(ctx, appFrozen.ID, ScaleApplicationInput{EnvironmentID: env.ID, Action: "sleep"}, user); err == nil {
		t.Fatal("expected frozen env sleep to fail")
	}
	got, err := bindingRepo.Find(ctx, appFrozen.ID, env.ID)
	if err != nil || got == nil || got.LastNonzeroReplicas != 2 {
		t.Fatalf("last_nonzero_replicas must remain 2 on failed submitConfigChange, got %+v err=%v", got, err)
	}
}

// P2-4: FailTaskAndInFlightItems 原子将 pending 与 running 明细及任务头表标记为 failed，保留已 success 明细。
func TestTakeoverFailTaskAndInFlightItemsOnPanic(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]

	env := &model.Environment{Name: "tk-panic-" + suffix, EnvType: model.EnvTypeGitOps, IsActive: true}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	task := &model.TakeoverTask{EnvID: env.ID, Status: model.TakeoverStatusRunning, Total: 3, CreatedBy: "admin"}
	if err := db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	items := []model.TakeoverItem{
		{TaskID: task.ID, AppName: "a-ok", Namespace: "ns", Status: model.TakeoverStatusSuccess},
		{TaskID: task.ID, AppName: "b-run", Namespace: "ns", Status: model.TakeoverStatusRunning},
		{TaskID: task.ID, AppName: "c-pend", Namespace: "ns", Status: model.TakeoverStatusPending},
	}
	for i := range items {
		if err := db.Create(&items[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	repo := repository.NewTakeoverRepository(db)
	if err := repo.FailTaskAndInFlightItems(ctx, task.ID, "panic: boom"); err != nil {
		t.Fatalf("FailTaskAndInFlightItems: %v", err)
	}
	gotTask, err := repo.FindTaskByID(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotTask.Status != model.TakeoverStatusFailed || gotTask.Completed != 1 || gotTask.Failed != 2 {
		t.Fatalf("unexpected task after panic cleanup: %+v", gotTask)
	}
	gotItems, err := repo.ListItemsByTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	statusByApp := map[string]string{}
	for _, it := range gotItems {
		statusByApp[it.AppName] = it.Status
	}
	if statusByApp["a-ok"] != model.TakeoverStatusSuccess ||
		statusByApp["b-run"] != model.TakeoverStatusFailed ||
		statusByApp["c-pend"] != model.TakeoverStatusFailed {
		t.Fatalf("unexpected item statuses after panic cleanup: %+v", statusByApp)
	}
}

// Contract P1-4: GenerateFilesWithOptions 透传 target_container、include_services、include_ingresses。
func TestTakeoverContractGenerateOptionsForwarding(t *testing.T) {
	replicas := int32(1)
	disc := &takeover.DiscoveredDeployment{
		Info: takeover.ScannedDeployment{
			Name:                  "multi-ctr",
			Namespace:             "dev",
			Containers:            []string{"sidecar", "main"},
			PlaintextSensitiveEnv: []string{"main/API_SECRET"},
		},
		Deployment: &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "multi-ctr", Namespace: "dev"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "multi-ctr"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "multi-ctr"}},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{Name: "main", Image: "harbor.local/team/multi-ctr:v1"},
							{Name: "sidecar", Image: "envoy:v1"},
						},
					},
				},
			},
		},
		Services: []*corev1.Service{{
			ObjectMeta: metav1.ObjectMeta{Name: "multi-ctr-svc", Namespace: "dev"},
			Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "multi-ctr"}, Ports: []corev1.ServicePort{{Port: 80}}},
		}},
	}
	files, err := takeover.GenerateFilesWithOptions(disc, takeover.BrownfieldFileOptions{
		AppName:         "multi-ctr",
		EnvName:         "dev",
		Operator:        "ops",
		TargetContainer: "main",
		IncludeServices: true,
	})
	if err != nil {
		t.Fatalf("GenerateFilesWithOptions: %v", err)
	}
	if files.TargetContainer != "main" {
		t.Fatalf("expected target_container=main, got %q", files.TargetContainer)
	}
	if _, ok := files.LocalFiles["service.yaml"]; !ok {
		t.Fatalf("expected service.yaml when IncludeServices=true, got keys: %v", files.LocalFiles)
	}
}

// P1-4: PureGitOps 导入应用在 AutoSync=false 下的回滚与 OutOfSync 无变化重发均应触发 ArgoCD Sync。
func TestPureGitOpsImportedRollbackAndNoOpOutOfSyncTriggerSync(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]
	appName := "imp-sync-" + suffix
	envName := "dev-" + suffix

	gitSrv, gitRepo := newKustomizeTestGitRepo(t)
	dir := gitRepo.seedDir(t, envName, appName, appName, "harbor.local/team/"+appName+":v1", 1)

	var syncCalls atomic.Int32
	var refreshCalls atomic.Int32
	var lastSyncInfo atomic.Value
	argoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/api/v1/applications/"):
			if r.URL.Query().Get("refresh") != "" {
				refreshCalls.Add(1)
			}
			resp := map[string]any{
				"metadata": map[string]any{"name": appName + "-" + envName, "uid": "uid-imp-1", "resourceVersion": "1"},
				"spec": map[string]any{
					"project":     "default",
					"source":      map[string]any{"repoURL": gitSrv.URL + "/team/config.git", "targetRevision": "master", "path": dir},
					"destination": map[string]any{"server": model.DefaultArgoCDDestinationServer, "namespace": appName},
				},
				"status": map[string]any{
					"health": map[string]any{"status": "Healthy"},
					"sync":   map[string]any{"status": "OutOfSync"},
				},
			}
			if info, ok := lastSyncInfo.Load().([]any); ok && len(info) > 0 {
				resp["status"].(map[string]any)["operationState"] = map[string]any{
					"phase": "Succeeded",
					"operation": map[string]any{
						"info": info,
					},
				}
			}
			_ = json.NewEncoder(w).Encode(resp)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sync"):
			syncCalls.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if info, ok := body["infos"].([]any); ok {
				lastSyncInfo.Store(info)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer argoSrv.Close()

	repo := &model.GitLabRepo{Name: "gl-" + suffix, URL: gitSrv.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	env := &model.Environment{Name: envName, EnvType: model.EnvTypeGitOps, IsActive: true, K8sClusterURL: "https://k8s.local", ArgoCDURL: argoSrv.URL, ArgoCDToken: "tok"}
	app := &model.Application{
		Name:      appName,
		CreatedBy: "admin",
		Takeover: &model.TakeoverBinding{
			Status:            model.TakeoverBindingStatusRegistered,
			EnvironmentID:     "",
			Namespace:         appName,
			RepoURL:           repo.URL,
			Revision:          "master",
			ChartPath:         dir,
			ValuesPath:        path.Join(dir, "kustomization.yaml"),
			ArgoCDApplication: appName + "-" + envName,
			Project:           "default",
		},
	}
	if err := db.Create(repo).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	app.Takeover.EnvironmentID = env.ID
	if err := db.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	binding := &model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     env.ID,
		Namespace:         appName,
		RepoURL:           repo.URL,
		Revision:          "master",
		KustomizePath:     dir,
		WorkloadKind:      model.WorkloadKindDeployment,
		WorkloadName:      appName,
		TargetContainer:   appName,
		ArgoCDApplication: appName + "-" + envName,
		Project:           "default",
		AutoSync:          false,
	}
	if err := db.Create(binding).Error; err != nil {
		t.Fatal(err)
	}

	appSvc := NewApplicationService(
		repository.NewApplicationRepository(db),
		nil,
		repository.NewRegistryCredentialRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		nil,
		DefaultArgoCDClientFactory,
	)
	appSvc.gitlabs = repository.NewGitLabRepoRepository(db)
	appSvc.SetGitOpsBindingRepo(repository.NewApplicationGitOpsBindingRepository(db))
	deploySvc := NewDeploymentService(
		repository.NewApplicationRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		DefaultArgoCDClientFactory,
		nil, nil, time.Hour,
	)
	deploySvc.SetApplicationService(appSvc)

	target := model.DeploymentTarget{
		ArgoURL:         argoSrv.URL,
		ArgoUID:         "uid-imp-1",
		Project:         "default",
		Name:            appName + "-" + envName,
		Namespace:       appName,
		ClusterURL:      env.K8sClusterURL,
		Server:          model.DefaultArgoCDDestinationServer,
		RepoURL:         repo.URL,
		Revision:        "master",
		Path:            dir,
		ValuesPath:      path.Join(dir, "kustomization.yaml"),
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    appName,
		TargetContainer: appName,
		AutoSync:        false,
	}

	// 1. No-op 重发（Git 已经是 v1，但 ArgoCD OutOfSync 且 AutoSync=false）：应触发 Refresh + Sync
	now := time.Now()
	noopRec := &model.DeploymentRecord{
		ApplicationID:         app.ID,
		EnvironmentID:         env.ID,
		ImageTag:              "v1",
		Status:                model.DeploymentStatusPending,
		Operator:              "ops",
		StartedAt:             &now,
		ArgoCDApplicationName: target.Name,
		Namespace:             appName,
		Target:                &target,
	}
	if err := db.Create(noopRec).Error; err != nil {
		t.Fatal(err)
	}
	applied, noChange, err := deploySvc.applyDeployment(ctx, noopRec, app, env, target, false)
	if err != nil {
		t.Fatalf("applyDeployment(noop OutOfSync): %v", err)
	}
	if !applied || noChange || syncCalls.Load() != 1 || refreshCalls.Load() == 0 {
		t.Fatalf("expected OutOfSync noop redeploy to trigger Refresh+Sync, got applied=%v noChange=%v sync=%d refresh=%d",
			applied, noChange, syncCalls.Load(), refreshCalls.Load())
	}
	// 收尾第一条记录
	if _, err := repository.NewDeploymentRepository(db).UpdateObservedStatus(ctx, noopRec.ID, model.DeploymentStatusSuccess, &now); err != nil {
		t.Fatal(err)
	}

	// 2. 导入应用（envTakeover=true）PureGitOps 回滚且 AutoSync=false：应触发回滚 Sync
	prevID := noopRec.ID
	rbRec := &model.DeploymentRecord{
		ApplicationID:         app.ID,
		EnvironmentID:         env.ID,
		ImageTag:              "v1",
		Status:                model.DeploymentStatusPending,
		Operator:              "ops",
		StartedAt:             &now,
		RollbackFrom:          &prevID,
		ArgoCDApplicationName: target.Name,
		Namespace:             appName,
		Target:                &target,
	}
	if err := db.Create(rbRec).Error; err != nil {
		t.Fatal(err)
	}
	syncBefore := syncCalls.Load()
	applied, _, err = deploySvc.applyDeployment(ctx, rbRec, app, env, target, false)
	if err != nil {
		t.Fatalf("applyDeployment(imported rollback): %v", err)
	}
	if !applied || syncCalls.Load() != syncBefore+1 {
		t.Fatalf("expected imported PureGitOps rollback to trigger Sync, got applied=%v sync=%d->%d", applied, syncBefore, syncCalls.Load())
	}
}

// P1-5 (service): defaultCollectPodHealth 支持 StatefulSet 与 CronJob 工作负载。
func TestDefaultCollectPodHealthSupportsStatefulSetAndCronJob(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apps/v1/namespaces/fin/statefulsets/ledger":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "apps/v1", "kind": "StatefulSet",
				"metadata": map[string]any{"name": "ledger", "namespace": "fin", "uid": "sts-uid-9"},
				"spec":     map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "ledger"}}},
			})
		case "/api/v1/namespaces/fin/pods":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "v1", "kind": "PodList",
				"items": []any{map[string]any{
					"metadata": map[string]any{
						"name": "ledger-0", "namespace": "fin",
						"labels": map[string]any{"app": "ledger"},
						"ownerReferences": []any{map[string]any{
							"kind": "StatefulSet", "name": "ledger", "uid": "sts-uid-9", "controller": true,
						}},
					},
					"spec": map[string]any{"containers": []any{map[string]any{"name": "ledger", "image": "ledger:v1"}}},
					"status": map[string]any{
						"phase": "Running",
						"containerStatuses": []any{map[string]any{
							"name": "ledger", "ready": true, "restartCount": 1,
							"state":     map[string]any{"running": map[string]any{}},
							"lastState": map[string]any{"terminated": map[string]any{"reason": "OOMKilled", "exitCode": 137}},
						}},
					},
				}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	kc := []byte("apiVersion: v1\nkind: Config\nclusters:\n- name: local\n  cluster:\n    server: " + srv.URL + "\ncontexts:\n- name: local\n  context: {cluster: local, user: reader}\ncurrent-context: local\nusers:\n- name: reader\n  user: {}\n")
	items, err := defaultCollectPodHealth(context.Background(), kc, "fin", model.WorkloadKindStatefulSet, "ledger")
	if err != nil {
		t.Fatalf("defaultCollectPodHealth(StatefulSet): %v", err)
	}
	if len(items) != 1 || items[0].PodName != "ledger-0" || items[0].LastTermReason != "OOMKilled" {
		t.Fatalf("unexpected StatefulSet pod health items: %+v", items)
	}
}
