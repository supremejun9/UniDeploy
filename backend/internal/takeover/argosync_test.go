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

func (f *fakeArgoManager) Has(ctx context.Context, name string) (bool, error) {
	return f.exists || len(f.created) > 0, nil
}

func (f *fakeArgoManager) Create(ctx context.Context, manifest map[string]any) error {
	if f.exists {
		return ErrArgoAppExists
	}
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
	// 独立渲染函数仍可表达 automated；实际接管创建强制关闭。
	m2 := RenderTakeoverApplication(testCfg(true))
	policy2, _ := m2["spec"].(map[string]any)["syncPolicy"].(map[string]any)
	automated, _ := policy2["automated"].(map[string]any)
	if automated["prune"] != false || automated["selfHeal"] != false {
		t.Fatalf("automated 应为 prune=false selfHeal=false: %v", automated)
	}
}

func TestEnsureTakeoverSuccess(t *testing.T) {
	mgr := &fakeArgoManager{health: "Healthy", syncStatus: "Synced", progressing: 2}
	err := EnsureTakeoverApplication(context.Background(), mgr, testCfg(true))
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
	err := EnsureTakeoverApplication(context.Background(), mgr, testCfg(false))
	if err != nil {
		t.Fatalf("创建 Application 应成功: %v", err)
	}
	if mgr.autoSyncOn || mgr.synced != 0 {
		t.Fatalf("接管时不应同步或开启 automated")
	}
}

func TestEnsureTakeoverAlreadyExists(t *testing.T) {
	mgr := &fakeArgoManager{exists: true}
	err := EnsureTakeoverApplication(context.Background(), mgr, testCfg(false))
	if !errors.Is(err, ErrArgoAppExists) {
		t.Fatalf("Application 已存在应报 ErrArgoAppExists: %v", err)
	}
	if len(mgr.created) != 0 {
		t.Fatalf("冲突时不应创建")
	}
}

func TestEnsureTakeoverDegraded(t *testing.T) {
	mgr := &fakeArgoManager{health: "Degraded", syncStatus: "Synced"}
	err := EnsureTakeoverApplication(context.Background(), mgr, testCfg(true))
	if err != nil {
		t.Fatalf("未执行 Sync 时不应按 Health 判定失败: %v", err)
	}
	if mgr.autoSyncOn {
		t.Fatalf("Degraded 时不应开启 auto-sync")
	}
}

func TestEnsureTakeoverTimeout(t *testing.T) {
	mgr := &fakeArgoManager{health: "Progressing", syncStatus: "OutOfSync"}
	err := EnsureTakeoverApplication(context.Background(), mgr, testCfg(true))
	if err != nil || mgr.statusCalls != 0 {
		t.Fatalf("接管创建后不等待同步: %v", err)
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
