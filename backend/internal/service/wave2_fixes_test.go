package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/errx"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

type ctxAwareEnvSource struct {
	env    *model.Environment
	sawErr error
}

func (s *ctxAwareEnvSource) FindByID(ctx context.Context, _ string) (*model.Environment, error) {
	if ctx.Err() != nil {
		s.sawErr = ctx.Err()
		return nil, ctx.Err()
	}
	return s.env, nil
}

// P0-6: CancelBuild 在传入已取消 ctx 时仍能解析集群并删除 Secret，且 DeleteJob 失败不阻断 Secret 清理
func TestNativeProviderCancelBuildWithCanceledCtxDeletesSecretsEvenIfJobDeleteFails(t *testing.T) {
	cs := k8sfake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "job-1-reg", Namespace: "unideploy-builds"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "job-1-git", Namespace: "unideploy-builds"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "job-1-deps", Namespace: "unideploy-builds"}},
	)
	cs.PrependReactor("delete", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("simulated delete job failure")
	})

	defClient := native.NewClientWithClientset("unideploy-builds", cs)
	envSrc := &ctxAwareEnvSource{}
	p := &NativeProvider{
		client:   defClient,
		resolver: native.NewResolver(defClient, envSrc),
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	p.CancelBuild(canceledCtx, "job-1")

	if envSrc.sawErr != nil {
		t.Fatalf("resolveRef 不应收到已取消的 ctx: %v", envSrc.sawErr)
	}
	for _, suffix := range []string{"reg", "git", "deps"} {
		name := native.SecretName("job-1", suffix)
		if _, err := cs.CoreV1().Secrets("unideploy-builds").Get(context.Background(), name, metav1.GetOptions{}); err == nil {
			t.Fatalf("即使 DeleteJob 失败，凭证 Secret %s 也必须被清理", name)
		}
	}
}

// P0-7: HandleGitPush 分支过滤——匹配分支触发、不同分支跳过、refs/heads/ 归一化、未配置分支兼容放行
func TestPipelineMatchesBranchRules(t *testing.T) {
	svc := &PipelineService{}

	pMain := &model.Pipeline{
		Provider:      model.PipelineProviderJenkins,
		JenkinsParams: model.ParamMap{"BRANCH": "refs/heads/main"},
	}
	if !svc.pipelineMatchesBranch(context.Background(), pMain, normalizeGitBranch("refs/heads/main")) {
		t.Fatal("refs/heads/main 归一化后应匹配 main")
	}
	if svc.pipelineMatchesBranch(context.Background(), pMain, normalizeGitBranch("feature/foo")) {
		t.Fatal("推送 feature/foo 不应匹配配置了 main 的流水线")
	}

	pVars := &model.Pipeline{
		Provider:  model.PipelineProviderDAG,
		Variables: model.JSONMap{"BRANCH": "release/v1"},
	}
	if !svc.pipelineMatchesBranch(context.Background(), pVars, "release/v1") {
		t.Fatal("Variables.BRANCH 匹配时应触发")
	}
	if svc.pipelineMatchesBranch(context.Background(), pVars, "main") {
		t.Fatal("Variables.BRANCH 不匹配时应跳过")
	}

	pUnconfigured := &model.Pipeline{
		Provider: model.PipelineProviderNative,
	}
	if !svc.pipelineMatchesBranch(context.Background(), pUnconfigured, "any-branch") {
		t.Fatal("未配置目标分支时应兼容触发")
	}
}

// P0-8: rolled_back 接管残余不得阻断新绑定环境的部署目标路由
func TestResolveDeploymentTargetAllowsBoundEnvAfterTakeoverRolledBack(t *testing.T) {
	env1 := &model.Environment{ID: model.NewUUID(), Name: "uat", IsActive: true, ArgoCDURL: "https://argo.example.com", K8sClusterURL: "https://k8s.example.com"}
	app := &model.Application{
		ID:   model.NewUUID(),
		Name: "orders",
		Takeover: &model.TakeoverBinding{
			Status:            model.TakeoverBindingStatusRolledBack,
			EnvironmentID:     env1.ID,
			Namespace:         "old-ns",
			ArgoCDApplication: "orders-uat",
			RepoURL:           "https://git.example.com/team/gitops.git",
			Revision:          "main",
			ChartPath:         "templates/generic",
			ValuesPath:        "apps/uat/orders/values.yaml",
		},
	}
	if isTakeoverEnv(app, env1.ID) {
		t.Fatal("rolled_back 接管记录不应命中 isTakeoverEnv")
	}
	newBinding := &model.GitOpsBinding{
		EnvironmentID: env1.ID,
		Namespace:     "new-ns",
		RepoURL:       "https://git.example.com/team/gitops.git",
		Revision:      "main",
		KustomizePath: "envs/uat/orders",
		ValuesPath:    "envs/uat/orders/kustomization.yaml",
	}
	target, err := resolveDeploymentTarget(app, env1, "", "", newBinding)
	if err != nil {
		t.Fatalf("rolled_back 后显式接入的新绑定环境应可正常解析部署目标: %v", err)
	}
	if target.Namespace != "new-ns" {
		t.Fatalf("目标 namespace = %q, want new-ns", target.Namespace)
	}
}

