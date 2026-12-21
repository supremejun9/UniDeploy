package takeover

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/gitlab"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type fakeHPAListerV1 struct {
	items autoscalingv1.HorizontalPodAutoscalerList
	err   error
}

func (f fakeHPAListerV1) List(context.Context, metav1.ListOptions) (*autoscalingv1.HorizontalPodAutoscalerList, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &f.items, nil
}

// P1-1: HPA 探测失败时扫描保留告警，GuardrailFindings 产出 block 阻断项（执行侧 fail-closed）
func TestHPAProbeFailureSetsWarningAndBlocksGuardrail(t *testing.T) {
	target := fixtureGuardDeployment("order-api", "biz", corev1.Container{Name: "main", Image: "repo/x:1"})
	scanner := NewScanner(newFakeLister(t, target), nil, "dev").
		WithCompanions(CompanionListers{
			HPAs: fakeHPALister{err: errors.New("forbidden: cannot list horizontalpodautoscalers")},
		})
	discovered, err := scanner.Scan(context.Background())
	if err != nil {
		t.Fatalf("扫描应降级返回而非失败: %v", err)
	}
	info := discovered[0].Info
	if info.HPAProbeWarning == "" {
		t.Fatal("HPA 探测失败时应写入 HPAProbeWarning")
	}
	if !HasBlockingGuardrail(info) {
		t.Fatal("HPA 探测失败时 HasBlockingGuardrail 应为 true（fail-closed）")
	}
}

// P1-1: autoscaling/v2 返回 404 NotFound 时自动降级使用 autoscaling/v1
func TestHPAProbeFallsBackToV1OnV2NotFound(t *testing.T) {
	target := fixtureGuardDeployment("order-api", "biz", corev1.Container{Name: "main", Image: "repo/x:1"})
	v2NotFound := apierrors.NewNotFound(schema.GroupResource{Group: "autoscaling", Resource: "horizontalpodautoscalers"}, "")
	scanner := NewScanner(newFakeLister(t, target), nil, "dev").
		WithCompanions(CompanionListers{
			HPAs: fakeHPALister{err: v2NotFound},
			HPAsV1: fakeHPAListerV1{items: autoscalingv1.HorizontalPodAutoscalerList{
				Items: []autoscalingv1.HorizontalPodAutoscaler{{
					ObjectMeta: metav1.ObjectMeta{Name: "order-hpa-v1", Namespace: "biz"},
					Spec: autoscalingv1.HorizontalPodAutoscalerSpec{
						ScaleTargetRef: autoscalingv1.CrossVersionObjectReference{Kind: "Deployment", Name: "order-api"},
						MaxReplicas:    5,
					},
				}},
			}},
		})
	discovered, err := scanner.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan 失败: %v", err)
	}
	info := discovered[0].Info
	if info.HPAProbeWarning != "" {
		t.Fatalf("降级 v1 成功后不应留 HPAProbeWarning: %s", info.HPAProbeWarning)
	}
	if !info.HasHPA {
		t.Fatal("降级 autoscaling/v1 后应正确识别 HasHPA=true")
	}
}

