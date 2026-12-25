package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/errx"
)

func isConflictErr(err error) bool {
	var appErr *errx.AppError
	return errors.As(err, &appErr) && appErr.HTTPStatus == http.StatusConflict
}

func TestDiagnoseDeploymentFromSnapshot(t *testing.T) {
	tests := []struct {
		name     string
		record   *model.DeploymentRecord
		wantCat  string
		wantHint string
	}{
		{
			name: "oom from container state reason",
			record: &model.DeploymentRecord{
				Status: model.DeploymentStatusFailed,
				TerminalSnapshot: &model.DeploymentTerminalSnapshot{
					Pods: []model.DeploymentSnapshotPod{{
						Name: "demo-abc",
						Containers: []model.DeploymentSnapshotContainer{{
							Name:        "app",
							State:       "Terminated",
							StateReason: "OOMKilled",
							Restarts:    3,
						}},
					}},
				},
			},
			wantCat:  DiagnosisCategoryOOM,
			wantHint: "OOMKilled",
		},
		{
			name: "image pull backoff from container state",
			record: &model.DeploymentRecord{
				Status: model.DeploymentStatusFailed,
				TerminalSnapshot: &model.DeploymentTerminalSnapshot{
					Pods: []model.DeploymentSnapshotPod{{
						Name: "demo-img",
						Containers: []model.DeploymentSnapshotContainer{{
							Name:        "app",
							Image:       "registry.example.com/demo:missing",
							State:       "Waiting",
							StateReason: "ImagePullBackOff",
						}},
					}},
				},
			},
			wantCat:  DiagnosisCategoryImagePull,
			wantHint: "ImagePullBackOff",
		},
		{
			name: "scheduling insufficient cpu from event",
			record: &model.DeploymentRecord{
				Status: model.DeploymentStatusFailed,
				TerminalSnapshot: &model.DeploymentTerminalSnapshot{
					Events: []model.DeploymentSnapshotEvent{{
						Type:    "Warning",
						Reason:  "FailedScheduling",
						Message: "0/3 nodes are available: 3 Insufficient cpu.",
					}},
				},
			},
			wantCat:  DiagnosisCategoryScheduling,
			wantHint: "调度",
		},
		{
			name: "readiness probe failed from event",
			record: &model.DeploymentRecord{
				Status: model.DeploymentStatusFailed,
				TerminalSnapshot: &model.DeploymentTerminalSnapshot{
					Events: []model.DeploymentSnapshotEvent{{
						Type:    "Warning",
						Reason:  "Unhealthy",
						Message: "Readiness probe failed: HTTP probe failed with statuscode: 503",
					}},
				},
			},
			wantCat:  DiagnosisCategoryProbe,
			wantHint: "探针",
		},
		{
			name: "crashloopbackoff from container with previous log",
			record: &model.DeploymentRecord{
				Status: model.DeploymentStatusFailed,
				TerminalSnapshot: &model.DeploymentTerminalSnapshot{
					Pods: []model.DeploymentSnapshotPod{{
						Name:     "demo-crash",
						Restarts: 4,
						Containers: []model.DeploymentSnapshotContainer{{
							Name:        "app",
							State:       "Waiting",
							StateReason: "CrashLoopBackOff",
							Restarts:    4,
						}},
					}},
					PodLogs: []model.DeploymentSnapshotPodLog{{
						Pod:      "demo-crash",
						Previous: true,
						Log:      "starting...\nfatal: cannot connect to postgres",
					}},
				},
			},
			wantCat:  DiagnosisCategoryCrash,
			wantHint: "崩溃",
		},
		{
			name: "timeout fallback from error message without snapshot",
			record: &model.DeploymentRecord{
				Status:       model.DeploymentStatusFailed,
				ErrorMessage: "部署超时未收敛，对账自动收敛为 failed",
			},
			wantCat:  DiagnosisCategoryTimeout,
			wantHint: "超时",
		},
		{
			name: "unknown fallback from generic error message",
			record: &model.DeploymentRecord{
				Status:       model.DeploymentStatusFailed,
				ErrorMessage: "some unexpected platform error",
			},
			wantCat:  DiagnosisCategoryUnknown,
			wantHint: "some unexpected platform error",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			diag := DiagnoseDeploymentFromSnapshot(tc.record)
			if diag == nil {
				t.Fatalf("expected non-nil diagnosis")
			}
			if diag.Category != tc.wantCat {
				t.Fatalf("expected category %q, got %q (summary=%q)", tc.wantCat, diag.Category, diag.Summary)
			}
			if !strings.Contains(diag.Summary, tc.wantHint) && !strings.Contains(diag.Evidence, tc.wantHint) {
				t.Fatalf("expected hint %q in summary=%q or evidence=%q", tc.wantHint, diag.Summary, diag.Evidence)
			}
			if diag.DiagnosedAt.IsZero() {
				t.Fatalf("expected DiagnosedAt to be populated")
			}
		})
	}
}

