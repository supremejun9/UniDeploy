package takeover

import (
	"context"
	"errors"
	"fmt"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	typedappsv1 "k8s.io/client-go/kubernetes/typed/apps/v1"
)

type fakeLister struct {
	deployments typedappsv1.DeploymentInterface
}

func (l fakeLister) List(ctx context.Context, opts metav1.ListOptions) (*appsv1.DeploymentList, error) {
	return l.deployments.List(ctx, opts)
}

type fakeArgoApps struct {
	names map[string]struct{}
	err   error
}

func (f fakeArgoApps) ApplicationNames(ctx context.Context) (map[string]struct{}, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.names, nil
}

func int32Ptr(i int32) *int32 { return &i }

func newDeployment(name, namespace, image string, mutate func(*appsv1.Deployment)) *appsv1.Deployment {
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   namespace,
			UID:         types.UID("uid-" + name),
			Annotations: map[string]string{},
			Labels:      map[string]string{},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: int32Ptr(1),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": name}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: name, Image: image}},
				},
			},
		},
	}
	d.Status.AvailableReplicas = 1
	if mutate != nil {
		mutate(d)
	}
	return d
}

func newFakeLister(t *testing.T, deployments ...*appsv1.Deployment) fakeLister {
	t.Helper()
	objs := make([]runtime.Object, 0, len(deployments))
	for _, d := range deployments {
		objs = append(objs, d)
	}
	client := k8sfake.NewSimpleClientset(objs...)
	return fakeLister{deployments: client.AppsV1().Deployments(metav1.NamespaceAll)}
}

// scanWithArgs 辅助：构建 fake 环境
func scanWithArgs(lister DeploymentLister, argo ArgocdApps) ([]DiscoveredDeployment, error) {
	return NewScanner(lister, argo, "dev").Scan(context.Background())
}

