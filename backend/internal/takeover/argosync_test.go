package takeover

import (
	"context"
	"errors"
	"testing"
)

// fakeArgoManager ArgoAppManager 测试替身
type fakeArgoManager struct {
	exists        bool
	created       []map[string]any
	synced        int
	autoSyncOn    bool
	deleted       int
	deleteMissing bool

	health      string
	syncStatus  string
	statusCalls int
	// 前 N 次 Status 返回 Progressing，之后返回目标状态
	progressing int
	statusErr   error
}

func (f *fakeArgoManager) Has(ctx context.Context, name string, project string) (bool, error) {
	return f.exists || len(f.created) > 0, nil
}

func (f *fakeArgoManager) Create(ctx context.Context, manifest map[string]any) error {
	f.created = append(f.created, manifest)
	return nil
}

func (f *fakeArgoManager) Sync(ctx context.Context, name string) error {
	f.synced++
	return nil
}

func (f *fakeArgoManager) Status(ctx context.Context, name string) (string, string, error) {
	if f.statusErr != nil {
		return "", "", f.statusErr
	}
	f.statusCalls++
	if f.progressing > 0 {
		f.progressing--
		return "Progressing", "OutOfSync", nil
	}
	return f.health, f.syncStatus, nil
}

func (f *fakeArgoManager) EnableAutoSync(ctx context.Context, name string) error {
	f.autoSyncOn = true
	return nil
}

func (f *fakeArgoManager) Delete(ctx context.Context, name string) error {
	if f.deleteMissing {
		return nil
	}
	f.deleted++
	return nil
}

func testCfg() ArgoAppConfig {
	return ArgoAppConfig{
		Name:                 "office-bpm-dev",
		Project:              "dev",
		SystemNamespace:      "argocd",
		DestinationServer:    "https://k8s-dev.internal:6443",
		DestinationNamespace: "kr-local",
		RepoURL:              "https://gitlab.example.com/team/gitops.git",
		Branch:               "main",
		KustomizePath:        "envs/dev/office-bpm",
		AppName:              "office-bpm",
		ApplicationID:        "app-uuid-1",
		EnvironmentID:        "env-uuid-dev",
		EnvironmentName:      "dev",
	}
}

func TestRenderTakeoverApplication(t *testing.T) {
	m, err := RenderTakeoverApplication(testCfg())
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	meta, ok := m["metadata"].(map[string]any)
	if !ok || meta["name"] != "office-bpm-dev" || meta["namespace"] != "argocd" {
		t.Fatalf("metadata 错误: %v", meta)
	}
	if _, has := meta["finalizers"]; has {
		t.Fatalf("v2.0 应用默认不应带级联删除 finalizer")
	}
	labels, _ := meta["labels"].(map[string]any)
	if labels[LabelTakeover] != "true" || labels[LabelSourceDeployment] != "office-bpm" || labels[LabelManagedBy] != "unideploy" {
		t.Fatalf("标签错误: %v", labels)
	}
	if labels["unideploy.io/application-id"] != "app-uuid-1" || labels["unideploy.io/environment-id"] != "env-uuid-dev" || labels["unideploy.io/environment-name"] != "dev" {
		t.Fatalf("环境归属标签缺失: %v", labels)
	}
	spec, _ := m["spec"].(map[string]any)
	if spec["project"] != "dev" {
		t.Fatalf("project 错误: %v", spec["project"])
	}
	if _, multi := spec["sources"]; multi {
		t.Fatalf("应为单 source 形态")
	}
	source, _ := spec["source"].(map[string]any)
	if source["path"] != "envs/dev/office-bpm" {
		t.Fatalf("source path 应为 envs/dev/office-bpm，实际: %v", source["path"])
	}
	if source["repoURL"] != "https://gitlab.example.com/team/gitops.git" || source["targetRevision"] != "main" {
		t.Fatalf("source repoURL/revision 错误: %v", source)
	}
	if _, hasHelm := source["helm"]; hasHelm {
		t.Fatalf("v2.0 Kustomize 模式严禁输出 helm 块: %v", source)
	}
	dest, _ := spec["destination"].(map[string]any)
	if dest["namespace"] != "kr-local" || dest["server"] != "https://k8s-dev.internal:6443" {
		t.Fatalf("destination 错误: %v", dest)
	}
	policy, _ := spec["syncPolicy"].(map[string]any)
	if _, has := policy["automated"]; has {
		t.Fatalf("接管默认观察态应关闭 automated")
	}
	syncOpts, _ := policy["syncOptions"].([]any)
	foundPruneLast, foundRespectIgnore := false, false
	for _, opt := range syncOpts {
		switch opt {
		case "PruneLast=true":
			foundPruneLast = true
		case "RespectIgnoreDifferences=true":
			foundRespectIgnore = true
		case "ServerSideApply=true":
			t.Fatalf("不得全局开启 ServerSideApply=true")
		}
	}
	if !foundPruneLast || !foundRespectIgnore {
		t.Fatalf("syncOptions 缺少标配项: %v", syncOpts)
	}
}