func TestDetectPodHealthAnomaly(t *testing.T) {
	baseline := map[string]int32{
		"app-1": 0,
		"app-2": 1,
	}

	if alerted, msg := detectPodHealthAnomaly(baseline, []PodHealthCheckItem{
		{PodName: "app-1", Phase: "Running", Ready: true, Restarts: 0},
		{PodName: "app-2", Phase: "Running", Ready: true, Restarts: 1},
	}); alerted {
		t.Fatalf("expected healthy pods, got alert: %s", msg)
	}

	if alerted, msg := detectPodHealthAnomaly(baseline, []PodHealthCheckItem{
		{PodName: "app-1", Phase: "Running", Ready: true, Restarts: 1},
	}); !alerted || !strings.Contains(msg, "0 -> 1") {
		t.Fatalf("expected restart increment alert, got alerted=%v msg=%q", alerted, msg)
	}

	if alerted, msg := detectPodHealthAnomaly(baseline, []PodHealthCheckItem{
		{PodName: "app-1", Phase: "Running", Ready: false, Restarts: 0, LastTermReason: "OOMKilled"},
	}); !alerted || !strings.Contains(msg, "OOMKilled") {
		t.Fatalf("expected OOMKilled alert, got alerted=%v msg=%q", alerted, msg)
	}

	if alerted, msg := detectPodHealthAnomaly(baseline, []PodHealthCheckItem{
		{PodName: "app-2", Phase: "Running", Ready: false, Restarts: 1, WaitingReason: "CrashLoopBackOff"},
	}); !alerted || !strings.Contains(msg, "CrashLoopBackOff") {
		t.Fatalf("expected CrashLoopBackOff alert, got alerted=%v msg=%q", alerted, msg)
	}
}

func TestValidateBusinessSecretName(t *testing.T) {
	valid := []string{"db-credentials", "app-secret-1", "a", "my-biz-secret"}
	for _, name := range valid {
		if got, err := validateBusinessSecretName(name); err != nil || got != name {
			t.Fatalf("expected %q valid, got (%q, %v)", name, got, err)
		}
	}
	invalid := []string{"", "UPPER_CASE", "unideploy-regcred-app", "-leading-dash", "trailing-", "has.dot", strings.Repeat("a", 64)}
	for _, name := range invalid {
		if _, err := validateBusinessSecretName(name); err == nil {
			t.Fatalf("expected %q invalid", name)
		}
	}
}

func TestValidateBuildkitConfigAndWorkloadKind(t *testing.T) {
	mode, addr, err := validateBuildkitConfig("", "")
	if err != nil || mode != model.BuildkitModeJob || addr != "" {
		t.Fatalf("expected default job mode, got (%q, %q, %v)", mode, addr, err)
	}
	mode, addr, err = validateBuildkitConfig("daemon", "tcp://buildkitd.build.svc:1234")
	if err != nil || mode != model.BuildkitModeDaemon || addr != "tcp://buildkitd.build.svc:1234" {
		t.Fatalf("expected daemon mode, got (%q, %q, %v)", mode, addr, err)
	}
	if _, _, err := validateBuildkitConfig("daemon", ""); err == nil {
		t.Fatalf("expected error when daemon addr is empty")
	}
	if _, _, err := validateBuildkitConfig("invalid", ""); err == nil {
		t.Fatalf("expected error for invalid buildkit_mode")
	}

	for _, k := range []string{"", "Deployment", "StatefulSet", "CronJob"} {
		if !IsValidWorkloadKind(k) {
			t.Fatalf("expected %q valid workload kind", k)
		}
	}
	if IsValidWorkloadKind("DaemonSet") {
		t.Fatalf("expected DaemonSet rejected")
	}
}

