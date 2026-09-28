package takeover

import (
	"context"
	"strings"
	"testing"
	"time"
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

func (f *fakeArgoManager) Has(ctx context.Context, name string) (bool, error) {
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

func testCfg(autoSync bool) ArgoAppConfig {
	return ArgoAppConfig{
		Name:                 "office-bpm-dev",
		SystemNamespace:      "argocd",
		DestinationNamespace: "kr-local",
		RepoURL:              "https://gitlab.example.com/team/gitops.git",
		Branch:               "main",
		TemplateName:         "java-springboot",
		AppName:              "office-bpm",
		ValuesPath:           "apps/office-bpm/values.yaml",
		AutoSync:             autoSync,
	}
}

func TestRenderTakeoverApplication(t *testing.T) {
	m := RenderTakeoverApplication(testCfg(false))
	meta, ok := m["metadata"].(map[string]any)
	if !ok || meta["name"] != "office-bpm-dev" || meta["namespace"] != "argocd" {
		t.Fatalf("metadata 错误: %v", meta)
	}
	labels, _ := meta["labels"].(map[string]any)
	if labels[LabelTakeover] != "true" || labels[LabelSourceDeployment] != "office-bpm" || labels[LabelManagedBy] != "unideploy" {
		t.Fatalf("标签错误: %v", labels)
	}
	spec, _ := m["spec"].(map[string]any)
	if spec["project"] != "zh" {
		t.Fatalf("project 错误: %v", spec["project"])
	}
	sources, _ := spec["sources"].([]any)
	if len(sources) != 2 {
		t.Fatalf("应有两个 source: %d", len(sources))
	}
	first, _ := sources[0].(map[string]any)
	if first["path"] != "templates/java-springboot" {
		t.Fatalf("source path 错误: %v", first["path"])
	}
	helm, _ := first["helm"].(map[string]any)
	valueFiles, _ := helm["valueFiles"].([]any)
	if len(valueFiles) != 1 || valueFiles[0] != "$values/apps/office-bpm/values.yaml" {
		t.Fatalf("valueFiles 错误: %v", valueFiles)
	}
	second, _ := sources[1].(map[string]any)
	if second["ref"] != "values" {
		t.Fatalf("第二 source ref 错误: %v", second["ref"])
	}
	dest, _ := spec["destination"].(map[string]any)
	if dest["namespace"] != "kr-local" || dest["server"] != "https://kubernetes.default.svc" {
		t.Fatalf("destination 错误: %v", dest)
	}
	policy, _ := spec["syncPolicy"].(map[string]any)
	if _, has := policy["automated"]; has {
		t.Fatalf("AutoSync=false 时创建态不应带 automated")
	}
	// AutoSync=true 渲染带 automated（仅用于回显完整配置；实际流程验证通过后才开启）
	m2 := RenderTakeoverApplication(testCfg(true))
	policy2, _ := m2["spec"].(map[string]any)["syncPolicy"].(map[string]any)
	automated, _ := policy2["automated"].(map[string]any)
	if automated["prune"] != false || automated["selfHeal"] != false {
		t.Fatalf("automated 应为 prune=false selfHeal=false: %v", automated)
	}
}

func TestEnsureTakeoverSuccess(t *testing.T) {
	mgr := &fakeArgoManager{health: "Healthy", syncStatus: "Synced", progressing: 2}
	result, err := EnsureTakeoverApplication(context.Background(), mgr, testCfg(true), 5*time.Second, time.Millisecond)
	if err != nil {
		t.Fatalf("首次同步应成功: %v", err)
	}
	if !result.AutoSyncEnabled || !mgr.autoSyncOn {
		t.Fatalf("验证通过后应开启 auto-sync")
	}
	if len(mgr.created) != 1 || mgr.synced != 1 {
		t.Fatalf("应创建 1 次并 sync 1 次: created=%d synced=%d", len(mgr.created), mgr.synced)
	}
	// 创建态 manifest 不带 automated
	policy, _ := mgr.created[0]["spec"].(map[string]any)["syncPolicy"].(map[string]any)
	if _, has := policy["automated"]; has {
		t.Fatalf("创建时 auto-sync 必须关闭")
	}
}

func TestEnsureTakeoverAutoSyncOff(t *testing.T) {
	mgr := &fakeArgoManager{health: "Healthy", syncStatus: "Synced"}
	result, err := EnsureTakeoverApplication(context.Background(), mgr, testCfg(false), 5*time.Second, time.Millisecond)
	if err != nil {
		t.Fatalf("首次同步应成功: %v", err)
	}
	if result.AutoSyncEnabled || mgr.autoSyncOn {
		t.Fatalf("auto_sync=false 时不应开启 automated")
	}
}

// T2 幂等续管：同名残留 Application（上次接管失败遗留）应跳过创建、继续 Sync 验证
func TestEnsureTakeoverApplicationResumesExisting(t *testing.T) {
	mgr := &fakeArgoManager{exists: true, health: "Healthy", syncStatus: "Synced"}
	_, err := EnsureTakeoverApplication(context.Background(), mgr, testCfg(false), time.Second, time.Millisecond)
	if err != nil {
		t.Fatalf("同名残留 Application 应续管而非报错,实际: %v", err)
	}
	if len(mgr.created) != 0 {
		t.Fatalf("续管不应重复创建,调用: %d", len(mgr.created))
	}
	if mgr.synced != 1 {
		t.Fatalf("续管应继续 Sync 验证,调用: %d", mgr.synced)
	}
}

func TestEnsureTakeoverApplicationCreatesWhenAbsent(t *testing.T) {
	mgr := &fakeArgoManager{health: "Healthy", syncStatus: "Synced"}
	_, err := EnsureTakeoverApplication(context.Background(), mgr, testCfg(false), time.Second, time.Millisecond)
	if err != nil {
		t.Fatalf("不存在时应创建,实际: %v", err)
	}
	if len(mgr.created) != 1 || mgr.synced != 1 {
		t.Fatalf("应 Create+Sync 各一次,created=%d synced=%d", len(mgr.created), mgr.synced)
	}
}

// T1 create_mr 模式：SkipFirstSync 时仅创建 Application，不触发首次 Sync（values 未合并前必 Degraded）
func TestEnsureTakeoverApplicationSkipFirstSync(t *testing.T) {
	mgr := &fakeArgoManager{}
	cfg := testCfg(false)
	cfg.SkipFirstSync = true
	_, err := EnsureTakeoverApplication(context.Background(), mgr, cfg, time.Second, time.Millisecond)
	if err != nil {
		t.Fatalf("SkipFirstSync 应成功创建,实际: %v", err)
	}
	if len(mgr.created) != 1 {
		t.Fatalf("应创建 Application,调用: %d", len(mgr.created))
	}
	if mgr.synced != 0 {
		t.Fatalf("SkipFirstSync 不应触发 Sync(values 未合并),调用: %d", mgr.synced)
	}
}

func TestEnsureTakeoverDegraded(t *testing.T) {
	mgr := &fakeArgoManager{health: "Degraded", syncStatus: "Synced"}
	_, err := EnsureTakeoverApplication(context.Background(), mgr, testCfg(true), 2*time.Second, time.Millisecond)
	if err == nil {
		t.Fatalf("Degraded 应失败")
	}
	if mgr.autoSyncOn {
		t.Fatalf("Degraded 时不应开启 auto-sync")
	}
}

func TestEnsureTakeoverTimeout(t *testing.T) {
	mgr := &fakeArgoManager{health: "Progressing", syncStatus: "OutOfSync"}
	_, err := EnsureTakeoverApplication(context.Background(), mgr, testCfg(true), 50*time.Millisecond, 10*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("同步超时应报错: %v", err)
	}
	if mgr.autoSyncOn {
		t.Fatalf("超时不应开启 auto-sync")
	}
}

func TestRollbackTakeoverApplication(t *testing.T) {
	// 已存在：删除
	mgr := &fakeArgoManager{exists: true}
	if err := RollbackTakeoverApplication(context.Background(), mgr, "office-bpm-dev"); err != nil {
		t.Fatalf("回滚应成功: %v", err)
	}
	if mgr.deleted != 1 {
		t.Fatalf("应删除 1 次: %d", mgr.deleted)
	}
	// 不存在：静默跳过
	mgr2 := &fakeArgoManager{}
	if err := RollbackTakeoverApplication(context.Background(), mgr2, "office-bpm-dev"); err != nil {
		t.Fatalf("Application 不存在应跳过: %v", err)
	}
	if mgr2.deleted != 0 {
		t.Fatalf("不存在时不应调用删除")
	}
}
