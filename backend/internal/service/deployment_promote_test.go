package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func TestHarborListTagsCapturesDigest(t *testing.T) {
	registry.SetAllowPrivateEndpoints(true)
	t.Cleanup(func() { registry.SetAllowPrivateEndpoints(false) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"digest": "sha256:abcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890",
				"size":   1024,
				"tags": []map[string]any{
					{"name": "v1.2.3", "push_time": "2026-12-21T08:00:00Z"},
				},
			},
		})
	}))
	defer srv.Close()

	client := registry.NewHarborClient(srv.URL, "u", "p")
	tags, err := client.ListTags(context.Background(), "team/app", 10)
	if err != nil {
		// 沙箱内禁用 loopback dial 时跳过网络调用断言，避免误报
		if strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("sandbox blocks loopback HTTP: %v", err)
		}
		t.Fatalf("ListTags error: %v", err)
	}
	if len(tags) != 1 || tags[0].Digest != "sha256:abcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890" {
		t.Fatalf("expected digest populated on TagInfo, got: %+v", tags)
	}
}

func TestPromoteDeploymentValidationAndProvenance(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()

	appRepo := repository.NewApplicationRepository(db)
	envRepo := repository.NewEnvironmentRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)
	approvalRepo := repository.NewApprovalRepository(db)
	eventRepo := repository.NewPlatformEventRepository(db)

	suffix := uuid.NewString()[:8]
	app := &model.Application{Name: "promote-app-" + suffix}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("create app: %v", err)
	}
	uatEnv := &model.Environment{
		Name:          "uat-" + suffix,
		EnvType:       model.EnvTypeGitOps,
		IsActive:      true,
		IsProduction:  false,
		K8sClusterURL: "https://k8s-uat.local",
		ArgoCDURL:     "https://argo-uat.local",
		ArgoCDToken:   "tok-uat",
	}
	prodEnv := &model.Environment{
		Name:             "prod-" + suffix,
		EnvType:          model.EnvTypeGitOps,
		IsActive:         true,
		IsProduction:     true,
		RequireApproval:  true,
		DefaultApprovers: model.StringList{"admin"},
		K8sClusterURL:    "https://k8s-prod.local",
		ArgoCDURL:        "https://argo-prod.local",
		ArgoCDToken:      "tok-prod",
	}
	hostEnv := &model.Environment{
		Name:     "host-" + suffix,
		EnvType:  model.EnvTypeHost,
		IsActive: true,
	}
	for _, e := range []*model.Environment{uatEnv, prodEnv, hostEnv} {
		if err := db.Create(e).Error; err != nil {
			t.Fatalf("create env %s: %v", e.Name, err)
		}
	}

	failedRec := &model.DeploymentRecord{
		ApplicationID: app.ID,
		EnvironmentID: uatEnv.ID,
		ImageTag:      "v1.0.0",
		Status:        model.DeploymentStatusFailed,
		Operator:      "dev",
	}
	if err := db.Create(failedRec).Error; err != nil {
		t.Fatalf("create failedRec: %v", err)
	}

	okRec := &model.DeploymentRecord{
		ApplicationID: app.ID,
		EnvironmentID: uatEnv.ID,
		ImageTag:      "v1.2.3",
		ImageDigest:   "sha256:1111222233334444",
		GitCommitSHA:  "abc12345deadbeef",
		Status:        model.DeploymentStatusSuccess,
		Operator:      "dev",
	}
	if err := db.Create(okRec).Error; err != nil {
		t.Fatalf("create okRec: %v", err)
	}

	svc := NewDeploymentService(appRepo, envRepo, deployRepo, DefaultArgoCDClientFactory, approvalRepo, eventRepo, 0)
	actor := middleware.CurrentUser{ID: uuid.NewString(), Username: "admin", Role: model.RoleAdmin}

	// 1. 失败记录不能晋升（40901）
	_, err := svc.PromoteDeployment(ctx, failedRec.ID, PromoteInput{TargetEnvironmentID: prodEnv.ID}, actor)
	var ae *errx.AppError
	if !errors.As(err, &ae) || ae.Code != 40901 {
		t.Fatalf("expected 40901 conflict for non-success deployment, got: %v", err)
	}

	// 2. 不能晋升到相同环境（40001）
	_, err = svc.PromoteDeployment(ctx, okRec.ID, PromoteInput{TargetEnvironmentID: uatEnv.ID}, actor)
	if !errors.As(err, &ae) || ae.Code != 40001 {
		t.Fatalf("expected 40001 validation for same environment, got: %v", err)
	}

	// 3. 不能晋升到 host 型非 K8s 环境（40001）
	_, err = svc.PromoteDeployment(ctx, okRec.ID, PromoteInput{TargetEnvironmentID: hostEnv.ID}, actor)
	if !errors.As(err, &ae) || ae.Code != 40001 {
		t.Fatalf("expected 40001 validation for host environment target, got: %v", err)
	}
}

