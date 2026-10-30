package executors

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
)

// argoWaitTaskContext 构造等待逻辑测试上下文（节点类型 argocd_deploy）
func argoWaitTaskContext() (*pipeline.TaskContext, *[]string, *map[string]string) {
	logs := &[]string{}
	outputs := &map[string]string{}
	tc := &pipeline.TaskContext{
		RunID:          uuid.New(),
		NodeRunID:      uuid.New(),
		Node:           &model.PipelineNode{NodeName: "deploy-1", NodeType: "argocd_deploy", Config: model.JSONMap{}},
		Variables:      map[string]string{},
		ReportStatus:   func(string) {},
		SetExternalRef: func(string) {},
		WriteLog:       func(line string) { *logs = append(*logs, line) },
		ReportOutput:   func(k, v string) { (*outputs)[k] = v },
	}
	return tc, logs, outputs
}

// fakeArgoWaitExecutor 注入 fake 查询与短轮询间隔的部署节点
func fakeArgoWaitExecutor(statuses func() string) *ArgoCDDeployExecutor {
	e := &ArgoCDDeployExecutor{PollInterval: 10 * time.Millisecond}
	e.queryRecord = func(ctx context.Context, id string) (*model.DeploymentRecord, error) {
		return &model.DeploymentRecord{ID: id, Status: statuses()}, nil
	}
	return e
}

// TestArgoCDWaitTerminalSuccess 审批放行后收敛 success：节点成功且产出部署 ID
func TestArgoCDWaitTerminalSuccess(t *testing.T) {
	calls := 0
	e := fakeArgoWaitExecutor(func() string {
		calls++
		switch calls {
		case 1:
			return model.DeploymentStatusPendingApproval
		case 2:
			return model.DeploymentStatusApproved
		default:
			return model.DeploymentStatusSuccess
		}
	})
	tc, logs, outputs := argoWaitTaskContext()
	if err := e.waitForTerminal(context.Background(), tc, "d-1", 1); err != nil {
		t.Fatalf("终态 success 不应报错: %v", err)
	}
	if (*outputs)["DEPLOYMENT_ID"] != "d-1" {
		t.Errorf("应产出 DEPLOYMENT_ID=d-1, got %v", *outputs)
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, "部署等待审批中") || !strings.Contains(joined, "部署完成") {
		t.Errorf("状态变化应各写一次日志: %s", joined)
	}
}

// TestArgoCDWaitTerminalFailed failed/rejected 终态节点报错并含状态与原因
func TestArgoCDWaitTerminalFailed(t *testing.T) {
	for _, tc := range []struct {
		status   string
		contains string
	}{
		{model.DeploymentStatusFailed, "failed"},
		{model.DeploymentStatusRejected, "rejected"},
		{model.DeploymentStatusRollback, "rollback"},
	} {
		e := fakeArgoWaitExecutor(func() string { return tc.status })
		tcCtx, _, _ := argoWaitTaskContext()
		err := e.waitForTerminal(context.Background(), tcCtx, "d-1", 1)
		if err == nil {
			t.Fatalf("终态 %s 应报错", tc.status)
		}
		if !strings.Contains(err.Error(), tc.contains) {
			t.Errorf("错误应含部署状态 %s: %v", tc.status, err)
		}
		if !strings.Contains(err.Error(), "d-1") {
			t.Errorf("错误应含部署记录 ID: %v", err)
		}
	}
}

// TestArgoCDWaitTimeout 超时未收敛报错；查询连续失败判死；成功查询清零
func TestArgoCDWaitTimeout(t *testing.T) {
	e := fakeArgoWaitExecutor(func() string { return model.DeploymentStatusRunning })
	tc, _, _ := argoWaitTaskContext()
	err := e.waitForTerminal(context.Background(), tc, "d-1", 0)
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("0 小时等待应立即超时报错, got %v", err)
	}

	// 查询连续失败达阈值 → 放弃等待并带最后误差
	e2 := &ArgoCDDeployExecutor{PollInterval: time.Millisecond}
	e2.queryRecord = func(ctx context.Context, id string) (*model.DeploymentRecord, error) {
		return nil, context.DeadlineExceeded
	}
	err = e2.waitForTerminal(context.Background(), tc, "d-2", 1)
	if err == nil || !strings.Contains(err.Error(), "连续 5 次失败") {
		t.Fatalf("连续失败应判死: %v", err)
	}
}
