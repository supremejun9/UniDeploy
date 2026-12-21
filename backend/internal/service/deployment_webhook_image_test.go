package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"gorm.io/gorm"
)

func seedDeploymentSnapshot(t *testing.T, db *gorm.DB, record *model.DeploymentRecord, uid string, appliedAt *time.Time) {
	t.Helper()
	saved, err := repository.NewDeploymentRepository(db).FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	target, err := deploymentObservationTarget(saved, saved.Application.GitOps)
	if err != nil {
		t.Fatal(err)
	}
	target.ArgoUID = uid
	record.Target, record.Namespace, record.AppliedAt = &target, target.Namespace, appliedAt
	if err := db.Model(record).Select("target", "namespace", "applied_at").Updates(record).Error; err != nil {
		t.Fatal(err)
	}
}

func TestWebhookRequiresTargetSpecAndLiveImage(t *testing.T) {
	db := testServiceDB(t)
	for _, tc := range []struct {
		health, terminal string
	}{
		{"Healthy", model.DeploymentStatusSuccess},
		{"Degraded", model.DeploymentStatusFailed},
	} {
		t.Run(tc.health, func(t *testing.T) {
			argo, keeper := newFakeArgoWriter(t, "current", tc.health, "Synced")
			record := seedStartedFixture(t, db, argo.URL)
			keeper.seedDeployment(t, db, record, "current", true)
			seedDeploymentSnapshot(t, db, record, "uid-1", record.StartedAt)
			svc := newPollingTestService(t, db, nil)
			check := func(wantHandled bool, status string) {
				t.Helper()
				_, handled, err := svc.HandleArgoCDStatusChange(context.Background(), record.ArgoCDApplicationName)
				if err != nil || handled != wantHandled {
					t.Fatalf("handled=%v, want %v: %v", handled, wantHandled, err)
				}
				if got := recordStatus(t, db, record.ID); got != status {
					t.Fatalf("status=%s, want %s", got, status)
				}
			}
			check(false, model.DeploymentStatusRunning)
			keeper.setImageTag(t, record.ArgoCDApplicationName, "v2")
			check(false, model.DeploymentStatusRunning)
			keeper.setLiveTag("v2")
			check(true, tc.terminal)
			if got := keeper.readCount(); got != 3 {
				t.Fatalf("每次观察只应回读一次 Application，实际 %d", got)
			}
		})
	}
}

func TestWebhookSkipsUnappliedAndAmbiguousRecords(t *testing.T) {
	db := testServiceDB(t)
	argo, keeper := newFakeArgoWriter(t, "v2", "Healthy", "Synced")
	record := seedStartedFixture(t, db, argo.URL)
	keeper.seedDeployment(t, db, record, "v2", true)
	seedDeploymentSnapshot(t, db, record, "uid-1", nil)
	svc := newPollingTestService(t, db, nil)
	checkIgnored := func() {
		t.Helper()
		if _, handled, err := svc.HandleArgoCDStatusChange(context.Background(), record.ArgoCDApplicationName); err != nil || handled {
			t.Fatalf("Webhook 不应推进: handled=%v err=%v", handled, err)
		}
		if keeper.readCount() != 0 || recordStatus(t, db, record.ID) != model.DeploymentStatusRunning {
			t.Fatal("Webhook 不应回读 ArgoCD 或改变在途记录")
		}
	}
	checkIgnored()
	if err := db.Model(record).Update("applied_at", record.StartedAt).Error; err != nil {
		t.Fatal(err)
	}
	otherArgo, otherKeeper := newFakeArgoWriter(t, "v2", "Healthy", "Synced")
	other := seedStartedFixture(t, db, otherArgo.URL)
	if err := db.Model(other).Update("argocd_application_name", record.ArgoCDApplicationName).Error; err != nil {
		t.Fatal(err)
	}
	checkIgnored()
	if otherKeeper.readCount() != 0 || recordStatus(t, db, other.ID) != model.DeploymentStatusRunning {
		t.Fatal("Webhook 不应选择另一个实例的同名记录")
	}
}

func TestWebhookRejectsDriftWithoutUnscopedFallback(t *testing.T) {
	db := testServiceDB(t)
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"UID", func(app map[string]any) { app["metadata"].(map[string]any)["uid"] = "replacement" }},
		{"Git 来源", func(app map[string]any) {
			app["spec"].(map[string]any)["source"].(map[string]any)["targetRevision"] = "other"
		}},
		{"目标集群", func(app map[string]any) {
			app["spec"].(map[string]any)["destination"].(map[string]any)["server"] = "https://other.example"
		}},
		{"项目", func(app map[string]any) { app["spec"].(map[string]any)["project"] = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argo, keeper := newFakeArgoWriter(t, "v2", "Healthy", "Synced")
			record := seedStartedFixture(t, db, argo.URL)
			keeper.seedDeployment(t, db, record, "v2", true)
			seedDeploymentSnapshot(t, db, record, "uid-1", record.StartedAt)
			keeper.mu.Lock()
			tc.change(keeper.apps[record.ArgoCDApplicationName])
			keeper.mu.Unlock()
			svc := newPollingTestService(t, db, nil)
			if _, handled, err := svc.HandleArgoCDStatusChange(context.Background(), record.ArgoCDApplicationName); err == nil || handled {
				t.Fatalf("归属变化不得收敛: handled=%v err=%v", handled, err)
			}
			if keeper.readCount() != 1 || recordStatus(t, db, record.ID) != model.DeploymentStatusRunning {
				t.Fatal("归属变化后只应回读一次，不得退回无项目查询")
			}
		})
	}
}

