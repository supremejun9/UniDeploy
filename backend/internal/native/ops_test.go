package native

import (
	"context"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

// 无集群凭证（kubeconfig/in-cluster 均不可用）时，ops 方法必须返回错误而非 panic
// （历史缺陷：直接解引用 nil clientset 导致进程 SIGSEGV 崩溃）
func TestOpsWithoutCredentialsReturnErrorNotPanic(t *testing.T) {
	t.Setenv(EnvKubeconfig, "")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	c := NewClient("")

	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s1"}}
	if err := c.CreateSecret(context.Background(), secret); err == nil {
		t.Fatal("无凭证 CreateSecret 应报错")
	} else if !strings.Contains(err.Error(), "Secret") {
		t.Fatalf("错误应含操作语义: %v", err)
	}
	if _, err := c.GetJob(context.Background(), "j1"); err == nil {
		t.Fatal("无凭证 GetJob 应报错")
	}
	if _, err := c.JobPod(context.Background(), "j1"); err == nil {
		t.Fatal("无凭证 JobPod 应报错")
	}
	if err := c.DeleteSecret(context.Background(), "s1"); err == nil {
		t.Fatal("无凭证 DeleteSecret 应报错")
	}
	if err := c.DeleteJob(context.Background(), "j1", metav1.DeletePropagationBackground); err == nil {
		t.Fatal("无凭证 DeleteJob 应报错")
	}
	if err := c.DeleteSecretsByRun(context.Background(), "run-1"); err == nil {
		t.Fatal("无凭证 DeleteSecretsByRun 应报错")
	}
}

// 注入 fake clientset 后 ops 走惰性获取不再触发凭证解析，正常读写
func TestOpsWithFakeClientset(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	cs := NewClientWithClientset("ns", k8sfake.NewSimpleClientset())

	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s1"}}
	if err := cs.CreateSecret(context.Background(), secret); err != nil {
		t.Fatalf("CreateSecret 应成功: %v", err)
	}
	// 幂等：重复创建视为成功
	if err := cs.CreateSecret(context.Background(), secret); err != nil {
		t.Fatalf("重复 CreateSecret 应幂等成功: %v", err)
	}
	if err := cs.DeleteSecret(context.Background(), "s1"); err != nil {
		t.Fatalf("DeleteSecret 应成功: %v", err)
	}
	if err := cs.DeleteSecret(context.Background(), "s1"); err != nil {
		t.Fatalf("DeleteSecret 不存在应幂等成功: %v", err)
	}
}

// Job 创建后凭证 Secret 挂 OwnerReferences（K8s GC 级联回收），且重复调用幂等
func TestAttachJobOwner(t *testing.T) {
	ctx := context.Background()
	cs := NewClientWithClientset("ns", k8sfake.NewSimpleClientset())
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "build-1", Namespace: "ns", UID: types.UID("job-uid-1")}}
	if err := cs.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob 应成功: %v", err)
	}
	if err := cs.CreateSecret(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "build-1-reg"}}); err != nil {
		t.Fatalf("CreateSecret 应成功: %v", err)
	}
	if err := cs.AttachJobOwner(ctx, "build-1", "build-1-reg", "missing-secret"); err != nil {
		t.Fatalf("AttachJobOwner 应成功: %v", err)
	}
	if err := cs.AttachJobOwner(ctx, "build-1", "build-1-reg"); err != nil {
		t.Fatalf("重复 AttachJobOwner 应幂等成功: %v", err)
	}
	secret, err := cs.Clientset()
	if err != nil {
		t.Fatalf("Clientset 应可用: %v", err)
	}
	got, err := secret.CoreV1().Secrets("ns").Get(ctx, "build-1-reg", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("读取 Secret 失败: %v", err)
	}
	if len(got.OwnerReferences) != 1 || got.OwnerReferences[0].Kind != "Job" ||
		got.OwnerReferences[0].Name != "build-1" || got.OwnerReferences[0].UID != types.UID("job-uid-1") ||
		got.OwnerReferences[0].Controller == nil || !*got.OwnerReferences[0].Controller {
		t.Fatalf("Secret 应挂 Job OwnerReference（仅一条），实际 %+v", got.OwnerReferences)
	}
}
