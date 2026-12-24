package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
)

func TestSnapshotTrimLogTailBytesUTF8Safe(t *testing.T) {
	short, truncated := trimLogTailBytes("line1\nline2\n", 128)
	if truncated || short != "line1\nline2\n" {
		t.Fatalf("短日志不应被截断: truncated=%v got=%q", truncated, short)
	}

	raw := strings.Repeat("日志行-启动完成-2026\n", 40)
	trimmed, truncated := trimLogTailBytes(raw, 80)
	if !truncated {
		t.Fatal("超长日志应标记 truncated=true")
	}
	if len(trimmed) > 80 {
		t.Fatalf("截断结果超出上限: len=%d", len(trimmed))
	}
	if !strings.HasSuffix(raw, trimmed) {
		t.Fatalf("截断结果应保留尾部内容: got=%q", trimmed)
	}
}

func TestSnapshotSortPodsAnomalyFirst(t *testing.T) {
	now := time.Now()
	older := now.Add(-5 * time.Minute)
	pods := []k8s.WorkloadPod{
		{
			Name:      "pod-healthy",
			Status:    "Running",
			Restarts:  0,
			StartTime: &now,
			Containers: []k8s.ContainerSummary{
				{Name: "app", Ready: true, State: "Running"},
			},
		},
		{
			Name:      "pod-restarted",
			Status:    "Running",
			Restarts:  3,
			StartTime: &older,
			Containers: []k8s.ContainerSummary{
				{Name: "app", Ready: true, State: "Running"},
			},
		},
		{
			Name:      "pod-crashloop",
			Status:    "Running",
			Restarts:  5,
			StartTime: &older,
			Containers: []k8s.ContainerSummary{
				{Name: "app", Ready: false, State: "Waiting", StateReason: "CrashLoopBackOff"},
			},
		},
	}
	ordered := sortPodsAnomalyFirst(pods)
	if ordered[0].Name != "pod-crashloop" || ordered[1].Name != "pod-restarted" || ordered[2].Name != "pod-healthy" {
		t.Fatalf("Pod 异常置顶排序不符合预期: %+v", ordered)
	}
}

func TestSnapshotSanitizeProdAccessControl(t *testing.T) {
	svc := &DeploymentService{prodOpsEnabled: false}
	prodEnv := &model.Environment{ID: "env-prod", Name: "prod", IsProduction: true}
	devEnv := &model.Environment{ID: "env-dev", Name: "dev", IsProduction: false}
	snap := &model.DeploymentTerminalSnapshot{
		CapturedAt:   time.Now().UTC(),
		FinalStatus:  model.DeploymentStatusSuccess,
		ArgocdHealth: "Healthy",
		Pods:         []model.DeploymentSnapshotPod{{Name: "app-1", Status: "Running"}},
		Events:       []model.DeploymentSnapshotEvent{{Type: "Normal", Reason: "Started"}},
		PodLogs:      []model.DeploymentSnapshotPodLog{{Pod: "app-1", Log: "boot ok"}},
	}
	devUser := middleware.CurrentUser{ID: "u2", Username: "dev", Role: model.RoleDeveloper}
	adminUser := middleware.CurrentUser{ID: "u1", Username: "admin", Role: model.RoleAdmin}

	// 非生产环境全量放行
	outDev := svc.sanitizeSnapshotForUser(context.Background(), devEnv, &devUser, snap)
	if outDev.LogsRestricted || len(outDev.PodLogs) != 1 || len(outDev.Events) != 1 {
		t.Fatalf("非生产环境应保留完整快照日志与事件: %+v", outDev)
	}

	// 生产环境全局关闭 prodOpsEnabled 时，脱敏日志与事件但保留 Pod 与 ArgoCD 摘要
	outProdRestricted := svc.sanitizeSnapshotForUser(context.Background(), prodEnv, &devUser, snap)
	if !outProdRestricted.LogsRestricted || len(outProdRestricted.PodLogs) != 0 || len(outProdRestricted.Events) != 0 {
		t.Fatalf("生产受限时应脱敏 PodLogs 与 Events: %+v", outProdRestricted)
	}
	if len(outProdRestricted.Pods) != 1 || outProdRestricted.ArgocdHealth != "Healthy" {
		t.Fatalf("脱敏日志后应保留 Pod 与健康摘要: %+v", outProdRestricted)
	}

	// 开启 prodOpsEnabled 后管理员可读完整生产快照
	svc.prodOpsEnabled = true
	outProdAdmin := svc.sanitizeSnapshotForUser(context.Background(), prodEnv, &adminUser, snap)
	if outProdAdmin.LogsRestricted || len(outProdAdmin.PodLogs) != 1 {
		t.Fatalf("开启生产运维后管理员应可读完整快照: %+v", outProdAdmin)
	}
}

func TestSnapshotSkipsUnappliedDeployment(t *testing.T) {
	svc := &DeploymentService{}
	rec := &model.DeploymentRecord{
		ID:                    "dep-unapplied",
		Status:                model.DeploymentStatusFailed,
		AppliedAt:             nil,
		ArgoCDApplicationName: "demo-dev",
		Application:           &model.Application{ID: "app-1", Name: "demo"},
		Environment:           &model.Environment{ID: "env-1", Name: "dev", ArgoCDURL: "http://127.0.0.1:1", K8sKubeconfig: "invalid"},
	}
	svc.captureTerminalSnapshot(context.Background(), rec, time.Now(), nil)
	if rec.TerminalSnapshot != nil {
		t.Fatalf("未实际写入的失败部署不应产生集群快照: %+v", rec.TerminalSnapshot)
	}
}
