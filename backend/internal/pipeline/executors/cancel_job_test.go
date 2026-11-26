package executors

import (
	"context"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/pipeline"
)

// 取消路径接线测试：run 取消（ctx 取消）必须删除已提交的 K8s Job，
// Job 尚未创建成功时幂等容 NotFound

func cancelTestContext() (*pipeline.TaskContext, *[]string) {
	logs := &[]string{}
	tc := &pipeline.TaskContext{
		RunID:          uuid.New(),
		NodeRunID:      uuid.New(),
		Node:           &model.PipelineNode{NodeName: "clone-1", NodeType: "git_clone", Config: model.JSONMap{}},
		Variables:      map[string]string{},
		SetExternalRef: func(string) {},
		WriteLog:       func(line string) { *logs = append(*logs, line) },
		ReportOutput:   func(string, string) {},
	}
	return tc, logs
}

// TestDeleteJobOnCancel_RemovesSubmittedJob 取消时已存在的 Job 被删除
func TestDeleteJobOnCancel_RemovesSubmittedJob(t *testing.T) {
	cs := k8sfake.NewSimpleClientset(&batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "clone-j1", Namespace: native.DefaultNamespace},
	})
	client := native.NewClientWithClientset(native.DefaultNamespace, cs)
	tc, logs := cancelTestContext()

	deleteJobOnCancel(context.Background(), client, "clone-j1", tc, "源码克隆")

	if _, err := cs.BatchV1().Jobs(native.DefaultNamespace).Get(context.Background(), "clone-j1", metav1.GetOptions{}); err == nil {
		t.Fatal("取消后 Job 应已被删除")
	}
	if len(*logs) == 0 {
		t.Fatal("取消动作应写节点日志留痕")
	}
}

// TestDeleteJobOnCancel_MissingJobIdempotent Job 尚未创建成功时删除不报错（幂等）
func TestDeleteJobOnCancel_MissingJobIdempotent(t *testing.T) {
	client := native.NewClientWithClientset(native.DefaultNamespace, k8sfake.NewSimpleClientset())
	tc, _ := cancelTestContext()

	deleteJobOnCancel(context.Background(), client, "clone-none", tc, "源码克隆")
}

// TestDeleteJobOnCancel_CanceledContextStillDeletes 调用方 ctx 已取消时删除仍成功
// （独立短超时 ctx，不随 run 取消而失效）
func TestDeleteJobOnCancel_CanceledContextStillDeletes(t *testing.T) {
	cs := k8sfake.NewSimpleClientset(&batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "clone-j2", Namespace: native.DefaultNamespace},
	})
	client := native.NewClientWithClientset(native.DefaultNamespace, cs)
	tc, _ := cancelTestContext()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	deleteJobOnCancel(ctx, client, "clone-j2", tc, "源码克隆")

	if _, err := cs.BatchV1().Jobs(native.DefaultNamespace).Get(context.Background(), "clone-j2", metav1.GetOptions{}); err == nil {
		t.Fatal("ctx 已取消时 Job 仍应被删除")
	}
}

// TestWatchJobCancelDeletesJob 端到端：watchJobWithCapture 收到取消信号后
// 删除已提交的 Job 并返回 ctx.Err()（节点转 aborted）
func TestWatchJobCancelDeletesJob(t *testing.T) {
	cs := k8sfake.NewSimpleClientset(&batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "clone-j3", Namespace: native.DefaultNamespace},
	})
	client := native.NewClientWithClientset(native.DefaultNamespace, cs)
	tc, _ := cancelTestContext()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := watchJobWithCapture(ctx, client, "clone-j3", tc, "源码克隆", nil)
	if err == nil {
		t.Fatal("已取消的 ctx 应返回错误")
	}
	if _, err := cs.BatchV1().Jobs(native.DefaultNamespace).Get(context.Background(), "clone-j3", metav1.GetOptions{}); err == nil {
		t.Fatal("取消后 Job 应已被删除")
	}
}

// ---------- 4.3：shell / ssh_deploy 取消路径与 git_clone 对齐（删除已提交 Job） ----------

// TestShellWatchCancelDeletesJob shell watch 收到取消信号后删除已提交的脚本 Job，
// 不再滞留至 ActiveDeadline/TTL
func TestShellWatchCancelDeletesJob(t *testing.T) {
	cs := k8sfake.NewSimpleClientset(&batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "sh-j1", Namespace: native.DefaultNamespace},
	})
	e := NewShellExecutor(native.NewClientWithClientset(native.DefaultNamespace, cs), "alpine:3.20")
	tc, logs := cancelTestContext()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := e.watch(ctx, "sh-j1", tc)
	if err == nil {
		t.Fatal("已取消的 ctx 应返回错误")
	}
	if _, err := cs.BatchV1().Jobs(native.DefaultNamespace).Get(context.Background(), "sh-j1", metav1.GetOptions{}); err == nil {
		t.Fatal("取消后脚本 Job 应已被删除")
	}
	if len(*logs) == 0 {
		t.Fatal("取消动作应写节点日志留痕")
	}
}

// TestSSHDeployWatchCancelDeletesJob ssh_deploy watch 收到取消信号后删除已提交的部署 Job
func TestSSHDeployWatchCancelDeletesJob(t *testing.T) {
	cs := k8sfake.NewSimpleClientset(&batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "ssh-j1", Namespace: native.DefaultNamespace},
	})
	e := NewSSHDeployExecutor(native.NewClientWithClientset(native.DefaultNamespace, cs), "alpine:3.20")
	tc, logs := cancelTestContext()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := e.watch(ctx, "ssh-j1", tc)
	if err == nil {
		t.Fatal("已取消的 ctx 应返回错误")
	}
	if _, err := cs.BatchV1().Jobs(native.DefaultNamespace).Get(context.Background(), "ssh-j1", metav1.GetOptions{}); err == nil {
		t.Fatal("取消后 SSH 部署 Job 应已被删除")
	}
	if len(*logs) == 0 {
		t.Fatal("取消动作应写节点日志留痕")
	}
}

// TestExecutorsImplementResourceCanceler 三类 Job 执行器实现统一 Cancel 接口，
// 供引擎恢复重放凭落库 ExternalRef 回收孤儿 Job
func TestExecutorsImplementResourceCanceler(t *testing.T) {
	client := native.NewClientWithClientset(native.DefaultNamespace, k8sfake.NewSimpleClientset())
	_ = pipeline.ResourceCanceler(NewShellExecutor(client, "alpine:3.20"))
	_ = pipeline.ResourceCanceler(NewSSHDeployExecutor(client, "alpine:3.20"))
	_ = pipeline.ResourceCanceler(NewGitCloneExecutor(native.NewResolver(client, nil), nil, nil, nil))
}
