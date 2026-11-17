package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// 3.4: started_at 已写、ArgoCD 镜像参数未写完成的窗口内，外部 sync 的旧
// Healthy/Synced Webhook 不得直接收敛 success——收敛前比对 ArgoCD 应用
// image.tag 参数与记录目标镜像，防止「目标镜像未部署即标成功」
func TestWebhookSuccessRequiresTargetImageParam(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}); err != nil {
		t.Fatal(err)
	}
	var paramTag atomic.Value
	paramTag.Store("current")
	argo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/api/v1/applications/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		tag, _ := paramTag.Load().(string)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"metadata": map[string]any{"name": strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")},
			"spec": map[string]any{
				"source": map[string]any{
					"repoURL": "https://git.example.com/config.git", "targetRevision": "master", "path": "templates/generic",
					"helm": map[string]any{"parameters": []any{map[string]any{"name": "image.tag", "value": tag}}},
				},
			},
			"status": map[string]any{
				"health":  map[string]string{"status": "Healthy"},
				"sync":    map[string]string{"status": "Synced"},
				"summary": map[string]any{"images": []string{"registry.example.com/team/app:" + tag}},
			},
		})
	}))
	t.Cleanup(argo.Close)

	record := seedDeploymentFixture(t, db, model.DeploymentStatusRunning, "admin", argo.URL, nil)
	now := time.Now()
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", record.ID).
		Updates(map[string]any{"image_tag": "v2", "started_at": &now}).Error; err != nil {
		t.Fatal(err)
	}
	apps := repository.NewApplicationRepository(db)
	envs := repository.NewEnvironmentRepository(db)
	deploys := repository.NewDeploymentRepository(db)
	svc := NewDeploymentService(apps, envs, deploys, DefaultArgoCDClientFactory, repository.NewApprovalRepository(db), nil, time.Hour)

	// Argocd 应用 image.tag 仍为旧镜像（外部 sync 滞后窗口）：不得收敛 success
	if _, handled, err := svc.HandleArgoCDStatusChange(context.Background(), record.ArgoCDApplicationName, "Healthy", "Synced"); err != nil || handled {
		t.Fatalf("stale external sync must not converge success: handled=%v err=%v", handled, err)
	}
	saved, err := deploys.FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != model.DeploymentStatusRunning {
		t.Fatalf("record must stay running until target image deployed: %s", saved.Status)
	}

	// ArgoCD 参数写入目标镜像后，Healthy/Synced 正常收敛 success
	paramTag.Store("v2")
	if _, handled, err := svc.HandleArgoCDStatusChange(context.Background(), record.ArgoCDApplicationName, "Healthy", "Synced"); err != nil || !handled {
		t.Fatalf("target image param must converge success: handled=%v err=%v", handled, err)
	}
	saved, err = deploys.FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != model.DeploymentStatusSuccess {
		t.Fatalf("record should converge success: %s", saved.Status)
	}
}

// 3.4 补充回归：旧镜像仍在线且 Degraded 时，Degraded Webhook 不得归因尚未落地
// 的目标部署（与轮询 A3 同口径：Degraded 仅在目标镜像到达后判失败）；
// 目标镜像生效后的 Degraded 才收敛 failed
func TestWebhookDegradedRequiresTargetImageParam(t *testing.T) {
	db := testServiceDB(t)
	// fake 初始旧镜像 current + Degraded：模拟「目标 v2 从未落地、旧镜像 Degraded」
	argo, keeper := newFakeArgoWriter(t, "current", "Degraded", "Synced")
	record := seedStartedFixture(t, db, argo.URL)

	apps := repository.NewApplicationRepository(db)
	envs := repository.NewEnvironmentRepository(db)
	deploys := repository.NewDeploymentRepository(db)
	svc := NewDeploymentService(apps, envs, deploys, DefaultArgoCDClientFactory, repository.NewApprovalRepository(db), nil, time.Hour)

	// ArgoCD image.tag 仍为旧镜像：Degraded Webhook 不得收敛 failed
	if _, handled, err := svc.HandleArgoCDStatusChange(context.Background(), record.ArgoCDApplicationName, "Degraded", "Synced"); err != nil || handled {
		t.Fatalf("stale Degraded on old image must not converge failed: handled=%v err=%v", handled, err)
	}
	saved, err := deploys.FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != model.DeploymentStatusRunning {
		t.Fatalf("record must stay running while old image Degraded: %s", saved.Status)
	}

	// 目标镜像 v2 生效（spec 参数与 live 镜像均已切换）后 Degraded：归因本次部署，收敛 failed
	keeper.setImageTag("v2")
	keeper.setLiveTag("v2")
	if _, handled, err := svc.HandleArgoCDStatusChange(context.Background(), record.ArgoCDApplicationName, "Degraded", "Synced"); err != nil || !handled {
		t.Fatalf("Degraded after target image reached must converge failed: handled=%v err=%v", handled, err)
	}
	saved, err = deploys.FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != model.DeploymentStatusFailed {
		t.Fatalf("record should converge failed after target image reached: %s", saved.Status)
	}
}

