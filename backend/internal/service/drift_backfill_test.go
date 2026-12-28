package service

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
)

func TestUnifiedLineDiff(t *testing.T) {
	cases := []struct {
		name    string
		oldText string
		newText string
		want    []string // 期望按顺序出现的行（- / + / 空格 前缀）
	}{
		{
			name:    "无差异返回空",
			oldText: "a: 1\nb: 2\n",
			newText: "a: 1\nb: 2\n",
			want:    nil,
		},
		{
			name:    "单行修改",
			oldText: "tag: release_20261119-2\n",
			newText: "tag: RC_1203-5\n",
			want:    []string{"- tag: release_20261119-2", "+ tag: RC_1203-5"},
		},
		{
			name:    "前后文保留",
			oldText: "app:\n  name: demo\nreplicas: 2\nprobe: info\n",
			newText: "app:\n  name: demo\nreplicas: 3\nprobe: info\n",
			want:    []string{"app:", "  name: demo", "- replicas: 2", "+ replicas: 3", "probe: info"},
		},
		{
			name:    "新增行",
			oldText: "a: 1\n",
			newText: "a: 1\nb: 2\n",
			want:    []string{"a: 1", "+ b: 2"},
		},
		{
			name:    "超长上下文折叠",
			oldText: strings.Repeat("same: x\n", 20) + "replicas: 2\n" + strings.Repeat("tail: y\n", 20),
			newText: strings.Repeat("same: x\n", 20) + "replicas: 3\n" + strings.Repeat("tail: y\n", 20),
			want: []string{
				"same: x", "same: x", "same: x", "…",
				"same: x", "same: x", "same: x",
				"- replicas: 2", "+ replicas: 3",
				"tail: y", "tail: y", "tail: y", "…",
				"tail: y", "tail: y", "tail: y",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := unifiedLineDiff(tc.oldText, tc.newText)
			if tc.want == nil {
				if got != "" {
					t.Fatalf("期望空 diff，得到: %q", got)
				}
				return
			}
			lines := strings.Split(got, "\n")
			if len(lines) != len(tc.want) {
				t.Fatalf("diff 行数不符\n期望: %v\n实际: %v", tc.want, lines)
			}
			for i, want := range tc.want {
				if lines[i] != want {
					t.Fatalf("第 %d 行不符: 期望 %q 实际 %q\n完整 diff:\n%s", i+1, want, lines[i], got)
				}
			}
		})
	}
}

func TestUnifiedLineDiffLarge(t *testing.T) {
	// 超大规模退化：整段先删后加，不 panic、不丢行
	var oldB, newB strings.Builder
	for i := 0; i < 1200; i++ {
		oldB.WriteString("old line\n")
		newB.WriteString("new line\n")
	}
	got := unifiedLineDiff(oldB.String(), newB.String())
	if got == "" {
		t.Fatal("期望非空 diff")
	}
	if strings.Count(got, "- old line") != 1200 || strings.Count(got, "+ new line") != 1200 {
		t.Fatal("大规模退化 diff 行数不完整")
	}
}