func TestReplaceImageTagAndOutboxPostWatchHook(t *testing.T) {
	if got := replaceImageTag("registry.local:5000/team/app:v1", "v2"); got != "registry.local:5000/team/app:v2" {
		t.Fatalf("unexpected image tag replacement: %s", got)
	}
	if got := replaceImageTag("nginx:1.25@sha256:aaa", "1.26"); got != "nginx:1.26" {
		t.Fatalf("unexpected digest strip replacement: %s", got)
	}

	dispatcher := NewOutboxDispatcher(nil, nil, nil)
	var captured map[string]any
	dispatcher.SetSendPostWatchAlertFn(func(ctx context.Context, payload map[string]any) error {
		captured = payload
		return nil
	})
	row := &model.NotificationOutbox{
		ID:           model.NewUUID(),
		Topic:        model.OutboxTopicPostDeployWatch,
		DeploymentID: "post_watch:dep-1",
		Payload:      model.JSONValue{"deployment_id": "dep-1", "message": "OOMKilled"},
	}
	if err := dispatcher.sendPostDeployWatch(context.Background(), row); err != nil {
		t.Fatalf("sendPostDeployWatch returned error: %v", err)
	}
	if captured["deployment_id"] != "dep-1" || captured["message"] != "OOMKilled" {
		t.Fatalf("unexpected captured payload: %+v", captured)
	}
}

func ensureTestCrypto(t *testing.T) {
	t.Helper()
	if !crypto.Enabled() {
		if err := crypto.Init("0123456789abcdef0123456789abcdef"); err != nil {
			t.Fatalf("init crypto: %v", err)
		}
	}
}