func TestRenderTakeoverApplicationHPAManagedAddsReplicasIgnore(t *testing.T) {
	cfg := testCfg()
	cfg.HPAManaged = true
	m, err := RenderTakeoverApplication(cfg)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	spec, _ := m["spec"].(map[string]any)
	ig, ok := spec["ignoreDifferences"].([]map[string]any)
	if !ok || len(ig) != 1 {
		t.Fatalf("HPAManaged=true 应自动注入 ignoreDifferences: %v", spec["ignoreDifferences"])
	}
	ptrs, _ := ig[0]["jsonPointers"].([]string)
	if len(ptrs) != 1 || ptrs[0] != "/spec/replicas" {
		t.Fatalf("应包含 /spec/replicas，实际: %v", ptrs)
	}
}

func TestEnsureTakeoverSuccess(t *testing.T) {
	mgr := &fakeArgoManager{health: "Healthy", syncStatus: "Synced", progressing: 2}
	err := EnsureTakeoverApplication(context.Background(), mgr, testCfg())
	if err != nil {
		t.Fatalf("创建 Application 应成功: %v", err)
	}
	if mgr.autoSyncOn {
		t.Fatalf("接管时不能开启 auto-sync")
	}
	if len(mgr.created) != 1 || mgr.synced != 0 || mgr.statusCalls != 0 {
		t.Fatalf("只应创建 Application: created=%d synced=%d status=%d", len(mgr.created), mgr.synced, mgr.statusCalls)
	}
	// 创建态 manifest 不带 automated
	policy, _ := mgr.created[0]["spec"].(map[string]any)["syncPolicy"].(map[string]any)
	if _, has := policy["automated"]; has {
		t.Fatalf("创建时 auto-sync 必须关闭")
	}
}

func TestEnsureTakeoverAutoSyncOff(t *testing.T) {
	mgr := &fakeArgoManager{health: "Healthy", syncStatus: "Synced"}
	err := EnsureTakeoverApplication(context.Background(), mgr, testCfg())
	if err != nil {
		t.Fatalf("创建 Application 应成功: %v", err)
	}
	if mgr.autoSyncOn || mgr.synced != 0 {
		t.Fatalf("接管时不应同步或开启 automated")
	}
}

func TestEnsureTakeoverAlreadyExists(t *testing.T) {
	mgr := &fakeArgoManager{exists: true}
	err := EnsureTakeoverApplication(context.Background(), mgr, testCfg())
	if !errors.Is(err, ErrArgoAppExists) {
		t.Fatalf("Application 已存在应报 ErrArgoAppExists: %v", err)
	}
	if len(mgr.created) != 0 {
		t.Fatalf("冲突时不应创建")
	}
}

func TestEnsureTakeoverDegraded(t *testing.T) {
	mgr := &fakeArgoManager{health: "Degraded", syncStatus: "Synced"}
	err := EnsureTakeoverApplication(context.Background(), mgr, testCfg())
	if err != nil {
		t.Fatalf("未执行 Sync 时不应按 Health 判定失败: %v", err)
	}
	if mgr.autoSyncOn {
		t.Fatalf("Degraded 时不应开启 auto-sync")
	}
}

func TestEnsureTakeoverTimeout(t *testing.T) {
	mgr := &fakeArgoManager{health: "Progressing", syncStatus: "OutOfSync"}
	err := EnsureTakeoverApplication(context.Background(), mgr, testCfg())
	if err != nil || mgr.statusCalls != 0 {
		t.Fatalf("接管创建后不等待同步: %v", err)
	}
	if mgr.autoSyncOn {
		t.Fatalf("超时不应开启 auto-sync")
	}
}