// P1-3: 重试写入 meta.yaml 忽略 createdAt 差异不报假冲突，且 skipped 回填 ExistingCommitSHA
func TestWriterMetaYAMLRetryNoFalseConflictAndBackfillsCommitSHA(t *testing.T) {
	fakeGL := newFakeGitLab()
	srv := httptest.NewServer(fakeGL.handler())
	defer srv.Close()
	writer := NewTemplateWriter(gitlab.NewClient(srv.URL, "tok"), "team/repo", "main")

	dep := fixtureGuardDeployment("office-bpm", "kr-local", corev1.Container{Name: "main", Image: "repo/app:v1"})
	disc := &DiscoveredDeployment{
		Info:       ScannedDeployment{Name: "office-bpm", Namespace: "kr-local", MatchedTemplate: "generic"},
		Deployment: dep,
	}
	f1, err := GenerateFiles(disc, "uat", "alice", time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	r1, err := writer.Write(context.Background(), AppTemplateFiles{
		AppName: "office-bpm", Namespace: "kr-local", Files: FilesFromTakeoverFiles(f1),
	}, WriteOptions{})
	if err != nil || r1.Skipped || r1.CommitSHA == "" {
		t.Fatalf("首次写入应成功提交: %+v err=%v", r1, err)
	}

	// 10 分钟后重试：meta.yaml 仅 createdAt 变化
	f2, err := GenerateFiles(disc, "uat", "alice", time.Date(2026, 12, 18, 10, 10, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	r2, err := writer.Write(context.Background(), AppTemplateFiles{
		AppName: "office-bpm", Namespace: "kr-local", Files: FilesFromTakeoverFiles(f2),
	}, WriteOptions{})
	if err != nil {
		t.Fatalf("仅 meta.yaml createdAt 不同不应报文件冲突: %v", err)
	}
	if !r2.Skipped {
		t.Fatalf("应识别为幂等跳过: %+v", r2)
	}
	if r2.ExistingCommitSHA == "" {
		t.Fatalf("skipped 时应从已有文件 LastCommitID 回填 ExistingCommitSHA: %+v", r2)
	}
}

type fakeChartFetcher struct{}

func (fakeChartFetcher) ListFiles(context.Context, string) ([]string, error) {
	return []string{"Chart.yaml"}, nil
}

func (fakeChartFetcher) Download(context.Context, string, string) ([]byte, error) {
	return []byte("apiVersion: v2\nname: generic\nversion: 1.0.0\n"), nil
}

// P1-4: RemoteChartSource 引用计数保护——在途租约未释放前 Close 不删除目录，释放归零后清理
func TestRemoteChartSourceRefCountPreventsPrematureDelete(t *testing.T) {
	src, err := NewRemoteChartSource(fakeChartFetcher{})
	if err != nil {
		t.Fatal(err)
	}
	release1, ok := src.Acquire()
	if !ok {
		t.Fatal("首次 Acquire 应成功")
	}
	dir, err := src.ChartDir(context.Background(), "generic")
	if err != nil {
		t.Fatalf("ChartDir 失败: %v", err)
	}
	// 模拟 TTL 过期被淘汰调用 Close
	if err := src.Close(); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}
	// 租约仍活跃：目录必须完好存在
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("存在活跃租约时 Close 不应删除 chart 目录: %v", err)
	}
	// 已关闭的源不得再发放新租约
	if _, ok := src.Acquire(); ok {
		t.Fatal("已关闭的 RemoteChartSource 不应继续发放租约")
	}
	// 释放最后一个租约后目录应被清理
	release1()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("所有租约释放后目录应已清理，实际 stat err=%v", err)
	}
}

// P2-15: Digest 镜像默认 IfNotPresent + 保留非冲突 app.kubernetes.io/* 标签 + 敏感 env 精修
func TestWave2ReverseAndGuardrailsRefinements(t *testing.T) {
	d := fixtureGuardDeployment("digest-app", "biz",
		corev1.Container{
			Name:  "main",
			Image: "harbor.example.com/team/app@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			Env: []corev1.EnvVar{
				{Name: "DB_PASSWORD", Value: "secret"},
				{Name: "DATABASE_URL", Value: "postgres://admin:p4ssw0rd@db.internal:5432/app"},
				{Name: "JAVA_OPTS", Value: "-Xmx512m -Dspring.datasource.password=mysecret"},
				{Name: "SAFE_JAVA_OPTS", Value: "-Xmx512m -Dspring.profiles.active=prod"},
				{Name: "PASSWORD_MIN_LENGTH", Value: "8"},
				{Name: "TOKEN_EXPIRE_SECONDS", Value: "3600"},
				{Name: "SECRET_PATH", Value: "/var/run/secrets/app"},
				{Name: "API_KEY_HEADER", Value: "X-API-Key"},
			},
		},
	)
	d.Spec.Template.Labels = map[string]string{
		"app":                          "digest-app",
		"app.kubernetes.io/name":       "digest-app",
		"app.kubernetes.io/component":  "api",
		"app.kubernetes.io/instance":   "digest-app-prod",
		"app.kubernetes.io/managed-by": "Helm",
	}

	values, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("ReverseDeployment 失败: %v", err)
	}
	if values.Image.PullPolicy != string(corev1.PullIfNotPresent) {
		t.Fatalf("digest 镜像未显式配置 pullPolicy 时应默认 IfNotPresent，实际 %q", values.Image.PullPolicy)
	}
	if values.Containers[0].ImagePullPolicy != string(corev1.PullIfNotPresent) {
		t.Fatalf("主容器 digest 镜像应默认 IfNotPresent，实际 %q", values.Containers[0].ImagePullPolicy)
	}
	if values.ExtraLabels["app.kubernetes.io/name"] != "digest-app" || values.ExtraLabels["app.kubernetes.io/component"] != "api" {
		t.Fatalf("非冲突 app.kubernetes.io/* 标签应保留: %v", values.ExtraLabels)
	}
	if _, ok := values.ExtraLabels["app.kubernetes.io/instance"]; ok {
		t.Fatal("app.kubernetes.io/instance 应被剥离")
	}
	if _, ok := values.ExtraLabels["app.kubernetes.io/managed-by"]; ok {
		t.Fatal("app.kubernetes.io/managed-by 应被剥离")
	}

	got := PlaintextSensitiveEnvs(d)
	want := []string{"main/DATABASE_URL", "main/DB_PASSWORD", "main/JAVA_OPTS"}
	if len(got) != len(want) {
		t.Fatalf("PlaintextSensitiveEnvs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("PlaintextSensitiveEnvs = %v, want %v", got, want)
		}
	}
}
