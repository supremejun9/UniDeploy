package service

import (
	"context"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
)

// TestValidatePlatformSettings 平台运行参数范围校验
func TestValidatePlatformSettings(t *testing.T) {
	valid := model.PlatformSettings{
		MaxInflight:         10,
		ApprovalExpireHours: 48,
		BuildTimeoutMinutes: 30,
		StaleActiveDays:     7,
	}
	if err := validatePlatformSettings(valid); err != nil {
		t.Fatalf("合法值不应报错: %v", err)
	}
	if err := validatePlatformSettings(model.PlatformSettings{MaxInflight: -1, ApprovalExpireHours: 48, BuildTimeoutMinutes: 30, StaleActiveDays: 7}); err == nil {
		t.Fatal("并发上限为负应拒绝")
	}
	if err := validatePlatformSettings(model.PlatformSettings{MaxInflight: 101, ApprovalExpireHours: 48, BuildTimeoutMinutes: 30, StaleActiveDays: 7}); err == nil {
		t.Fatal("并发上限超 100 应拒绝")
	}
	if err := validatePlatformSettings(model.PlatformSettings{MaxInflight: 10, ApprovalExpireHours: 0, BuildTimeoutMinutes: 30, StaleActiveDays: 7}); err == nil {
		t.Fatal("审批超时 0 应拒绝")
	}
	if err := validatePlatformSettings(model.PlatformSettings{MaxInflight: 10, ApprovalExpireHours: 48, BuildTimeoutMinutes: 4, StaleActiveDays: 7}); err == nil {
		t.Fatal("构建超时低于 5 分钟应拒绝")
	}
	if err := validatePlatformSettings(model.PlatformSettings{MaxInflight: 10, ApprovalExpireHours: 48, BuildTimeoutMinutes: 30, StaleActiveDays: -1}); err == nil {
		t.Fatal("清理阈值应为非负（0=关闭）")
	}
}