func TestScanNormal(t *testing.T) {
	lister := newFakeLister(t,
		newDeployment("office-bpm", "kr-local", "harbor.example.com/dist/office-jdk:RC_1", func(d *appsv1.Deployment) {
			d.Spec.Template.Spec.Containers[0].ImagePullPolicy = "IfNotPresent"
		}),
	)
	result, err := scanWithArgs(lister, fakeArgoApps{})
	if err != nil {
		t.Fatalf("扫描应成功: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("应扫描到 1 个 Deployment: %d", len(result))
	}
	info := result[0].Info
	if info.Name != "office-bpm" || info.Namespace != "kr-local" {
		t.Fatalf("name/namespace 提取错误: %+v", info)
	}
	if info.Image != "harbor.example.com/dist/office-jdk:RC_1" {
		t.Fatalf("image 提取错误: %s", info.Image)
	}
	if info.Replicas != 1 || info.Status != "running" {
		t.Fatalf("replicas/status 错误: %+v", info)
	}
	if info.OwnerReferenced {
		t.Fatalf("无 ownerReferences 不应标记 owner_referenced")
	}
	// 完整对象保留供反推
	if result[0].Deployment == nil || len(result[0].Deployment.Spec.Template.Spec.Containers) == 0 {
		t.Fatalf("完整 Deployment 对象应保留")
	}
}

func TestScanEmpty(t *testing.T) {
	lister := newFakeLister(t)
	result, err := scanWithArgs(lister, fakeArgoApps{})
	if err != nil {
		t.Fatalf("扫描应成功: %v", err)
	}
	if result == nil || len(result) != 0 {
		t.Fatalf("空环境应返回空切片（非 nil）: %#v", result)
	}
}

func TestScanAlreadyManagedByLabel(t *testing.T) {
	lister := newFakeLister(t,
		newDeployment("app-meta", "ns", "repo/app:1", func(d *appsv1.Deployment) {
			d.Labels["app.kubernetes.io/instance"] = "app-meta"
		}),
		newDeployment("app-template", "ns", "repo/app:2", func(d *appsv1.Deployment) {
			d.Spec.Template.Labels["app.kubernetes.io/instance"] = "app-template"
		}),
		newDeployment("app-free", "ns", "repo/app:3", nil),
	)
	result, err := scanWithArgs(lister, fakeArgoApps{})
	if err != nil {
		t.Fatalf("扫描应成功: %v", err)
	}
	byName := map[string]ScannedDeployment{}
	for _, r := range result {
		byName[r.Info.Name] = r.Info
	}
	if !byName["app-meta"].AlreadyManaged || !byName["app-template"].AlreadyManaged {
		t.Fatalf("metadata/podTemplate 任一位置带 instance 标签都应标记 already_managed")
	}
	if byName["app-free"].AlreadyManaged {
		t.Fatalf("无标签无 ArgoCD 应用不应标记 already_managed")
	}
}

func TestScanAlreadyManagedByArgoCD(t *testing.T) {
	lister := newFakeLister(t,
		newDeployment("web", "ns", "repo/web:1", nil),
		newDeployment("api", "ns", "repo/api:1", nil),
	)
	argo := fakeArgoApps{names: map[string]struct{}{
		"web":     struct{}{},
		"api-dev": struct{}{}, // 平台命名规则 <name>-<envName>
	}}
	result, err := scanWithArgs(lister, argo)
	if err != nil {
		t.Fatalf("扫描应成功: %v", err)
	}
	byName := map[string]bool{}
	for _, r := range result {
		byName[r.Info.Name] = r.Info.AlreadyManaged
	}
	if !byName["web"] || !byName["api"] {
		t.Fatalf("同名及 <name>-<env> 形态的 ArgoCD 应用均应标记 already_managed: %v", byName)
	}
}

func TestScanArgoCDDegraded(t *testing.T) {
	lister := newFakeLister(t, newDeployment("web", "ns", "repo/web:1", nil))
	argo := fakeArgoApps{err: errors.New("argocd down")}
	result, err := scanWithArgs(lister, argo)
	if err != nil {
		t.Fatalf("ArgoCD 不可达时扫描应降级成功: %v", err)
	}
	if result[0].Info.AlreadyManaged {
		t.Fatalf("ArgoCD 不可达时应仅按标签判断")
	}
}

func TestScanOwnerReferenced(t *testing.T) {
	lister := newFakeLister(t,
		newDeployment("flux-app", "ns", "repo/app:1", func(d *appsv1.Deployment) {
			d.OwnerReferences = []metav1.OwnerReference{{Kind: "Kustomization", Name: "apps", APIVersion: "v1", UID: "u1"}}
		}),
	)
	result, err := scanWithArgs(lister, fakeArgoApps{})
	if err != nil {
		t.Fatalf("扫描应成功: %v", err)
	}
	if !result[0].Info.OwnerReferenced {
		t.Fatalf("有 ownerReferences 应标记 owner_referenced")
	}
}

func TestMatchTemplates(t *testing.T) {
	cases := []struct {
		image     string
		initConts int
		wantTpl   string
		wantConf  float64
	}{
		{"registry/jdk17-app:1", 0, "java-springboot", 0.9},
		{"registry/openjdk/dist/app:2", 0, "java-springboot", 0.9},
		{"registry/OpenJDK/app:1", 0, "java-springboot", 0.9}, // 大小写不敏感
		{"registry/golang-builder:1.22", 0, "go-generic", 0.9},
		{"registry/go-web:1", 0, "go-generic", 0.9},
		{"registry/node20/app:1", 0, "node-generic", 0.9},
		{"registry/npm-cache:1", 0, "node-generic", 0.9},
		{"registry/plain:1", 1, "generic", 0.6},
		{"registry/plain:1", 0, "generic", 0.5},
	}
	for _, tc := range cases {
		spec := appsv1.DeploymentSpec{}
		for i := 0; i < tc.initConts; i++ {
			spec.Template.Spec.InitContainers = append(spec.Template.Spec.InitContainers,
				corev1.Container{Name: fmt.Sprintf("init-%d", i)})
		}
		gotTpl, gotConf := MatchTemplate(tc.image, spec)
		if gotTpl != tc.wantTpl || gotConf != tc.wantConf {
			t.Errorf("MatchTemplate(%q, init=%d) = (%s, %v), want (%s, %v)",
				tc.image, tc.initConts, gotTpl, gotConf, tc.wantTpl, tc.wantConf)
		}
	}
}

// TestMatchTemplateByJavaEnv 镜像名无特征时，按 Java 运行时环境变量识别 java-springboot
func TestMatchTemplateByJavaEnv(t *testing.T) {
	javaVars := []string{"JAVA_OPTS", "JAVA_HOME", "SPRING_PROFILES_ACTIVE", "JAVA_TOOL_OPTIONS", "CATALINA_HOME"}
	for _, name := range javaVars {
		spec := appsv1.DeploymentSpec{}
		spec.Template.Spec.Containers = []corev1.Container{{
			Name:  "app",
			Image: "registry/office-bpm:RC_1",
			Env:   []corev1.EnvVar{{Name: name, Value: "x"}},
		}}
		gotTpl, gotConf := MatchTemplate("registry/office-bpm:RC_1", spec)
		if gotTpl != "java-springboot" || gotConf != 0.7 {
			t.Errorf("env %s 应匹配 java-springboot(0.7)，得到 (%s, %v)", name, gotTpl, gotConf)
		}
	}
	// 无特征变量仍走兜底
	spec := appsv1.DeploymentSpec{}
	spec.Template.Spec.Containers = []corev1.Container{{
		Name: "app", Env: []corev1.EnvVar{{Name: "PATH", Value: "/usr/bin"}},
	}}
	if tpl, conf := MatchTemplate("registry/office-bpm:RC_1", spec); tpl != "generic" {
		t.Errorf("无 Java 特征变量应匹配 generic，得到 (%s, %v)", tpl, conf)
	}
}

func TestScanStatus(t *testing.T) {
	lister := newFakeLister(t,
		newDeployment("running-app", "ns", "r/a:1", nil),
		newDeployment("pending-app", "ns", "r/b:1", func(d *appsv1.Deployment) {
			d.Status.AvailableReplicas = 0
		}),
		newDeployment("failed-app", "ns", "r/c:1", func(d *appsv1.Deployment) {
			d.Status.Conditions = []appsv1.DeploymentCondition{{
				Type:   appsv1.DeploymentProgressing,
				Status: corev1.ConditionFalse,
				Reason: "ProgressDeadlineExceeded",
			}}
		}),
	)
	result, err := scanWithArgs(lister, fakeArgoApps{})
	if err != nil {
		t.Fatalf("扫描应成功: %v", err)
	}
	byName := map[string]string{}
	for _, r := range result {
		byName[r.Info.Name] = r.Info.Status
	}
	if byName["running-app"] != "running" || byName["pending-app"] != "pending" || byName["failed-app"] != "failed" {
		t.Fatalf("状态推导错误: %v", byName)
	}
}

func TestScanListError(t *testing.T) {
	wantErr := errors.New("forbidden")
	scanner := NewScanner(failingLister{err: wantErr}, fakeArgoApps{}, "dev")
	if _, err := scanner.Scan(context.Background()); !errors.Is(err, wantErr) {
		t.Fatalf("列表失败应透传错误: %v", err)
	}
}

type failingLister struct{ err error }

func (f failingLister) List(ctx context.Context, opts metav1.ListOptions) (*appsv1.DeploymentList, error) {
	return nil, f.err
}

func TestIsSystemNamespace(t *testing.T) {
	cases := map[string]bool{
		"kube-system": true, "kube-public": true, "argocd": true,
		"cert-manager": true, "cattle-system": true, "fleet-system": true,
		"kubesphere-system": true,
		"argocd-prod":       false, "cert-manager-webhook": false, "default": false,
	}
	for ns, want := range cases {
		if got := isSystemNamespace(ns); got != want {
			t.Fatalf("isSystemNamespace(%q)=%v,期望 %v", ns, got, want)
		}
	}
}

func TestScanFiltersSystemNamespaces(t *testing.T) {
	lister := newFakeLister(t,
		newDeployment("sys-deploy", "kube-system", "r/a:1", nil),
		newDeployment("argo-deploy", "argocd", "r/b:1", nil),
		newDeployment("user-deploy", "default", "r/c:1", nil),
	)
	result, err := scanWithArgs(lister, fakeArgoApps{})
	if err != nil {
		t.Fatalf("扫描应成功: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("系统 ns 应被过滤,仅剩 1 条: %d", len(result))
	}
	if result[0].Info.Name != "user-deploy" || result[0].Info.Namespace != "default" {
		t.Fatalf("仅应保留 default 的 user-deploy: %+v", result[0].Info)
	}
}