func TestReconcileTimedOutDeployments(t *testing.T) {
	db := testServiceDB(t)
	argo, keeper := newFakeArgoWriter(t, "v2", "Healthy", "Synced")
	unavailable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(unavailable.Close)
	svc := newPollingTestService(t, db, nil)
	svc.pollTimeout = 10 * time.Minute
	// 本用例聚焦定时对账：Sweep 会为恢复记录启动 20ms 后台轮询，
	// 轮询与下方 Reconcile 断言共享 DB/假 Argo 状态，会产生时序竞态。
	// 关闭轮询准入，确保对账结果只由显式调用推进。
	svc.SetPollingGate(func() bool { return false })

	ctx := context.Background()
	reached := seedStartedFixture(t, db, argo.URL)
	keeper.seedDeployment(t, db, reached, "v2", true)
	seedDeploymentSnapshot(t, db, reached, "uid-1", reached.StartedAt)
	notReached := seedStartedFixture(t, db, argo.URL)
	keeper.seedDeployment(t, db, notReached, "v3", true)
	seedDeploymentSnapshot(t, db, notReached, "uid-2", notReached.StartedAt)
	unreachable := seedStartedFixture(t, db, unavailable.URL)
	seedDeploymentSnapshot(t, db, unreachable, "uid-unavailable", unreachable.StartedAt)
	unapplied := seedStartedFixture(t, db, argo.URL)
	seedDeploymentSnapshot(t, db, unapplied, "", nil)
	for _, rec := range []*model.DeploymentRecord{reached, notReached, unreachable, unapplied} {
		if err := db.Model(rec).Update("started_at", time.Now().Add(-11*time.Minute)).Error; err != nil {
			t.Fatal(err)
		}
	}
	if recovered, expired, err := svc.SweepOrphanedDeployments(ctx); err != nil || recovered != 3 || expired != 1 {
		t.Fatalf("应恢复三条新近确认的观察，只结束未确认且未派发的记录: recovered=%d expired=%d err=%v", recovered, expired, err)
	}
	if n, err := svc.ReconcileTimedOutDeployments(ctx); err != nil || n != 0 || keeper.readCount() != 0 {
		t.Fatalf("宽限期内不应提前结束已写入的发布: n=%d err=%v", n, err)
	}
	for _, rec := range []*model.DeploymentRecord{reached, notReached, unreachable} {
		if got := recordStatus(t, db, rec.ID); got != model.DeploymentStatusRunning {
			t.Fatalf("宽限期内应保持 running，实际 %s", got)
		}
		if err := db.Model(rec).Update("applied_at", time.Now().Add(-16*time.Minute)).Error; err != nil {
			t.Fatal(err)
		}
	}
	if n, err := svc.ReconcileTimedOutDeployments(ctx); err != nil || n != 2 {
		t.Fatalf("对账应推进两条有明确证据的记录: n=%d err=%v", n, err)
	}
	for id, want := range map[string]string{
		reached.ID: model.DeploymentStatusSuccess, notReached.ID: model.DeploymentStatusFailed,
		unreachable.ID: model.DeploymentStatusRunning, unapplied.ID: model.DeploymentStatusFailed,
	} {
		if got := recordStatus(t, db, id); got != want {
			t.Fatalf("record %s=%s, want %s", id, got, want)
		}
	}
	if keeper.writeCount() != 0 {
		t.Fatal("超时观察不得重放外部写入")
	}
}

func TestDeploymentStatusRejectsReplacementAfterCacheExpires(t *testing.T) {
	db := testServiceDB(t)
	argo, keeper := newFakeArgoWriter(t, "v3", "Healthy", "Synced")
	record := seedStartedFixture(t, db, argo.URL)
	keeper.seedDeployment(t, db, record, "v3", true)
	seedDeploymentSnapshot(t, db, record, "uid-1", record.StartedAt)
	svc := newPollingTestService(t, db, nil)
	svc.SetStatusCacheTTLForTest(0)
	result, err := svc.GetDeploymentStatus(context.Background(), record.ID)
	if err != nil || result.Error != "" || result.Argocd == nil || result.Argocd.Health != "Healthy" {
		t.Fatalf("历史 tag 与当前 tag 不同仍应展示当前状态: %+v err=%v", result, err)
	}
	keeper.mu.Lock()
	keeper.apps[record.ArgoCDApplicationName]["metadata"].(map[string]any)["uid"] = "replacement"
	keeper.mu.Unlock()
	if _, handled, err := svc.HandleArgoCDStatusChange(context.Background(), record.ArgoCDApplicationName); !errors.Is(err, errDeploymentTargetDrift) || handled {
		t.Fatalf("Webhook 应识别应用已替换: handled=%v err=%v", handled, err)
	}
	result, err = svc.GetDeploymentStatus(context.Background(), record.ID)
	if err != nil || result.Error == "" || result.Argocd != nil || len(result.Resources) != 0 {
		t.Fatalf("对象替换后不得返回旧快照: %+v err=%v", result, err)
	}
}