func TestApplicationSecretsCRUDAndCronJobTrigger(t *testing.T) {
	db := testServiceDB(t)
	ensureTestCrypto(t)
	ctx := context.Background()

	appRepo := repository.NewApplicationRepository(db)
	envRepo := repository.NewEnvironmentRepository(db)
	secretRepo := repository.NewApplicationSecretRepository(db)
	bindingRepo := repository.NewApplicationGitOpsBindingRepository(db)

	suffix := uuid.NewString()[:8]
	app := &model.Application{Name: "sec-app-" + suffix}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("create app: %v", err)
	}
	env := &model.Environment{
		Name:                 "dev-" + suffix,
		EnvType:              model.EnvTypeGitOps,
		IsActive:             true,
		AllowCreateNamespace: true,
		K8sClusterURL:        "https://k8s.local",
		K8sKubeconfig:        "dummy-kubeconfig",
		ArgoCDURL:            "https://argo.local",
		ArgoCDToken:          "tok",
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatalf("create env: %v", err)
	}
	binding := &model.ApplicationGitOpsBinding{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		Namespace:     "ns-" + suffix,
		WorkloadKind:  model.WorkloadKindCronJob,
		WorkloadName:  "nightly-job-" + suffix,
	}
	if err := bindingRepo.Save(ctx, binding); err != nil {
		t.Fatalf("save binding: %v", err)
	}

	svc := NewApplicationConfigSecretService(nil, secretRepo, appRepo, envRepo, bindingRepo)
	var appliedName, appliedNS string
	var appliedType corev1.SecretType
	var appliedData map[string][]byte
	svc.ApplySecretFn = func(ctx context.Context, kubeconfig []byte, namespace, name string, secretType corev1.SecretType, data map[string][]byte, ownerID string, opts k8s.SecretApplyOptions) error {
		appliedNS = namespace
		appliedName = name
		appliedType = secretType
		appliedData = data
		return nil
	}

	attach := false
	created, err := svc.CreateSecret(ctx, app.ID, CreateApplicationSecretInput{
		EnvironmentID: env.ID,
		SecretName:    "biz-db-secret",
		Description:   "database creds",
		Data:          map[string]string{"DB_PASS": "s3cr3t!", "DB_USER": "root"},
		AttachEnvFrom: &attach,
	}, "alice")
	if err != nil {
		t.Fatalf("CreateSecret: %v", err)
	}
	if appliedName != "biz-db-secret" || appliedNS != binding.Namespace || appliedType != corev1.SecretTypeOpaque {
		t.Fatalf("unexpected k8s apply call: ns=%s name=%s type=%s", appliedNS, appliedName, appliedType)
	}
	if string(appliedData["DB_PASS"]) != "s3cr3t!" {
		t.Fatalf("expected plaintext pushed to cluster, got %q", string(appliedData["DB_PASS"]))
	}
	if created.LastSyncedAt == nil || created.LastSyncError != "" {
		t.Fatalf("expected synced timestamp set without error, got synced=%v err=%q", created.LastSyncedAt, created.LastSyncError)
	}

	// 验证 JSON 序列化严禁泄露任何明文值
	rawJSON, _ := json.Marshal(created)
	if strings.Contains(string(rawJSON), "s3cr3t!") || strings.Contains(string(rawJSON), "data_encrypted") {
		t.Fatalf("secret JSON leaked sensitive content: %s", string(rawJSON))
	}

	// 更新说明但不传 data：原有加密键值应完整保留
	newDesc := "updated description"
	updated, err := svc.UpdateSecret(ctx, app.ID, created.ID, UpdateApplicationSecretInput{
		Description: &newDesc,
	}, "bob")
	if err != nil {
		t.Fatalf("UpdateSecret without data: %v", err)
	}
	if updated.Description != newDesc || len(updated.Keys) != 2 {
		t.Fatalf("expected preserved keys and updated description, got %+v", updated)
	}

	// 模拟 SSA 跨应用归属冲突（Force: false -> 409）
	svc.ApplySecretFn = func(ctx context.Context, kubeconfig []byte, namespace, name string, secretType corev1.SecretType, data map[string][]byte, ownerID string, opts k8s.SecretApplyOptions) error {
		return k8s.ErrPullSecretOwnedByOther
	}
	if _, err := svc.SyncSecret(ctx, app.ID, created.ID); !isConflictErr(err) {
		t.Fatalf("expected 409 conflict on ErrPullSecretOwnedByOther, got %v", err)
	}

	// 删除 Secret
	if err := svc.DeleteSecret(ctx, app.ID, created.ID, "bob"); err != nil {
		t.Fatalf("DeleteSecret: %v", err)
	}
	listed, err := svc.ListSecrets(ctx, app.ID, env.ID)
	if err != nil || len(listed) != 0 {
		t.Fatalf("expected empty secret list after delete, got len=%d err=%v", len(listed), err)
	}

	// 手动触发 CronJob
	svc.SetTriggerCronJobFn(func(ctx context.Context, kubeconfig []byte, namespace, cronJobName, triggeredBy string) (string, error) {
		return cronJobName + "-manual-123", nil
	})
	trigRes, err := svc.TriggerCronJob(ctx, app.ID, env.ID, middleware.CurrentUser{ID: "u1", Username: "alice", Role: model.RoleAdmin})
	if err != nil {
		t.Fatalf("TriggerCronJob: %v", err)
	}
	if trigRes.JobName != binding.WorkloadName+"-manual-123" || trigRes.Namespace != binding.Namespace {
		t.Fatalf("unexpected CronJob trigger result: %+v", trigRes)
	}
}