func TestDriftBackfillKustomizePreservesServiceAndIngress(t *testing.T) {
	header := kustomize.HeaderMeta{
		EnvName:      "dev",
		Namespace:    "dev",
		AppName:      "demo-api",
		WorkloadKind: model.WorkloadKindDeployment,
		WorkloadName: "demo-api",
	}
	files, _, err := kustomize.BuildGreenfieldManifests(kustomize.GreenfieldInput{
		Header:          header,
		WorkloadName:    "demo-api",
		TargetContainer: "demo-api",
		InitialImage:    "harbor.example.com/dev/demo-api:v1.0.0",
		Replicas:        1,
		ServicePort:     8080,
		CreateService:   true,
		IngressHost:     "demo.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ingressYAML := files["ingress.yaml"]

	beforeRender, err := kustomize.RenderInMemory(files, true)
	if err != nil {
		t.Fatal(err)
	}

	replicas := int32(3)
	surge := intstr.FromString("25%")
	unavail := intstr.FromString("25%")
	revLimit := int32(10)
	deadline := int32(600)
	live := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-api",
			Namespace: "dev",
			Labels:    map[string]string{"app": "demo-api"},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas:                &replicas,
			RevisionHistoryLimit:    &revLimit,
			ProgressDeadlineSeconds: &deadline,
			Strategy: appsv1.DeploymentStrategy{
				Type: appsv1.RollingUpdateDeploymentStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDeployment{
					MaxSurge:       &surge,
					MaxUnavailable: &unavail,
				},
			},
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "demo-api"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "demo-api"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "demo-api",
						Image: "harbor.example.com/dev/demo-api:v1.0.0",
					}},
				},
			},
		},
	}

	nextFiles, afterRender, _, err := kustomize.BackfillDriftManifests(files, live, kustomize.DriftBackfillOptions{
		Header:          header,
		TargetContainer: "demo-api",
	})
	if err != nil {
		t.Fatalf("BackfillDriftManifests 失败: %v", err)
	}
	if sameFileSet(files, nextFiles) {
		t.Fatal("replicas 从 1 变为 3，应识别为有变更")
	}
	if nextFiles["service.yaml"] != files["service.yaml"] {
		t.Fatalf("回填不得改写伴生 service.yaml:\n%s", nextFiles["service.yaml"])
	}
	if nextFiles["ingress.yaml"] != ingressYAML {
		t.Fatalf("回填不得丢失伴生 ingress.yaml:\n%s", nextFiles["ingress.yaml"])
	}
	if !strings.Contains(afterRender.YAML, "replicas: 3") || !strings.Contains(afterRender.YAML, "demo.example.com") {
		t.Fatalf("回填渲染结果缺失 replicas=3 或 Ingress host:\n%s", afterRender.YAML)
	}
	lineDiff := unifiedLineDiff(beforeRender.YAML, afterRender.YAML)
	if !strings.Contains(lineDiff, "+   replicas: 3") {
		t.Fatalf("diff 应体现 replicas 变更为 3:\n%s", lineDiff)
	}
}

func TestDriftBackfillKustomizeSemanticNoChange(t *testing.T) {
	header := kustomize.HeaderMeta{
		EnvName:      "dev",
		Namespace:    "dev",
		AppName:      "demo-api",
		WorkloadKind: model.WorkloadKindDeployment,
		WorkloadName: "demo-api",
	}
	replicas := int32(2)
	live := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-api",
			Namespace: "dev",
			Labels:    map[string]string{"app": "demo-api"},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "demo-api"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "demo-api"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "demo-api",
						Image: "harbor.example.com/dev/demo-api:v1.0.0",
					}},
				},
			},
		},
	}
	initial, _, err := kustomize.BuildGreenfieldManifests(kustomize.GreenfieldInput{
		Header:          header,
		WorkloadName:    "demo-api",
		TargetContainer: "demo-api",
		InitialImage:    "harbor.example.com/dev/demo-api:v1.0.0",
		Replicas:        2,
	})
	if err != nil {
		t.Fatal(err)
	}
	beforeRender, err := kustomize.RenderInMemory(initial, true)
	if err != nil {
		t.Fatal(err)
	}
	nextFiles, afterRender, _, err := kustomize.BackfillDriftManifests(initial, live, kustomize.DriftBackfillOptions{
		Header:          header,
		TargetContainer: "demo-api",
	})
	if err != nil {
		t.Fatalf("BackfillDriftManifests 失败: %v", err)
	}
	if !sameFileSet(initial, nextFiles) && strings.TrimSpace(unifiedLineDiff(beforeRender.YAML, afterRender.YAML)) != "" {
		t.Fatalf("集群与仓库语义完全一致，应判定 no_change，实际 diff:\n%s", unifiedLineDiff(beforeRender.YAML, afterRender.YAML))
	}
}