// 3.5: 轮询超时即判 failed 停止跟踪后，集群实际收敛无对齐——reconciler 对
// started_at 超过 pollTimeout+宽限仍 running 的记录按 ArgoCD 实际状态收敛：
// 达到目标镜像且 Healthy/Synced 补收敛 success，其余收敛 failed，不可达跳过
func TestReconcileTimedOutDeployments(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}); err != nil {
		t.Fatal(err)
	}
	var paramTag atomic.Value
	paramTag.Store("v2")
	argo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		tag, _ := paramTag.Load().(string)
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/api/v1/applications/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"metadata": map[string]any{"name": strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")},
			"spec": map[string]any{
				"source": map[string]any{
					"repoURL": "https://git.example.com/config.git", "targetRevision": "master", "path": "templates/generic",
					"helm": map[string]any{"parameters": []any{map[string]any{"name": "image.tag", "value": tag}}},
				},
			},
			"status": map[string]any{
				"health":  map[string]string{"status": "Healthy"},
				"sync":    map[string]string{"status": "Synced"},
				"summary": map[string]any{"images": []string{"registry.example.com/team/app:" + tag}},
			},
		})
	}))
	t.Cleanup(argo.Close)

	apps := repository.NewApplicationRepository(db)
	envs := repository.NewEnvironmentRepository(db)
	deploys := repository.NewDeploymentRepository(db)
	svc := NewDeploymentService(apps, envs, deploys, DefaultArgoCDClientFactory, repository.NewApprovalRepository(db), nil, time.Hour)

	stale := time.Now().Add(-30 * time.Minute)
	reached := seedDeploymentFixture(t, db, model.DeploymentStatusRunning, "admin", argo.URL, nil)
	notReached := seedDeploymentFixture(t, db, model.DeploymentStatusRunning, "admin", argo.URL, nil)
	unreachable := seedDeploymentFixture(t, db, model.DeploymentStatusRunning, "admin", "https://argo-unreachable.invalid", nil)
	for _, rec := range []*model.DeploymentRecord{reached, notReached, unreachable} {
		if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", rec.ID).
			Update("started_at", stale).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", reached.ID).
		Update("image_tag", "v2").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", notReached.ID).
		Update("image_tag", "v3").Error; err != nil {
		t.Fatal(err)
	}

	if _, err := svc.ReconcileTimedOutDeployments(context.Background()); err != nil {
		t.Fatal(err)
	}

	for name, want := range map[string]string{
		reached.ID:     model.DeploymentStatusSuccess,
		notReached.ID:  model.DeploymentStatusFailed,
		unreachable.ID: model.DeploymentStatusRunning,
	} {
		saved, err := deploys.FindByID(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Status != want {
			t.Fatalf("record %s reconciled to %s, want %s", saved.ID, saved.Status, want)
		}
	}
}

// E5-4 发现 41 回归：image.tag 参数是平台自己写入的 spec，写入后 ArgoCD 有约
// 20s 的陈旧窗口——status 仍是旧工作负载的 Healthy/Synced（summary 镜像未切换）。
// 仅比对 spec 参数会在旧镜像上收敛 success（假成功）。收敛必须同时看到 live
// 镜像列表（summary.images）里出现目标 tag
func TestWebhookSuccessRequiresLiveTargetImage(t *testing.T) {
	db := testServiceDB(t)
	// spec 已写 v2、live 仍是 current、陈旧 Healthy/Synced：复现假成功窗口
	argo, keeper := newFakeArgoWriter(t, "v2", "Healthy", "Synced")
	keeper.setLiveTag("current")
	record := seedStartedFixture(t, db, argo.URL)
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", record.ID).
		Update("image_tag", "v2").Error; err != nil {
		t.Fatal(err)
	}

	apps := repository.NewApplicationRepository(db)
	envs := repository.NewEnvironmentRepository(db)
	deploys := repository.NewDeploymentRepository(db)
	svc := NewDeploymentService(apps, envs, deploys, DefaultArgoCDClientFactory, repository.NewApprovalRepository(db), nil, time.Hour)

	if _, handled, err := svc.HandleArgoCDStatusChange(context.Background(), record.ArgoCDApplicationName, "Healthy", "Synced"); err != nil || handled {
		t.Fatalf("stale live image must not converge success: handled=%v err=%v", handled, err)
	}
	saved, err := deploys.FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != model.DeploymentStatusRunning {
		t.Fatalf("record must stay running until live image switches: %s", saved.Status)
	}

	// live 镜像切换到目标后，同一 Healthy/Synced 才收敛 success
	keeper.setLiveTag("v2")
	if _, handled, err := svc.HandleArgoCDStatusChange(context.Background(), record.ArgoCDApplicationName, "Healthy", "Synced"); err != nil || !handled {
		t.Fatalf("live target image must converge success: handled=%v err=%v", handled, err)
	}
	saved, err = deploys.FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != model.DeploymentStatusSuccess {
		t.Fatalf("record should converge success: %s", saved.Status)
	}
}
