package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// newProbeEnv 直接落库创建探活测试环境（绕过 HTTP 层的权限与加密校验，
// BeforeCreate 钩子仍会生成 ID 并加密敏感字段；kubeconfig 存 YAML 明文，
// 与 service.Create 经 decodeKubeconfig 归一后的落库形态一致）
func newProbeEnv(t *testing.T, name string, k8sURL string, argocdURL string) *model.Environment {
	t.Helper()
	env := &model.Environment{
		Name:          name,
		K8sClusterURL: k8sURL,
		K8sKubeconfig: fakeKubeconfig(k8sURL),
		ArgoCDURL:     argocdURL,
		ArgoCDToken:   "probe-token",
		RegistryURL:   "registry.example.com/team",
		IsActive:      true,
	}
	if err := testDB.Create(env).Error; err != nil {
		t.Fatalf("创建探活测试环境失败: %v", err)
	}
	return env
}

func newProbeService() *service.EnvironmentService {
	return service.NewEnvironmentService(repository.NewEnvironmentRepository(testDB),
		repository.NewDeploymentRepository(testDB), repository.NewApplicationRepository(testDB),
		repository.NewUserRepository(testDB))
}

// sweepEnvironmentsForProbe 探活清场：ProbeAllEnvironments 扫描全表，
// 其他用例遗留的死环境（指向已关闭 fake server / 不可解析域名）会以
// 最长 45s/个 拖慢本轮甚至阻塞 DNS，先清空只留本用例创建的环境；
// CASCADE 连带清掉引用环境的部署与审批记录，后续用例均自建数据不受影响
func sweepEnvironmentsForProbe(t *testing.T) {
	t.Helper()
	if err := testDB.Exec("TRUNCATE environments CASCADE").Error; err != nil {
		t.Fatalf("探活清场失败: %v", err)
	}
}

// connectionStatusOf 读取探活落库结果
func connectionStatusOf(t *testing.T, envID string) (string, time.Time) {
	t.Helper()
	var env model.Environment
	if err := testDB.Unscoped().Where("id = ?", envID).First(&env).Error; err != nil {
		t.Fatalf("查询环境失败: %v", err)
	}
	if env.LastConnectionAt == nil {
		t.Fatal("探活后 last_connection_at 应已写入")
	}
	return env.LastConnectionStatus, *env.LastConnectionAt
}

// 场景：周期探活成功 → last_connection_status 落库 healthy，
// last_connection_at 为本次探活时间（仪表盘集群状态不再依赖手动 test-connection）
func TestProbeAllUpdatesHealthyStatus(t *testing.T) {
	sweepEnvironmentsForProbe(t)
	k8sSrv := startFakeK8sAPI(t)
	argoSrv := startFakeArgoCD(t)
	env := newProbeEnv(t, "probe-healthy", k8sSrv.URL, argoSrv.URL)

	probed, err := newProbeService().ProbeAllEnvironments(context.Background())
	if err != nil {
		t.Fatalf("周期探活失败: %v", err)
	}
	if probed < 1 {
		t.Fatalf("应至少探测 1 个环境，实际 %d", probed)
	}

	status, at := connectionStatusOf(t, env.ID)
	if status != "healthy" {
		t.Fatalf("探活成功应落库 healthy，实际 %s", status)
	}
	if elapsed := time.Since(at); elapsed < 0 || elapsed > time.Minute {
		t.Fatalf("last_connection_at 应为本次探活时间，实际 %s（偏差 %s）", at, elapsed)
	}
}