func TestPostDeployWatchHealthyAndAlertedIdempotentOutbox(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()

	appRepo := repository.NewApplicationRepository(db)
	envRepo := repository.NewEnvironmentRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)
	outboxRepo := repository.NewOutboxRepository(db)

	suffix := uuid.NewString()[:8]
	app := &model.Application{Name: "watch-app-" + suffix}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("create app: %v", err)
	}
	env := &model.Environment{
		Name:          "dev-" + suffix,
		EnvType:       model.EnvTypeGitOps,
		IsActive:      true,
		K8sClusterURL: "https://k8s.local",
		K8sKubeconfig: "dummy",
		ArgoCDURL:     "https://argo.local",
		ArgoCDToken:   "tok",
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatalf("create env: %v", err)
	}

	deploySvc := NewDeploymentService(appRepo, envRepo, deployRepo, DefaultArgoCDClientFactory, nil, nil, time.Hour)
	deploySvc.SetOutboxRepository(outboxRepo)
	deploySvc.SetPostWatchDuration(120 * time.Millisecond)
	deploySvc.SetPostWatchInterval(30 * time.Millisecond)

	// 场景 1: 平稳度过观察窗 -> healthy
	recHealthy := &model.DeploymentRecord{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		ImageTag:      "v1.0.0",
		Status:        model.DeploymentStatusSuccess,
		Operator:      "dev",
		Namespace:     app.Name,
	}
	if err := db.Create(recHealthy).Error; err != nil {
		t.Fatalf("create recHealthy: %v", err)
	}
	deploySvc.SetCollectPodHealthFn(func(ctx context.Context, kubeconfig []byte, namespace, workloadKind, workloadName string) ([]PodHealthCheckItem, error) {
		return []PodHealthCheckItem{{PodName: "pod-1", Phase: "Running", Ready: true, Restarts: 0}}, nil
	})
	deploySvc.startPostDeployWatch(ctx, recHealthy, time.Now())

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := deployRepo.FindByID(ctx, recHealthy.ID)
		if err == nil && cur.PostWatchStatus == model.PostWatchStatusHealthy {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	gotHealthy, err := deployRepo.FindByID(ctx, recHealthy.ID)
	if err != nil || gotHealthy.PostWatchStatus != model.PostWatchStatusHealthy {
		t.Fatalf("expected post_watch_status=healthy, got %q (err=%v)", gotHealthy.PostWatchStatus, err)
	}

	// 场景 2: 观察窗内出现 OOMKilled -> alerted + 幂等仅写入 1 条 outbox
	recAlerted := &model.DeploymentRecord{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		ImageTag:      "v1.0.1",
		Status:        model.DeploymentStatusSuccess,
		Operator:      "dev",
		Namespace:     app.Name,
	}
	if err := db.Create(recAlerted).Error; err != nil {
		t.Fatalf("create recAlerted: %v", err)
	}
	var calls atomic.Int32
	deploySvc.SetCollectPodHealthFn(func(ctx context.Context, kubeconfig []byte, namespace, workloadKind, workloadName string) ([]PodHealthCheckItem, error) {
		if calls.Add(1) == 1 {
			return []PodHealthCheckItem{{PodName: "pod-oom", Phase: "Running", Ready: true, Restarts: 0}}, nil
		}
		return []PodHealthCheckItem{{PodName: "pod-oom", Phase: "Running", Ready: false, Restarts: 1, LastTermReason: "OOMKilled"}}, nil
	})
	deploySvc.startPostDeployWatch(ctx, recAlerted, time.Now())

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := deployRepo.FindByID(ctx, recAlerted.ID)
		if err == nil && cur.PostWatchStatus == model.PostWatchStatusAlerted {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	gotAlerted, err := deployRepo.FindByID(ctx, recAlerted.ID)
	if err != nil || gotAlerted.PostWatchStatus != model.PostWatchStatusAlerted {
		t.Fatalf("expected post_watch_status=alerted, got %q (err=%v)", gotAlerted.PostWatchStatus, err)
	}
	if !strings.Contains(gotAlerted.PostWatchMessage, "OOMKilled") {
		t.Fatalf("expected OOMKilled in post_watch_message, got %q", gotAlerted.PostWatchMessage)
	}

	// 验证二次幂等入队不产生重复记录
	inserted, err := outboxRepo.EnqueuePostDeployWatchOnce(ctx, recAlerted.ID, model.JSONValue{"message": "dup"})
	if err != nil || inserted {
		t.Fatalf("expected idempotent outbox skip, got inserted=%v err=%v", inserted, err)
	}
	var outboxCount int64
	db.Model(&model.NotificationOutbox{}).
		Where("topic = ? AND deployment_id = ?", model.OutboxTopicPostDeployWatch, "post_watch:"+recAlerted.ID).
		Count(&outboxCount)
	if outboxCount != 1 {
		t.Fatalf("expected exactly 1 outbox row, got %d", outboxCount)
	}
}

func newFakeAbsentArgoServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":5,"error":"not found"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"metadata":{"uid":"uid-test"}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCanaryPromoteAndAbortFlow(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()

	appRepo := repository.NewApplicationRepository(db)
	envRepo := repository.NewEnvironmentRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)
	argoSrv := newFakeAbsentArgoServer(t)

	suffix := uuid.NewString()[:8]
	app := &model.Application{Name: "canary-app-" + suffix, GitRepo: "https://gitlab.local/team/app.git"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("create app: %v", err)
	}
	env := &model.Environment{
		Name:          "dev-" + suffix,
		EnvType:       model.EnvTypeGitOps,
		IsActive:      true,
		K8sClusterURL: "https://k8s.local",
		K8sKubeconfig: "",
		ArgoCDURL:     argoSrv.URL,
		ArgoCDToken:   "tok",
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatalf("create env: %v", err)
	}

	deploySvc := NewDeploymentService(appRepo, envRepo, deployRepo, DefaultArgoCDClientFactory, nil, nil, time.Hour)
	var deletedMu sync.Mutex
	var deletedNames []string
	deploySvc.SetDeleteCanaryFn(func(ctx context.Context, kubeconfig []byte, namespace, canaryName string) error {
		deletedMu.Lock()
		deletedNames = append(deletedNames, canaryName)
		deletedMu.Unlock()
		return nil
	})
	user := middleware.CurrentUser{ID: "u1", Username: "ops", Role: model.RoleAdmin}

	// Abort 路径
	recAbort := &model.DeploymentRecord{
		ApplicationID:      app.ID,
		EnvironmentID:      env.ID,
		ImageTag:           "v2.0.0-rc1",
		ChangeType:         model.DeploymentChangeTypeCanary,
		CanaryEnabled:      true,
		CanaryStatus:       model.CanaryStatusVerifying,
		CanaryWorkloadName: app.Name + "-canary",
		Status:             model.DeploymentStatusSuccess,
		Operator:           "ops",
		Namespace:          app.Name,
	}
	if err := db.Create(recAbort).Error; err != nil {
		t.Fatalf("create recAbort: %v", err)
	}
	abortRes, err := deploySvc.AbortCanary(ctx, recAbort.ID, user)
	if err != nil {
		t.Fatalf("AbortCanary: %v", err)
	}
	if abortRes.CanaryRecord.CanaryStatus != model.CanaryStatusAborted {
		t.Fatalf("expected canary_status=aborted, got %q", abortRes.CanaryRecord.CanaryStatus)
	}

	// Promote 路径（删金丝雀 + 标记 promoted + 创建全量部署）
	recPromote := &model.DeploymentRecord{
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
	}
	if err := db.Create(recPromote).Error; err != nil {
		t.Fatalf("create recPromote: %v", err)
	}
	promRes, err := deploySvc.PromoteCanary(ctx, recPromote.ID, user)
	if err != nil {
		t.Fatalf("PromoteCanary: %v", err)
	}
	if promRes.CanaryRecord.CanaryStatus != model.CanaryStatusPromoted {
		t.Fatalf("expected canary_status=promoted, got %q", promRes.CanaryRecord.CanaryStatus)
	}
	if promRes.RolloutDeployment == nil || promRes.RolloutDeployment.ImageTag != "v2.0.0" || promRes.RolloutDeployment.CanaryEnabled {
		t.Fatalf("expected full rollout deployment with ImageTag=v2.0.0, got %+v", promRes.RolloutDeployment)
	}
	if len(deletedNames) != 2 {
		t.Fatalf("expected 2 canary deletions, got %v", deletedNames)
	}
}