func TestHarborTagExistsAndPromoteCrossRepoPrecheck(t *testing.T) {
	registry.SetAllowPrivateEndpoints(true)
	t.Cleanup(func() { registry.SetAllowPrivateEndpoints(false) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2.0/projects/uat/repositories/demo-app/artifacts/v1.0.0" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"digest":"sha256:aaa"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client := registry.NewHarborClient(srv.URL, "u", "p")
	ok, err := client.TagExists(context.Background(), "uat/demo-app", "v1.0.0")
	if err != nil {
		if strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("sandbox blocks loopback HTTP: %v", err)
		}
		t.Fatalf("TagExists(existing) error: %v", err)
	}
	if !ok {
		t.Fatalf("expected TagExists=true for v1.0.0")
	}
	ok, err = client.TagExists(context.Background(), "uat/demo-app", "missing-tag")
	if err != nil {
		t.Fatalf("TagExists(missing) error: %v", err)
	}
	if ok {
		t.Fatalf("expected TagExists=false for missing-tag")
	}

	// 验证 PromoteDeployment 在目标环境仓库缺失该 Tag 时快速失败（HTTP 400 / 40001）
	db := testServiceDB(t)
	ctx := context.Background()
	appRepo := repository.NewApplicationRepository(db)
	envRepo := repository.NewEnvironmentRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)
	approvalRepo := repository.NewApprovalRepository(db)
	eventRepo := repository.NewPlatformEventRepository(db)
	buildCfgRepo := repository.NewApplicationBuildConfigRepository(db)

	suffix := uuid.NewString()[:8]
	app := &model.Application{Name: "promote-precheck-" + suffix, RegistryType: "harbor", RegistryURL: srv.URL + "/dist"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("create app: %v", err)
	}
	devEnv := &model.Environment{
		Name: "dev-pre-" + suffix, EnvType: model.EnvTypeGitOps, IsActive: true,
		K8sClusterURL: "https://k8s-dev.local", ArgoCDURL: "https://argo-dev.local", ArgoCDToken: "tok",
	}
	uatEnv := &model.Environment{
		Name: "uat-pre-" + suffix, EnvType: model.EnvTypeGitOps, IsActive: true,
		K8sClusterURL: "https://k8s-uat.local", ArgoCDURL: "https://argo-uat.local", ArgoCDToken: "tok",
	}
	for _, e := range []*model.Environment{devEnv, uatEnv} {
		if err := db.Create(e).Error; err != nil {
			t.Fatalf("create env: %v", err)
		}
	}
	if err := buildCfgRepo.Save(ctx, &model.ApplicationBuildConfig{
		ApplicationID: app.ID,
		EnvironmentID: uatEnv.ID,
		RegistryType:  "harbor",
		RegistryURL:   srv.URL + "/uat",
	}); err != nil {
		t.Fatalf("save uat build config: %v", err)
	}
	srcRec := &model.DeploymentRecord{
		ApplicationID: app.ID,
		EnvironmentID: devEnv.ID,
		ImageTag:      "missing-in-uat",
		Status:        model.DeploymentStatusSuccess,
		Operator:      "dev",
	}
	if err := db.Create(srcRec).Error; err != nil {
		t.Fatalf("create srcRec: %v", err)
	}

	appSvc := NewApplicationService(appRepo, registry.NewManager("u", "p", "", ""), nil, envRepo, deployRepo, nil, DefaultArgoCDClientFactory)
	appSvc.buildConfigs = buildCfgRepo

	deploySvc := NewDeploymentService(appRepo, envRepo, deployRepo, DefaultArgoCDClientFactory, approvalRepo, eventRepo, 0)
	deploySvc.SetApplicationService(appSvc)

	actor := middleware.CurrentUser{ID: uuid.NewString(), Username: "admin", Role: model.RoleAdmin}
	_, err = deploySvc.PromoteDeployment(ctx, srcRec.ID, PromoteInput{TargetEnvironmentID: uatEnv.ID}, actor)
	var ae *errx.AppError
	if !errors.As(err, &ae) || ae.Code != 40001 || !strings.Contains(ae.Message, "不存在版本 missing-in-uat") {
		t.Fatalf("expected 40001 missing tag error, got: %v", err)
	}
}