// TestChecksumIgnoreDifferences checksum/* 注解免管规则生成：逐键 jsonPointer（/ 转义
// ~1）、排序确定；无该类注解时返回 nil；其他注解不纳入
func TestChecksumIgnoreDifferences(t *testing.T) {
	d := newDeployment("rc-aml-fe", "kr-local", "harbor.example.com/uat/rc-aml-fe:v1", nil)
	d.Spec.Template.Annotations = map[string]string{
		"checksum/nginx-config": "de4bca9b",
		"checksum/other":        "abc123",
		"yangtse.io/network":    "rc-aml-fe",
	}
	ig := ChecksumIgnoreDifferences(d)
	if len(ig) != 1 {
		t.Fatalf("应生成 1 条免管规则: %v", ig)
	}
	pointers, ok := ig[0]["jsonPointers"].([]string)
	if !ok || len(pointers) != 2 {
		t.Fatalf("jsonPointers 应含 2 个键: %v", ig[0])
	}
	if pointers[0] != "/spec/template/metadata/annotations/checksum~1nginx-config" ||
		pointers[1] != "/spec/template/metadata/annotations/checksum~1other" {
		t.Fatalf("jsonPointer 转义/排序错误: %v", pointers)
	}
	if ig[0]["group"] != "apps" || ig[0]["kind"] != "Deployment" {
		t.Fatalf("group/kind 错误: %v", ig[0])
	}
	if ChecksumIgnoreDifferences(nil) != nil {
		t.Fatal("nil Deployment 应返回 nil")
	}
	plain := newDeployment("app-a", "dev", "harbor.example.com/dist/app-a:v1", nil)
	plain.Spec.Template.Annotations = map[string]string{"yangtse.io/network": "app-a"}
	if ChecksumIgnoreDifferences(plain) != nil {
		t.Fatal("无 checksum 注解时不应生成免管规则")
	}
}

func TestDefaultTakeoverIgnoreDifferencesRancherAndRestartedAt(t *testing.T) {
	d := newDeployment("office-bpm", "kr-local", "harbor.example.com/dist/office-bpm:v1", nil)
	d.Annotations = map[string]string{
		"cattle.io/status": `{"Conditions":[]}`,
		"custom/keep":      "1",
	}
	d.Spec.Template.Namespace = "kr-local"
	d.Spec.Template.Annotations = map[string]string{
		"checksum/config":                   "abc",
		"cattle.io/timestamp":               "2026-12-23T10:21:20Z",
		"kubectl.kubernetes.io/restartedAt": "2026-03-15T16:18:43+08:00",
		"prometheus.io/scrape":              "true",
	}
	ig := DefaultTakeoverIgnoreDifferences(d)
	if len(ig) != 1 {
		t.Fatalf("应生成 1 条 Deployment 免管规则: %v", ig)
	}
	ptrs, _ := ig[0]["jsonPointers"].([]string)
	want := []string{
		"/metadata/annotations/cattle.io~1status",
		"/spec/template/metadata/annotations/cattle.io~1timestamp",
		"/spec/template/metadata/annotations/checksum~1config",
		"/spec/template/metadata/annotations/kubectl.kubernetes.io~1restartedAt",
		"/spec/template/metadata/namespace",
	}
	if len(ptrs) != len(want) {
		t.Fatalf("jsonPointers 数量不符: got=%v want=%v", ptrs, want)
	}
	for i := range want {
		if ptrs[i] != want[i] {
			t.Fatalf("jsonPointers[%d] = %q, want %q", i, ptrs[i], want[i])
		}
	}
	userFields := DefaultTakeoverUserIgnoreFields(d)
	if len(userFields) != 4 {
		t.Fatalf("用户可见免管字段应为 4 条（不含 checksum/*），实际: %v", userFields)
	}
}

// TestRenderTakeoverApplicationIgnoreDifferences 免管规则透传渲染到 spec.ignoreDifferences；
// 未传时不渲染该键
func TestRenderTakeoverApplicationIgnoreDifferences(t *testing.T) {
	cfg := testCfg()
	cfg.IgnoreDifferences = ChecksumIgnoreDifferences(nil) // nil → 不渲染
	m, err := RenderTakeoverApplication(cfg)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if _, has := m["spec"].(map[string]any)["ignoreDifferences"]; has {
		t.Fatal("空免管规则不应渲染 ignoreDifferences 键")
	}

	cfg.IgnoreDifferences = []map[string]any{{
		"group": "apps", "kind": "Deployment",
		"jsonPointers": []string{"/spec/template/metadata/annotations/checksum~1nginx-config"},
	}}
	m, err = RenderTakeoverApplication(cfg)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	ig, has := m["spec"].(map[string]any)["ignoreDifferences"]
	if !has {
		t.Fatal("免管规则应渲染进 spec.ignoreDifferences")
	}
	rules, _ := ig.([]map[string]any)
	if len(rules) != 1 || rules[0]["group"] != "apps" {
		t.Fatalf("ignoreDifferences 内容错误: %v", ig)
	}
}