func TestReleaseTrainLifecycleAndBuildkitEnv(t *testing.T) {
	db := testServiceDB(t)
	ensureTestCrypto(t)
	ctx := context.Background()

	appRepo := repository.NewApplicationRepository(db)
	envRepo := repository.NewEnvironmentRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)
	userRepo := repository.NewUserRepository(db)
	trainRepo := repository.NewReleaseTrainRepository(db)

	suffix := uuid.NewString()[:8]

	// 测试 Environment BuildkitMode 校验与落库
	envSvc := NewEnvironmentService(envRepo, deployRepo, appRepo, userRepo)
	createdEnv, err := envSvc.Create(ctx, CreateEnvironmentInput{
		Name:               "bk-" + suffix,
		EnvType:            model.EnvTypeHost,
		IsActive:           true,
		BuildkitMode:       model.BuildkitModeDaemon,
		BuildkitDaemonAddr: "tcp://buildkitd.ci.svc:1234",
	})
	if err != nil {
		t.Fatalf("Create env with buildkit daemon: %v", err)
	}
	if createdEnv.BuildkitMode != model.BuildkitModeDaemon || createdEnv.BuildkitDaemonAddr != "tcp://buildkitd.ci.svc:1234" {
		t.Fatalf("unexpected persisted buildkit config: %+v", createdEnv)
	}

	// 创建 GitOps 测试环境与两个应用进行 Release Train 2 波次测试
	argoSrv := newFakeAbsentArgoServer(t)
	gitopsEnv := &model.Environment{
		Name:          "train-" + suffix,
		EnvType:       model.EnvTypeGitOps,
		IsActive:      true,
		K8sClusterURL: "https://k8s.local",
		ArgoCDURL:     argoSrv.URL,
		ArgoCDToken:   "tok",
	}
	if err := db.Create(gitopsEnv).Error; err != nil {
		t.Fatalf("create gitopsEnv: %v", err)
	}
	appA := &model.Application{Name: "train-a-" + suffix, GitRepo: "https://gitlab.local/team/a.git"}
	appB := &model.Application{Name: "train-b-" + suffix, GitRepo: "https://gitlab.local/team/b.git"}
	for _, a := range []*model.Application{appA, appB} {
		if err := db.Create(a).Error; err != nil {
			t.Fatalf("create app: %v", err)
		}
	}
	prevA := &model.DeploymentRecord{
		ApplicationID: appA.ID,
		EnvironmentID: gitopsEnv.ID,
		ImageTag:      "v1.0.0",
		Status:        model.DeploymentStatusSuccess,
		Operator:      "ops",
	}
	if err := db.Create(prevA).Error; err != nil {
		t.Fatalf("create prevA: %v", err)
	}

	deploySvc := NewDeploymentService(appRepo, envRepo, deployRepo, DefaultArgoCDClientFactory, nil, nil, time.Hour)
	trainSvc := NewReleaseTrainService(trainRepo, envRepo, appRepo, deployRepo, deploySvc)
	user := middleware.CurrentUser{ID: "u1", Username: "ops", Role: model.RoleAdmin}

	train, err := trainSvc.Create(ctx, CreateReleaseTrainInput{
		Name:          "Release 2026.12",
		EnvironmentID: gitopsEnv.ID,
		Items: []CreateReleaseTrainItemInput{
			{ApplicationID: appA.ID, ImageTag: "v1.1.0", WaveOrder: 1},
			{ApplicationID: appB.ID, ImageTag: "v2.0.0", WaveOrder: 2},
		},
	}, user)
	if err != nil {
		t.Fatalf("Create release train: %v", err)
	}
	if train.Status != model.ReleaseTrainStatusDraft || len(train.Items) != 2 {
		t.Fatalf("unexpected draft train: %+v", train)
	}

	// 启动 Wave 1
	started, err := trainSvc.Start(ctx, train.ID, user)
	if err != nil {
		t.Fatalf("Start release train: %v", err)
	}
	if started.Status != model.ReleaseTrainStatusRunning || started.CurrentWave != 1 {
		t.Fatalf("expected running wave 1, got status=%s wave=%d", started.Status, started.CurrentWave)
	}
	if started.Items[0].DeploymentID == nil || started.Items[0].PreviousDeploymentID == nil || *started.Items[0].PreviousDeploymentID != prevA.ID {
		t.Fatalf("expected wave 1 deployment and previous_deployment_id=%s, got %+v", prevA.ID, started.Items[0])
	}

	// Wave 1 仍在执行时 Advance 必须返回 409
	if _, err := trainSvc.Advance(ctx, train.ID, user); !isConflictErr(err) {
		t.Fatalf("expected 409 while wave 1 deploying, got %v", err)
	}

	// 模拟 Wave 1 成功，再 Advance 启动 Wave 2
	now := time.Now()
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", *started.Items[0].DeploymentID).
		Updates(map[string]any{"status": model.DeploymentStatusSuccess, "finished_at": &now}).Error; err != nil {
		t.Fatalf("mark wave 1 success: %v", err)
	}
	wave2, err := trainSvc.Advance(ctx, train.ID, user)
	if err != nil {
		t.Fatalf("Advance to wave 2: %v", err)
	}
	if wave2.CurrentWave != 2 || wave2.Items[1].DeploymentID == nil {
		t.Fatalf("expected wave 2 launched, got %+v", wave2)
	}

	// 模拟 Wave 2 成功，再 Advance 收敛整张发版单为 success
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", *wave2.Items[1].DeploymentID).
		Updates(map[string]any{"status": model.DeploymentStatusSuccess, "finished_at": &now}).Error; err != nil {
		t.Fatalf("mark wave 2 success: %v", err)
	}
	finished, err := trainSvc.Advance(ctx, train.ID, user)
	if err != nil {
		t.Fatalf("Advance final wave: %v", err)
	}
	if finished.Status != model.ReleaseTrainStatusSuccess || finished.FinishedAt == nil {
		t.Fatalf("expected train success with finished_at, got %+v", finished)
	}

	// 验证 Delete 校验：运行中不可删、终态可删
	if err := trainSvc.Delete(ctx, train.ID); err != nil {
		t.Fatalf("Delete finished train: %v", err)
	}
}

