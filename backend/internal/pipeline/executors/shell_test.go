package executors

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/pipeline"
)

const testShellImage = "registry.example.test/tasks/alpine:test"

func shellTestContext(config model.JSONMap) (*pipeline.TaskContext, *[]string) {
	logs := &[]string{}
	tc := &pipeline.TaskContext{
		RunID:          uuid.New(),
		NodeRunID:      uuid.New(),
		Node:           &model.PipelineNode{NodeName: "sh-1", NodeType: "shell", PipelineID: "p-1", Config: config},
		Variables:      map[string]string{},
		SetExternalRef: func(string) {},
		WriteLog:       func(line string) { *logs = append(*logs, line) },
		ReportOutput:   func(string, string) {},
	}
	return tc, logs
}

// TestShellJobSpec Job 装配契约：脚本经 /bin/sh -c 的独立参数传入（不做字符串拼接）、
// 失败不重试、30min 硬超时、完成 TTL 自清理、资源限额对齐 native 构建
func TestShellJobSpec(t *testing.T) {
	script := "echo hello && rm -rf /tmp/ut"
	job := shellJobSpec(shellJobInput{
		name:       "sh-ut-1",
		namespace:  native.DefaultNamespace,
		image:      testShellImage,
		script:     script,
		pipelineID: "p-1",
		runID:      "r-1",
	})

	if job.Name != "sh-ut-1" || job.Namespace != native.DefaultNamespace {
		t.Fatalf("Job 定位信息不符: %s/%s", job.Namespace, job.Name)
	}

	c := job.Spec.Template.Spec.Containers[0]
	if c.Name != shellContainerName || c.Image != testShellImage {
		t.Fatalf("容器定义不符: %s %s", c.Name, c.Image)
	}
	// 注入面锁定：脚本必须是 Command 数组的独立元素（单参数），任何拼接/拆分都是回归
	if len(c.Command) != 3 || c.Command[0] != "/bin/sh" || c.Command[1] != "-c" || c.Command[2] != script {
		t.Fatalf("脚本传递方式被改变，注入面扩大: %v", c.Command)
	}

	if *job.Spec.BackoffLimit != 0 {
		t.Fatalf("失败不应重试（重试语义归平台）: %d", *job.Spec.BackoffLimit)
	}
	if *job.Spec.ActiveDeadlineSeconds != 1800 {
		t.Fatalf("硬超时应为 30min: %d", *job.Spec.ActiveDeadlineSeconds)
	}
	if *job.Spec.TTLSecondsAfterFinished != 3600 {
		t.Fatalf("完成 TTL 自清理应为 1h: %d", *job.Spec.TTLSecondsAfterFinished)
	}
	if job.Spec.Template.Spec.RestartPolicy != "Never" {
		t.Fatalf("Pod 不应重启: %s", job.Spec.Template.Spec.RestartPolicy)
	}
	if job.Spec.Template.Spec.AutomountServiceAccountToken == nil || *job.Spec.Template.Spec.AutomountServiceAccountToken {
		t.Fatal("shell Pod 应关闭 automountServiceAccountToken（与 native/job.go 同规则）")
	}
	if job.Labels[native.LabelPipelineID] != "p-1" || job.Labels[native.LabelRunID] != "r-1" {
		t.Fatalf("构建资源标签缺失: %v", job.Labels)
	}

	req := c.Resources.Requests
	lim := c.Resources.Limits
	if req.Cpu().String() != "500m" || req.Memory().String() != "512Mi" {
		t.Fatalf("资源 requests 不符: %v", req)
	}
	if lim.Cpu().String() != "2" || lim.Memory().String() != "2Gi" {
		t.Fatalf("资源 limits 不符: %v", lim)
	}
}

// TestShellExecute_MissingScript 缺 script 配置时前置拒绝，不创建任何集群资源
func TestShellExecute_MissingScript(t *testing.T) {
	cs := k8sfake.NewSimpleClientset()
	client := native.NewClientWithClientset(native.DefaultNamespace, cs)
	e := NewShellExecutor(client, testShellImage)
	tc, _ := shellTestContext(model.JSONMap{"image": "alpine:3.20"})

	err := e.Execute(context.Background(), tc)
	if err == nil || !strings.Contains(err.Error(), "script") {
		t.Fatalf("缺 script 应被拒绝并指明字段: %v", err)
	}
	jobs, _ := cs.BatchV1().Jobs(native.DefaultNamespace).List(context.Background(), metav1.ListOptions{})
	if len(jobs.Items) != 0 {
		t.Fatalf("校验失败不应创建 Job: %d", len(jobs.Items))
	}
}