// TestPlatformSettingsDefaultsOverrideApplier 引导默认值 → 库覆盖 → 热更新回调全链
func TestPlatformSettingsDefaultsOverrideApplier(t *testing.T) {
	db := testServiceDB(t)
	svc := newSettingServiceForTest(t)
	ctx := context.Background()
	t.Cleanup(func() {
		db.Unscoped().Where("key = ?", model.SettingKeyPlatform).Delete(&model.SystemSetting{})
	})

	defaults := model.PlatformSettings{
		MaxInflight:         10,
		ApprovalExpireHours: 48,
		BuildTimeoutMinutes: 30,
		StaleActiveDays:     7,
	}
	applied := make(chan model.PlatformSettings, 4)
	svc.SetPlatformRuntime(defaults, func(ps model.PlatformSettings) {
		applied <- ps
	})

	// 库中无记录：生效值 = 引导默认值，overridden=false，无热更新
	view, err := svc.GetPlatformSettings(ctx)
	if err != nil {
		t.Fatalf("读取平台设置失败: %v", err)
	}
	if view.Overridden || view.Effective != defaults || view.Defaults != defaults {
		t.Fatalf("无覆盖时应返回引导默认值，实际 %+v", view)
	}

	// 保存覆盖配置：生效值切换 + 热更新回调收到新值
	// （健康分权重为新增字段，库值保存后读取时会归一化，这里显式带上）
	updated := model.PlatformSettings{
		MaxInflight:          20,
		ApprovalExpireHours:  72,
		BuildTimeoutMinutes:  60,
		StaleActiveDays:      14,
		HealthWeightBuild:    30,
		HealthWeightDeploy:   30,
		HealthWeightApproval: 20,
		HealthWeightGitops:   20,
	}
	saved, err := svc.UpdatePlatformSettings(ctx, updated)
	if err != nil {
		t.Fatalf("保存平台设置失败: %v", err)
	}
	if !saved.Overridden || saved.Effective != updated {
		t.Fatalf("保存后生效值应为新配置，实际 %+v", saved)
	}
	select {
	case got := <-applied:
		if got != updated {
			t.Fatalf("热更新回调应收到新配置，实际 %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("保存后未触发热更新回调")
	}

	// 再次读取：库值优先
	view, err = svc.GetPlatformSettings(ctx)
	if err != nil {
		t.Fatalf("读取平台设置失败: %v", err)
	}
	if !view.Overridden || view.Effective != updated {
		t.Fatalf("库值应覆盖引导默认值，实际 %+v", view)
	}
}

// TestPlatformSettingsLoadOnStartup 启动加载：库中覆盖值经 apply 应用；
// 无记录时应用引导默认值（与构造初始值一致，统一走 apply 保持单一路径）
func TestPlatformSettingsLoadOnStartup(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	t.Cleanup(func() {
		db.Unscoped().Where("key = ?", model.SettingKeyPlatform).Delete(&model.SystemSetting{})
	})

	defaults := model.PlatformSettings{MaxInflight: 10, ApprovalExpireHours: 48, BuildTimeoutMinutes: 30, StaleActiveDays: 7}
	// 加载时 NormalizeHealthWeights 会把缺省权重归一化为各 25，saved 需带上
	saved := model.PlatformSettings{MaxInflight: 5, ApprovalExpireHours: 24, BuildTimeoutMinutes: 45, StaleActiveDays: 3,
		HealthWeightBuild: 25, HealthWeightDeploy: 25, HealthWeightApproval: 25, HealthWeightGitops: 25}

	// 预置库中覆盖记录（模拟另一副本保存）
	writer := newSettingServiceForTest(t)
	if _, err := writer.UpdatePlatformSettings(ctx, saved); err != nil {
		t.Fatalf("预置覆盖记录失败: %v", err)
	}

	loader := newSettingServiceForTest(t)
	applied := make(chan model.PlatformSettings, 4)
	loader.SetPlatformRuntime(defaults, func(ps model.PlatformSettings) { applied <- ps })
	if err := loader.LoadPlatformSettingsOnStartup(ctx); err != nil {
		t.Fatalf("启动加载失败: %v", err)
	}
	select {
	case got := <-applied:
		if got != saved {
			t.Fatalf("启动应应用库中覆盖值，实际 %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("启动加载未触发 apply")
	}

	// 无覆盖记录时应用引导默认值
	db.Unscoped().Where("key = ?", model.SettingKeyPlatform).Delete(&model.SystemSetting{})
	if err := loader.LoadPlatformSettingsOnStartup(ctx); err != nil {
		t.Fatalf("启动加载失败: %v", err)
	}
	select {
	case got := <-applied:
		if got != defaults {
			t.Fatalf("无覆盖记录应应用引导默认值，实际 %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("无覆盖记录启动加载未触发 apply")
	}
}

// TestPlatformSettingsRefreshSkipsUnset 多副本收敛：无覆盖记录时刷新不动作
// （避免旁路副本把已热更新的值拉回引导默认），有覆盖记录时应用
func TestPlatformSettingsRefreshSkipsUnset(t *testing.T) {
	db := testServiceDB(t)
	svc := newSettingServiceForTest(t)
	ctx := context.Background()
	t.Cleanup(func() {
		db.Unscoped().Where("key = ?", model.SettingKeyPlatform).Delete(&model.SystemSetting{})
	})

	defaults := model.PlatformSettings{MaxInflight: 10, ApprovalExpireHours: 48, BuildTimeoutMinutes: 30, StaleActiveDays: 7}
	calls := 0
	svc.SetPlatformRuntime(defaults, func(model.PlatformSettings) { calls++ })

	// 无覆盖记录：刷新不触发 apply
	svc.RefreshPlatformSettings(ctx)
	if calls != 0 {
		t.Fatalf("无覆盖记录刷新不应触发 apply，实际 %d 次", calls)
	}

	// 有覆盖记录：刷新应用库值
	saved := model.PlatformSettings{MaxInflight: 3, ApprovalExpireHours: 12, BuildTimeoutMinutes: 90, StaleActiveDays: 1}
	if _, err := svc.UpdatePlatformSettings(ctx, saved); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	calls = 0
	svc.RefreshPlatformSettings(ctx)
	if calls != 1 {
		t.Fatalf("有覆盖记录刷新应触发一次 apply，实际 %d 次", calls)
	}
}

// TestInflightLimiterResize 可变信号量：容量满时排队，调大即时放行，释放唤醒
func TestInflightLimiterResize(t *testing.T) {
	l := newInflightLimiter(1)
	ctx := context.Background()
	if err := l.acquire(ctx); err != nil {
		t.Fatalf("首次 acquire 失败: %v", err)
	}

	// 容量 1：第二个 acquire 排队
	queued := make(chan error, 1)
	go func() { queued <- l.acquire(ctx) }()
	select {
	case err := <-queued:
		t.Fatalf("容量满时排队者不应立即获槽: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	// 调大容量：排队者即时放行
	l.resize(2)
	select {
	case err := <-queued:
		if err != nil {
			t.Fatalf("调大容量后排队者应放行: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("调大容量后排队者未被放行")
	}

	// 释放唤醒新排队者
	l.release()
	waiter := make(chan error, 1)
	go func() { waiter <- l.acquire(ctx) }()
	select {
	case err := <-waiter:
		if err != nil {
			t.Fatalf("释放后等待者应获槽: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("释放后等待者未被唤醒")
	}
	l.release()
	l.release()
}

// TestDeploymentUpdateMaxInflight 热更新语义：调大放行排队受理、
// 切不限流放行全部等待、调小只挡新受理不抢占在途
func TestDeploymentUpdateMaxInflight(t *testing.T) {
	svc := &DeploymentService{}
	ctx := context.Background()

	svc.UpdateMaxInflight(1)
	if err := svc.acquireInflight(ctx); err != nil {
		t.Fatalf("首次获槽失败: %v", err)
	}
	queued := make(chan error, 1)
	go func() { queued <- svc.acquireInflight(ctx) }()
	select {
	case err := <-queued:
		t.Fatalf("上限 1 时第二个受理应排队: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	// 调大：排队受理放行
	svc.UpdateMaxInflight(3)
	select {
	case err := <-queued:
		if err != nil {
			t.Fatalf("调大上限后排队受理应放行: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("调大上限后排队受理未被放行")
	}
	svc.releaseInflight()
	svc.releaseInflight()

	// 切不限流（0）：排队中的等待者随之放行
	svc.UpdateMaxInflight(1)
	if err := svc.acquireInflight(ctx); err != nil {
		t.Fatalf("获槽失败: %v", err)
	}
	blocked := make(chan error, 1)
	go func() { blocked <- svc.acquireInflight(ctx) }()
	select {
	case err := <-blocked:
		t.Fatalf("上限 1 时应排队: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	svc.UpdateMaxInflight(0)
	select {
	case err := <-blocked:
		if err != nil {
			t.Fatalf("切不限流后等待者应放行: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("切不限流后等待者未被放行")
	}
	svc.releaseInflight()
	svc.releaseInflight()
}

// TestDeploymentUpdateMaxInflightFromUnlimitedRace 验证 P0-7：
// 初始不限流状态下已有请求在途时，运行期并发热切换为有限上限：
// 1. 无 Data Race；2. 在途请求释放后 used 精确回到 0（不变负）；3. 新限流上限立即生效。
func TestDeploymentUpdateMaxInflightFromUnlimitedRace(t *testing.T) {
	svc := &DeploymentService{}
	ctx := context.Background()

	// 初始不限流直接获槽
	if err := svc.acquireInflight(ctx); err != nil {
		t.Fatalf("初始不限流获槽失败: %v", err)
	}
	if err := svc.acquireInflight(ctx); err != nil {
		t.Fatalf("初始不限流二次获槽失败: %v", err)
	}

	// 并发热切换上限与释放，-race 下验证无数据竞争
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.UpdateMaxInflight(1)
	}()
	svc.releaseInflight()
	svc.releaseInflight()
	<-done

	l := svc.ensureInflight()
	l.mu.Lock()
	used := l.used
	l.mu.Unlock()
	if used != 0 {
		t.Fatalf("全部在途释放后 used 应为 0，实际 %d", used)
	}

	// 上限 1 生效：第 1 个获槽，第 2 个必须排队
	if err := svc.acquireInflight(ctx); err != nil {
		t.Fatalf("限流生效后首次获槽失败: %v", err)
	}
	defer svc.releaseInflight()

	waitCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	if err := svc.acquireInflight(waitCtx); err == nil {
		t.Fatal("上限 1 时第二个并发请求应被限流阻塞，而非直接放行")
	}
}