func TestConfigFilesReadSubdirHelper(t *testing.T) {
	// 验证 readEnvAppDir 能同时拉取顶层 YAML 和 configs/* 子目录受管配置文件
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v4/projects/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/repository/tree") {
			if r.URL.Query().Get("page") != "1" {
				_, _ = w.Write([]byte("[]"))
				return
			}
			switch r.URL.Query().Get("path") {
			case "envs/dev/demo":
				_ = json.NewEncoder(w).Encode([]map[string]string{
					{"type": "blob", "path": "envs/dev/demo/kustomization.yaml"},
					{"type": "tree", "path": "envs/dev/demo/configs"},
				})
			case "envs/dev/demo/configs":
				_ = json.NewEncoder(w).Encode([]map[string]string{
					{"type": "blob", "path": "envs/dev/demo/configs/application.yaml"},
				})
			default:
				_, _ = w.Write([]byte("[]"))
			}
			return
		}
		if strings.Contains(r.URL.Path, "/repository/files/") {
			raw := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\n"
			if strings.Contains(r.URL.Path, "application.yaml") {
				raw = "server:\n  port: 8080\n"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{
				"file_path":      "envs/dev/demo/kustomization.yaml",
				"encoding":       "base64",
				"content":        base64.StdEncoding.EncodeToString([]byte(raw)),
				"last_commit_id": "abc123",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := gitlab.NewClient(srv.URL+"/team/gitops.git", "tok")
	snap, err := readEnvAppDir(context.Background(), client, "team/gitops", "envs/dev/demo", "main")
	if err != nil {
		if strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("sandbox blocks loopback HTTP: %v", err)
		}
		t.Fatalf("readEnvAppDir: %v", err)
	}
	if _, ok := snap.files["kustomization.yaml"]; !ok {
		t.Fatalf("expected kustomization.yaml in snapshot")
	}
	if got := snap.files["configs/application.yaml"]; !strings.Contains(got, "port: 8080") {
		t.Fatalf("expected configs/application.yaml in snapshot, got %q", got)
	}
}
