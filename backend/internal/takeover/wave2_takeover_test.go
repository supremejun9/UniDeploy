package takeover

import (
	"context"
	"errors"
	"net/http/httptest"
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

// P1-1: autoscaling/v2 返回 404 NotFound 时自动降级使用 autoscaling/v1，并标记 hpa_managed=true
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
	if !info.HasHPA || !info.HPAManaged {
		t.Fatalf("降级 autoscaling/v1 后应正确识别 HasHPA=true 且 HPAManaged=true: %+v", info)
	}
}

// P1-3 (v2.0 Kustomize): 重试写入忽略注释头 Generated-At 时间戳差异不报假冲突，且 skipped 回填 ExistingCommitSHA
func TestWriterRetryIgnoresGeneratedAtHeaderAndBackfillsCommitSHA(t *testing.T) {
	fakeGL := newFakeGitLab()
	srv := httptest.NewServer(fakeGL.handler())
	defer srv.Close()
	writer := NewTemplateWriter(gitlab.NewClient(srv.URL, "tok"), "team/repo", "main")

	dep := fixtureGuardDeployment("office-bpm", "kr-local", corev1.Container{Name: "main", Image: "repo/app:v1"})
	disc := &DiscoveredDeployment{
		Info:       ScannedDeployment{Name: "office-bpm", Namespace: "kr-local"},
		Deployment: dep,
	}
	f1, err := GenerateFiles(disc, "uat", "alice", time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	r1, err := writer.Write(context.Background(), AppTemplateFiles{
		AppName: "office-bpm", EnvName: "uat", Namespace: "kr-local", Operator: "alice",
		Files: FilesFromTakeoverFiles(f1), LocalFiles: f1.LocalFiles,
	}, WriteOptions{})
	if err != nil || r1.Skipped || r1.CommitSHA == "" {
		t.Fatalf("首次写入应成功提交: %+v err=%v", r1, err)
	}

	// 10 分钟后重试：仅注释头 # Generated-At 时间戳变化
	f2, err := GenerateFiles(disc, "uat", "alice", time.Date(2026, 12, 18, 10, 10, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	r2, err := writer.Write(context.Background(), AppTemplateFiles{
		AppName: "office-bpm", EnvName: "uat", Namespace: "kr-local", Operator: "alice",
		Files: FilesFromTakeoverFiles(f2), LocalFiles: f2.LocalFiles,
	}, WriteOptions{})
	if err != nil {
		t.Fatalf("仅 Generated-At 时间戳不同不应报文件冲突: %v", err)
	}
	if !r2.Skipped {
		t.Fatalf("应识别为幂等跳过: %+v", r2)
	}
	if r2.ExistingCommitSHA == "" {
		t.Fatalf("skipped 时应从已有 kustomization.yaml LastCommitID 回填 ExistingCommitSHA: %+v", r2)
	}
}

// P2-15: 敏感 env 精修（非敏感配置后缀与内嵌 URI/JVM 凭证识别）及 Kustomize Brownfield 零模板差异
func TestWave2BrownfieldAndGuardrailsRefinements(t *testing.T) {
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