func TestDiffArgoManagedObjects(t *testing.T) {
	live := map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":              "demo",
			"uid":               "1111-2222",
			"resourceVersion":   "99999",
			"generation":        float64(5),
			"creationTimestamp": "2026-12-23T00:00:00Z",
			"managedFields":     []any{map[string]any{"manager": "argocd-controller"}},
			"labels": map[string]any{
				"app.kubernetes.io/instance": "demo-dev",
			},
			"annotations": map[string]any{
				"deployment.kubernetes.io/revision":                "12",
				"kubectl.kubernetes.io/last-applied-configuration": `{"apiVersion":"apps/v1"}`,
				"argocd.argoproj.io/tracking-id":                   "demo-dev:apps/Deployment:default/demo",
				"cattle.io/timestamp":                              "2026-12-23T01:00:00Z",
			},
		},
		"spec": map[string]any{
			"replicas":                float64(3),
			"revisionHistoryLimit":    float64(10),
			"progressDeadlineSeconds": float64(600),
			"selector":                map[string]any{"matchLabels": map[string]any{"app": "demo"}},
			"template": map[string]any{
				"metadata": map[string]any{
					"creationTimestamp": nil,
					"annotations": map[string]any{
						"cattle.io/timestamp": "2026-07-03T10:15:24Z",
					},
				},
				"spec": map[string]any{
					"restartPolicy":                 "Always",
					"dnsPolicy":                     "ClusterFirst",
					"schedulerName":                 "default-scheduler",
					"terminationGracePeriodSeconds": float64(30),
					"securityContext":               map[string]any{},
					"serviceAccountName":            "demo-sa",
					"serviceAccount":                "demo-sa",
					"containers": []any{
						map[string]any{
							"name":                     "app",
							"image":                    "demo:v1",
							"terminationMessagePath":   "/dev/termination-log",
							"terminationMessagePolicy": "File",
							"resources":                map[string]any{},
							"ports": []any{
								map[string]any{"containerPort": float64(8080), "protocol": "TCP"},
							},
						},
					},
					"initContainers": []any{
						map[string]any{
							"name":                     "init",
							"image":                    "busybox:1",
							"terminationMessagePath":   "/dev/termination-log",
							"terminationMessagePolicy": "File",
							"resources":                map[string]any{},
						},
					},
				},
			},
		},
		"status": map[string]any{"readyReplicas": float64(3)},
	}
	target := map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name": "demo",
		},
		"spec": map[string]any{
			"replicas": float64(2),
			"selector": map[string]any{"matchLabels": map[string]any{"app": "demo"}},
			"template": map[string]any{
				"spec": map[string]any{
					"serviceAccountName": "demo-sa",
					"containers": []any{
						map[string]any{
							"name":  "app",
							"image": "demo:v1",
							"ports": []any{
								map[string]any{"containerPort": float64(8080)},
							},
						},
					},
					"initContainers": []any{
						map[string]any{
							"name":  "init",
							"image": "busybox:1",
						},
					},
				},
			},
		},
	}
	diffs := diffArgoManagedObjects(live, target, 20)
	if len(diffs) != 3 {
		t.Fatalf("期望仅保留 3 条真实差异（过滤系统元数据与 K8s 默认值），实际 %d: %+v", len(diffs), diffs)
	}
	if diffs[0].JSONPointer != "/metadata/annotations/cattle.io~1timestamp" || !diffs[0].Ignorable {
		t.Fatalf("注解路径转义错误: %+v", diffs[0])
	}
	if diffs[1].JSONPointer != "/spec/replicas" || !diffs[1].Ignorable {
		t.Fatalf("副本数差异路径错误: %+v", diffs[1])
	}
	if diffs[2].JSONPointer != "/spec/template/metadata/annotations/cattle.io~1timestamp" || !diffs[2].Ignorable {
		t.Fatalf("Pod 模板注解路径错误: %+v", diffs[2])
	}
	if isIgnorableDeploymentPointer("/spec/selector/matchLabels/app") || isIgnorableDeploymentPointer("/metadata/name") {
		t.Fatal("selector 与 metadata.name 不应允许免管")
	}
}