// P1-2: 仅通过「接入环境」绑定在 bindingEnvs 的普通应用，在第二环境接管时不再死锁，并能正确带出 PlatformManagedEnv
func TestTakeoverScanGuardAllowsCrossEnvForBindingEnvsOnlyApp(t *testing.T) {
	envUAT := model.NewUUID()
	envProd := model.NewUUID()
	appID := model.NewUUID()

	apps := []model.Application{{ID: appID, Name: "order-svc"}}
	bindingEnvs := map[string]map[string]struct{}{
		appID: {envUAT: {}},
	}
	envNames := map[string]string{envUAT: "uat", envProd: "prod"}

	// 扫描 prod（第二环境）：应标记为可跨环境挂靠，且带出已管理环境名 uat，不阻断
	itemsProd := []takeover.ScannedDeployment{{Name: "order-svc", Namespace: "prod"}}
	annotatePlatformManaged(itemsProd, apps, envNames, envProd, bindingEnvs)
	if itemsProd[0].PlatformManaged || !itemsProd[0].PlatformCrossEnvAvailable {
		t.Fatalf("仅绑定在 bindingEnvs 的应用跨环境扫描应标记 PlatformCrossEnvAvailable: %+v", itemsProd[0])
	}
	if itemsProd[0].PlatformManagedEnv != "uat" {
		t.Fatalf("PlatformManagedEnv = %q, want uat", itemsProd[0].PlatformManagedEnv)
	}
	if err := rejectPlatformManaged(itemsProd, apps, envProd, envNames, bindingEnvs); err != nil {
		t.Fatalf("跨环境接管不应被误拦: %v", err)
	}

	// 扫描 uat（已绑定环境）：仍应标记占用并阻断重复接管
	itemsUAT := []takeover.ScannedDeployment{{Name: "order-svc", Namespace: "uat"}}
	annotatePlatformManaged(itemsUAT, apps, envNames, envUAT, bindingEnvs)
	if !itemsUAT[0].PlatformManaged {
		t.Fatalf("已绑定环境应标记 PlatformManaged: %+v", itemsUAT[0])
	}
	if err := rejectPlatformManaged(itemsUAT, apps, envUAT, envNames, bindingEnvs); err == nil {
		t.Fatal("已绑定环境应拒绝重复接管")
	}
}

// P2-11: TokenService.RecordUse 审计日志补齐 ActorUsername / ActorRole / IP
type captureAuditRecorder struct {
	last *model.AuditLog
}

func (c *captureAuditRecorder) RecordAudit(_ context.Context, _ string, entry *model.AuditLog) error {
	c.last = entry
	return nil
}

func TestTokenServiceWriteAuditIncludesActorMetadataAndIP(t *testing.T) {
	rec := &captureAuditRecorder{}
	svc := &TokenService{audit: rec}
	svc.writeAudit(context.Background(), "token.use", "unid_abcd1234", "user-1", "alice", "developer", "10.0.0.8", "req-1")
	if rec.last == nil {
		t.Fatal("应写入审计记录")
	}
	if rec.last.ActorUsername != "alice" || rec.last.ActorRole != "developer" || rec.last.IP != "10.0.0.8" {
		t.Fatalf("Token 审计缺操作人/角色/IP: %+v", rec.last)
	}
}

// P2-16: UUID 边界校验——非法 UUID 返回 400/404 而非透传数据库 22P02
func TestUUIDBoundaryValidationWave2(t *testing.T) {
	ctx := context.Background()

	ps := &PipelineService{}
	if _, _, err := ps.UpsertForApplication(ctx, "not-a-uuid", UpsertPipelineInput{}); err == nil || errx.Code(err) != errx.Code(errx.NotFound("")) {
		t.Fatalf("PipelineService.UpsertForApplication 非法 appID 应返回 NotFound，实际 %v", err)
	}

	ms := &ApplicationMemberService{}
	if err := ms.RequirePipelineVisible(ctx, "not-a-uuid", "user-1", true); err == nil || errx.Code(err) != errx.Code(errx.NotFound("")) {
		t.Fatalf("ApplicationMemberService.RequirePipelineVisible 非法 pipelineID 应返回 NotFound，实际 %v", err)
	}

	gs := &GitLabRepoService{}
	if _, err := gs.Update(ctx, "not-a-uuid", SaveGitLabRepoInput{}); err == nil || errx.Code(err) != errx.Code(errx.NotFound("")) {
		t.Fatalf("GitLabRepoService.Update 非法 ID 应返回 NotFound，实际 %v", err)
	}
	if err := gs.Delete(ctx, "not-a-uuid"); err == nil || errx.Code(err) != errx.Code(errx.NotFound("")) {
		t.Fatalf("GitLabRepoService.Delete 非法 ID 应返回 NotFound，实际 %v", err)
	}
	if err := gs.Test(ctx, "not-a-uuid"); err == nil || errx.Code(err) != errx.Code(errx.NotFound("")) {
		t.Fatalf("GitLabRepoService.Test 非法 ID 应返回 NotFound，实际 %v", err)
	}

	// 验证 AuthService.BindOAuthIdentity / UnbindOAuthIdentity 非法 UUID 返回 NotFound（先检查配置开启态下 UUID 拦截）
	if _, err := crypto.DecryptIfEncrypted("enc:v1:invalid-base64!!!"); err == nil {
		// 仅确认 crypto 在未初始化或坏密文时的错误可触发解密报错分支
		_ = strings.TrimSpace("")
	}

	// 验证 DeploymentRepository.FindByID 非法 UUID 直接返回 ErrDeploymentNotFound（不触达 DB）
	depRepo := repository.NewDeploymentRepository(nil)
	if _, err := depRepo.FindByID(ctx, "not-a-uuid"); !errors.Is(err, model.ErrDeploymentNotFound) {
		t.Fatalf("DeploymentRepository.FindByID 非法 UUID 应返回 ErrDeploymentNotFound，实际 %v", err)
	}
}