// 场景：周期探活失败（K8s/ArgoCD 均不可达）→ unhealthy；
// 同轮探活中正常环境不受失败环境影响，仍判定 healthy
func TestProbeAllMarksUnreachableUnhealthy(t *testing.T) {
	sweepEnvironmentsForProbe(t)
	k8sSrv := startFakeK8sAPI(t)
	argoSrv := startFakeArgoCD(t)
	// 先创建再关闭：拿到的 URL 已无监听者，连接必然被拒
	deadK8s := startFakeK8sAPI(t)
	deadArgo := startFakeArgoCD(t)
	deadURL, deadArgoURL := deadK8s.URL, deadArgo.URL
	deadK8s.Close()
	deadArgo.Close()

	healthy := newProbeEnv(t, "probe-mixed-healthy", k8sSrv.URL, argoSrv.URL)
	broken := newProbeEnv(t, "probe-mixed-dead", deadURL, deadArgoURL)

	if _, err := newProbeService().ProbeAllEnvironments(context.Background()); err != nil {
		t.Fatalf("周期探活失败: %v", err)
	}

	if status, _ := connectionStatusOf(t, broken.ID); status != "unhealthy" {
		t.Fatalf("不可达环境应落库 unhealthy，实际 %s", status)
	}
	if status, _ := connectionStatusOf(t, healthy.ID); status != "healthy" {
		t.Fatalf("同轮正常环境应落库 healthy，实际 %s", status)
	}
}

// 场景（E5 发现 35 回归）：环境数超过探活并发度时整轮仍覆盖全部环境并逐一落库——
// 串行实现在不可达环境耗尽单环境超时时会被 5 min 单轮预算截断，只探到前若干个
func TestProbeAllCoversAllEnvironments(t *testing.T) {
	sweepEnvironmentsForProbe(t)
	deadK8s := startFakeK8sAPI(t)
	deadArgo := startFakeArgoCD(t)
	deadURL, deadArgoURL := deadK8s.URL, deadArgo.URL
	deadK8s.Close()
	deadArgo.Close()

	const total = 20 // 大于 probeConcurrency(8)，必须跨多波回收信号量才能完成
	envs := make([]*model.Environment, 0, total)
	for i := 0; i < total; i++ {
		envs = append(envs, newProbeEnv(t, fmt.Sprintf("probe-bulk-%02d", i), deadURL, deadArgoURL))
	}

	probed, err := newProbeService().ProbeAllEnvironments(context.Background())
	if err != nil {
		t.Fatalf("周期探活失败: %v", err)
	}
	if probed != total {
		t.Fatalf("整轮应覆盖全部 %d 个环境，实际 %d", total, probed)
	}
	for _, env := range envs {
		if status, _ := connectionStatusOf(t, env.ID); status != "unhealthy" {
			t.Fatalf("环境 %s 应落库 unhealthy，实际 %s", env.Name, status)
		}
	}
}

// 场景：故障恢复后探活将 stale 状态翻转为 healthy（验证双向更新，而非只写一次）
func TestProbeFlipsStaleStatusToHealthy(t *testing.T) {
	sweepEnvironmentsForProbe(t)
	argoSrv := startFakeArgoCD(t)
	deadK8s := startFakeK8sAPI(t)
	deadURL := deadK8s.URL
	deadK8s.Close()

	env := newProbeEnv(t, "probe-recovery", deadURL, argoSrv.URL)
	svc := newProbeService()

	if _, err := svc.ProbeAllEnvironments(context.Background()); err != nil {
		t.Fatalf("周期探活失败: %v", err)
	}
	if status, _ := connectionStatusOf(t, env.ID); status != "unhealthy" {
		t.Fatalf("K8s 不可达时应落库 unhealthy，实际 %s", status)
	}

	// 故障恢复：kubeconfig 切回可用集群后再探活（Save 走 BeforeUpdate 加密钩子，与真实更新路径一致）
	freshK8s := startFakeK8sAPI(t)
	var row model.Environment
	if err := testDB.Where("id = ?", env.ID).First(&row).Error; err != nil {
		t.Fatalf("加载环境失败: %v", err)
	}
	row.K8sKubeconfig = fakeKubeconfig(freshK8s.URL)
	if err := testDB.Save(&row).Error; err != nil {
		t.Fatalf("更新 kubeconfig 失败: %v", err)
	}
	if _, err := svc.ProbeAllEnvironments(context.Background()); err != nil {
		t.Fatalf("恢复后探活失败: %v", err)
	}
	if status, _ := connectionStatusOf(t, env.ID); status != "healthy" {
		t.Fatalf("故障恢复后应翻转为 healthy，实际 %s", status)
	}
}