// TestShellExecute_CreateJobFailure 提交失败时错误上抛且带定位前缀
func TestShellExecute_CreateJobFailure(t *testing.T) {
	cs := k8sfake.NewSimpleClientset()
	var createdImage string
	cs.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		job := action.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
		createdImage = job.Spec.Template.Spec.Containers[0].Image
		return true, nil, errors.New("forbidden: jobs is forbidden")
	})
	client := native.NewClientWithClientset(native.DefaultNamespace, cs)
	e := NewShellExecutor(client, testShellImage)
	tc, _ := shellTestContext(model.JSONMap{"script": "echo hi"})

	err := e.Execute(context.Background(), tc)
	if err == nil || !strings.Contains(err.Error(), "创建脚本 Job 失败") {
		t.Fatalf("提交失败应上抛带前缀错误: %v", err)
	}
	if createdImage != testShellImage {
		t.Fatalf("未配置 image 时应使用默认镜像 %s, got %s", testShellImage, createdImage)
	}
}

// TestShellExecute_SetsExternalRef Job 创建成功后回写外部引用（日志流定位依据）。
// 提交后先断言 Job 落集群与 image 生效，再取消执行——取消路径删除已提交的
// Job（4.3 统一 Cancel 语义），排空由 waitLogDrain 超时上限兜底，不在此测
func TestShellExecute_SetsExternalRef(t *testing.T) {
	cs := k8sfake.NewSimpleClientset()
	client := native.NewClientWithClientset(native.DefaultNamespace, cs)
	e := NewShellExecutor(client, testShellImage)
	logs := &[]string{}
	var refMu sync.Mutex
	externalRef := ""
	loadRef := func() string { refMu.Lock(); defer refMu.Unlock(); return externalRef }
	tc := &pipeline.TaskContext{
		RunID:          uuid.New(),
		NodeRunID:      uuid.New(),
		Node:           &model.PipelineNode{NodeName: "sh-1", NodeType: "shell", PipelineID: "p-1", Config: model.JSONMap{"script": "echo hi", "image": "busybox:1.36"}},
		Variables:      map[string]string{},
		SetExternalRef: func(ref string) { refMu.Lock(); externalRef = ref; refMu.Unlock() },
		WriteLog:       func(line string) { *logs = append(*logs, line) },
		ReportOutput:   func(string, string) {},
	}

	ctx, cancel := context.WithCancel(context.Background())
	execDone := make(chan error, 1)
	go func() { execDone <- e.Execute(ctx, tc) }()
	// 等 Job 创建 + ExternalRef 回写（轮询带超时；fake clientset 不校验 ctx，
	// 自旋固定次数会与 goroutine 竞速导致必现抖动），取消前先断言 Job 规格与 image
	deadline := time.Now().Add(2 * time.Second)
	for loadRef() == "" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if loadRef() == "" {
		t.Fatal("等待 Job 创建超时")
	}
	created, _ := cs.BatchV1().Jobs(native.DefaultNamespace).List(context.Background(), metav1.ListOptions{})
	if len(created.Items) != 1 {
		t.Fatalf("应恰好创建 1 个 Job: %d", len(created.Items))
	}
	if created.Items[0].Spec.Template.Spec.Containers[0].Image != "busybox:1.36" {
		t.Fatalf("自定义 image 未生效: %s", created.Items[0].Spec.Template.Spec.Containers[0].Image)
	}

	cancel()
	if err := <-execDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后应返回 ctx 错误: %v", err)
	}
	if externalRef == "" {
		t.Fatal("ExternalRef 未回写")
	}
	if !strings.Contains(strings.Join(*logs, "\n"), "脚本 Job 已创建") {
		t.Fatalf("Job 创建应留痕日志: %v", *logs)
	}
	// 4.3：取消后已提交的 Job 被回收，不再滞留至 ActiveDeadline/TTL
	after, _ := cs.BatchV1().Jobs(native.DefaultNamespace).List(context.Background(), metav1.ListOptions{})
	if len(after.Items) != 0 {
		t.Fatalf("取消后脚本 Job 应已被删除: %d", len(after.Items))
	}
}
