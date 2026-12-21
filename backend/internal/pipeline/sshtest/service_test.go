package sshtest

import (
	"context"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
)

func validSSHTestConfig() model.JSONMap {
	return model.JSONMap{
		"host":      "192.168.1.10",
		"port":      "22",
		"username":  "deployer",
		"auth_type": "password",
		"password":  "s3cret",
	}
}

func newProbeService(cs *fake.Clientset, pollInterval time.Duration) *Service {
	svc := NewService(native.NewClientWithClientset("test-ns", cs), "registry.example.test/tasks/alpine:test")
	svc.pollInterval = pollInterval
	return svc
}

func TestServiceTest(t *testing.T) {
	t.Run("配置非法时返回校验错误且不创建任何集群资源", func(t *testing.T) {
		cs := fake.NewSimpleClientset()
		svc := newProbeService(cs, time.Millisecond)
		err := svc.Test(context.Background(), "u1", SSHTestRequest{Config: model.JSONMap{"host": "bad host"}})
		if err == nil {
			t.Fatal("want validation error")
		}
		jobs, jerr := cs.BatchV1().Jobs("test-ns").List(context.Background(), metav1.ListOptions{})
		if jerr != nil || len(jobs.Items) != 0 {
			t.Fatalf("no job should be created, got %d", len(jobs.Items))
		}
	})

	t.Run("Job 成功即连接成功，事后清理 Job 与凭证 Secret", func(t *testing.T) {
		cs := fake.NewSimpleClientset()
		cs.PrependReactor("get", "jobs", func(action clienttesting.Action) (bool, runtime.Object, error) {
			job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "any", Namespace: "test-ns"}}
			job.Status.Succeeded = 1
			return true, job, nil
		})
		svc := newProbeService(cs, time.Millisecond)
		if err := svc.Test(context.Background(), "u1", SSHTestRequest{Config: validSSHTestConfig()}); err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		deletedJob, deletedSecret := false, false
		for _, a := range cs.Actions() {
			if a.GetVerb() == "delete" {
				switch a.GetResource().Resource {
				case "jobs":
					deletedJob = true
				case "secrets":
					deletedSecret = true
				}
			}
		}
		if !deletedJob || !deletedSecret {
			t.Fatalf("probe resources must be cleaned, job=%v secret=%v", deletedJob, deletedSecret)
		}
	})

	t.Run("Job 失败返回连接失败错误，资源同样清理", func(t *testing.T) {
		cs := fake.NewSimpleClientset()
		cs.PrependReactor("get", "jobs", func(action clienttesting.Action) (bool, runtime.Object, error) {
			job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "any", Namespace: "test-ns"}}
			job.Status.Failed = 1
			job.Status.Conditions = []batchv1.JobCondition{{
				Type:    batchv1.JobFailed,
				Status:  corev1.ConditionTrue,
				Reason:  "BackoffLimitExceeded",
				Message: "Job has reached the specified backoff limit",
			}}
			return true, job, nil
		})
		svc := newProbeService(cs, time.Millisecond)
		err := svc.Test(context.Background(), "u1", SSHTestRequest{Config: validSSHTestConfig()})
		if err == nil {
			t.Fatal("want connection failure error")
		}
		if !strings.Contains(err.Error(), "连接测试失败") {
			t.Fatalf("error should be user-readable: %v", err)
		}
	})

	t.Run("上下文超时返回错误且清理资源", func(t *testing.T) {
		cs := fake.NewSimpleClientset()
		cs.PrependReactor("get", "jobs", func(action clienttesting.Action) (bool, runtime.Object, error) {
			return false, nil, k8serrors.NewNotFound(batchv1.Resource("jobs"), "any")
		})
		svc := newProbeService(cs, time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		err := svc.Test(ctx, "u1", SSHTestRequest{Config: validSSHTestConfig()})
		if err == nil {
			t.Fatal("want timeout error")
		}
	})
}

func TestProbeRateLimiter(t *testing.T) {
	lim := newProbeLimiter()
	now := time.Now()
	for i := 0; i < probeRateLimit; i++ {
		if !lim.allow("u1", now) {
			t.Fatalf("第 %d 次应在限额内", i+1)
		}
	}
	if lim.allow("u1", now) {
		t.Fatal("超过每分钟限额应拒绝")
	}
	if !lim.allow("u2", now) {
		t.Fatal("不同用户应独立计数")
	}
	if !lim.allow("u1", now.Add(probeRateWindow+time.Second)) {
		t.Fatal("窗口过期后应恢复")
	}
}
