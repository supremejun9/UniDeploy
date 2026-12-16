package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

var envNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// probeHealthTimeout 单环境周期探活超时：K8s Discovery（5s×最多 3 次重试）与
// ArgoCD（15s HTTP 超时）串行执行，取两者最坏路径之和留余量，
// 避免单个环境网络挂死拖住整轮探活
const probeHealthTimeout = 45 * time.Second

// probeConcurrency 周期探活并发度（E5 发现 35）：串行探测时不可达环境耗满
// 单环境超时，30 环境一轮 15 min+ 远超 5 min 单轮预算，10 min 内只能探到
// 7 个、其余环境健康状态长期陈旧。有界并发后最坏 4 波 × 45 s ≈ 3 min，
// 整轮在预算内完成
const probeConcurrency = 8

type EnvironmentService struct {
	envs    *repository.EnvironmentRepository
	deploys *repository.DeploymentRepository
	apps    *repository.ApplicationRepository
	users   *repository.UserRepository
	// countsCache 环境列表 counts 装配缓存（List 专用，60s TTL）：环境列表页
	// 高频刷新时避免每次执行两个批量计数 SQL。查询失败不上抛缓存
	// （put 仅在计数成功后调用）
	countsCache *simpleTTLCache[*model.EnvironmentCounts]
}

func NewEnvironmentService(envs *repository.EnvironmentRepository, deploys *repository.DeploymentRepository, apps *repository.ApplicationRepository, users *repository.UserRepository) *EnvironmentService {
	return &EnvironmentService{envs: envs, deploys: deploys, apps: apps, users: users, countsCache: newSimpleTTLCache[*model.EnvironmentCounts](60*time.Second, 512)}
}

type CreateEnvironmentInput struct {
	Name             string
	K8sClusterURL    string
	KubeconfigB64    string
	ArgoCDURL        string
	ArgoCDToken      string
	RegistryURL      string
	IsActive         bool
	RequireApproval  bool
	DefaultApprovers []string
	// ApprovalStepsConfig 多级审批链配置（R22，可空）：非空时覆盖单级 default_approvers
	ApprovalStepsConfig model.ApprovalStepConfigList
	// 回滚审批开关：默认 false（免审批回滚）
	RollbackRequireApproval bool
	// 生产环境标记：未显式传入时按非生产处理（不再按名称含 prod 推断，
	// 存量行已由迁移 0015 回填；旧脚本依赖推断的行为变更记 Warn 提示）
	IsProduction *bool
}

type UpdateEnvironmentInput struct {
	Name                    *string
	K8sClusterURL           *string
	KubeconfigB64           *string
	ArgoCDURL               *string
	ArgoCDToken             *string
	RegistryURL             *string
	IsActive                *bool
	RequireApproval         *bool
	DefaultApprovers        *[]string
	ApprovalStepsConfig     *model.ApprovalStepConfigList
	RollbackRequireApproval *bool
	IsProduction            *bool
}

type ConnectionComponentResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	Version string `json:"version,omitempty"`
}

type ConnectionTestResult struct {
	K8s    ConnectionComponentResult `json:"k8s"`
	ArgoCD ConnectionComponentResult `json:"argocd"`
}

func (s *EnvironmentService) Create(ctx context.Context, in CreateEnvironmentInput) (*model.Environment, error) {
	if !crypto.Enabled() {
		return nil, errx.ServiceUnavailable("未配置 SECRET_ENCRYPT_KEY，无法保存环境密钥")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, errx.Validation("环境名称不能为空")
	}
	if !envNamePattern.MatchString(name) {
		return nil, errx.Validation("环境名称仅支持小写字母、数字与中划线（如 dev/test/staging/prod）")
	}
	if err := validateURL("K8s 集群地址", in.K8sClusterURL); err != nil {
		return nil, err
	}
	if err := validateURL("ArgoCD 地址", in.ArgoCDURL); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.RegistryURL) == "" {
		return nil, errx.Validation("镜像仓库地址不能为空")
	}
	if strings.TrimSpace(in.ArgoCDToken) == "" {
		return nil, errx.Validation("ArgoCD Token 不能为空")
	}
	kubeconfig, err := decodeKubeconfig(in.KubeconfigB64)
	if err != nil {
		return nil, err
	}
	exists, err := s.envs.ExistsByName(ctx, name, "")
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, errx.Conflict("环境名称已存在: " + name)
	}
	// 生产标记仅认显式字段（E-14）：名称含 prod 不再推断，避免与命名的
	// 松耦合导致门禁误判；名称疑似生产但未显式标记时记 Warn，提示旧脚本迁移
	isProduction := in.IsProduction != nil && *in.IsProduction
	if in.IsProduction == nil && strings.Contains(strings.ToLower(name), "prod") {
		logger.L.Warn("环境名含 prod 但未显式标记 is_production，按非生产创建",
			zap.String("environment", name))
	}
	env := &model.Environment{
		Name:                    name,
		K8sClusterURL:           strings.TrimSpace(in.K8sClusterURL),
		K8sKubeconfig:           kubeconfig,
		ArgoCDURL:               strings.TrimSpace(in.ArgoCDURL),
		ArgoCDToken:             strings.TrimSpace(in.ArgoCDToken),
		RegistryURL:             strings.TrimSpace(in.RegistryURL),
		IsActive:                in.IsActive,
		RequireApproval:         in.RequireApproval,
		DefaultApprovers:        cleanApprovers(in.DefaultApprovers),
		ApprovalStepsConfig:     in.ApprovalStepsConfig,
		RollbackRequireApproval: in.RollbackRequireApproval,
		IsProduction:            isProduction,
	}
	if err := in.ApprovalStepsConfig.Validate(); err != nil {
		return nil, errx.Validation("审批链配置不合法: " + err.Error())
	}
	if err := s.validateApprovers(ctx, env); err != nil {
		return nil, err
	}
	if err := s.envs.Create(ctx, env); err != nil {
		return nil, err
	}
	return env, nil
}

// List 环境列表：查询后批量装配关联统计（仅 service 层 List；probe/dashboard 走
// repository 层不受影响）。counts 为可选增量字段，装配失败不影响列表返回语义时仍上抛。
// counts 走 60s 进程级缓存：命中直接用，仅对 miss 子集回源两个批量计数
func (s *EnvironmentService) List(ctx context.Context, filter repository.EnvironmentListFilter) ([]model.Environment, error) {
	envs, err := s.envs.List(ctx, filter)
	if err != nil {
		return nil, err
	}
	if len(envs) == 0 {
		return envs, nil
	}
	// hit/miss 分流：命中缓存直接装配，miss 集合保持批量查询
	miss := make([]string, 0, len(envs))
	for i := range envs {
		if cached, ok := s.countsCache.get(envs[i].ID); ok {
			envs[i].Counts = cached
		} else {
			miss = append(miss, envs[i].ID)
		}
	}
	if len(miss) == 0 {
		return envs, nil
	}
	deployStats, err := s.deploys.CountStatsByEnvironmentIDs(ctx, miss)
	if err != nil {
		return nil, err
	}
	takeoverCounts, err := s.apps.CountRegisteredTakeoverByEnvironmentIDs(ctx, miss)
	if err != nil {
		return nil, err
	}
	for i := range envs {
		if envs[i].Counts != nil {
			continue // 已从缓存装配
		}
		st := deployStats[envs[i].ID]
		envs[i].Counts = &model.EnvironmentCounts{
			Applications:        st.Applications,
			Deployments:         st.Total,
			ActiveDeployments:   st.Active,
			RegisteredTakeovers: takeoverCounts[envs[i].ID],
		}
		s.countsCache.put(envs[i].ID, envs[i].Counts)
	}
	return envs, nil
}

func (s *EnvironmentService) Update(ctx context.Context, id string, in UpdateEnvironmentInput) (*model.Environment, error) {
	env, err := s.envs.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("环境不存在")
		}
		return nil, err
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return nil, errx.Validation("环境名称不能为空")
		}
		if !envNamePattern.MatchString(name) {
			return nil, errx.Validation("环境名称仅支持小写字母、数字与中划线")
		}
		if name != env.Name {
			exists, err := s.envs.ExistsByName(ctx, name, id)
			if err != nil {
				return nil, err
			}
			if exists {
				return nil, errx.Conflict("环境名称已存在: " + name)
			}
		}
		env.Name = name
	}
	if in.K8sClusterURL != nil {
		if err := validateURL("K8s 集群地址", *in.K8sClusterURL); err != nil {
			return nil, err
		}
		env.K8sClusterURL = strings.TrimSpace(*in.K8sClusterURL)
	}
	// 敏感字段：留空（或不传）则保持原值不变，非空则重新加密存储
	if in.KubeconfigB64 != nil && strings.TrimSpace(*in.KubeconfigB64) != "" {
		kubeconfig, err := decodeKubeconfig(*in.KubeconfigB64)
		if err != nil {
			return nil, err
		}
		env.K8sKubeconfig = kubeconfig
	}
	if in.ArgoCDURL != nil {
		if err := validateURL("ArgoCD 地址", *in.ArgoCDURL); err != nil {
			return nil, err
		}
		env.ArgoCDURL = strings.TrimSpace(*in.ArgoCDURL)
	}
	if in.ArgoCDToken != nil && strings.TrimSpace(*in.ArgoCDToken) != "" {
		env.ArgoCDToken = strings.TrimSpace(*in.ArgoCDToken)
	}
	if in.RegistryURL != nil {
		if strings.TrimSpace(*in.RegistryURL) == "" {
			return nil, errx.Validation("镜像仓库地址不能为空")
		}
		env.RegistryURL = strings.TrimSpace(*in.RegistryURL)
	}
	if in.IsActive != nil {
		env.IsActive = *in.IsActive
	}
	if in.RequireApproval != nil {
		env.RequireApproval = *in.RequireApproval
	}
	if in.DefaultApprovers != nil {
		env.DefaultApprovers = cleanApprovers(*in.DefaultApprovers)
	}
	if in.ApprovalStepsConfig != nil {
		if err := in.ApprovalStepsConfig.Validate(); err != nil {
			return nil, errx.Validation("审批链配置不合法: " + err.Error())
		}
		env.ApprovalStepsConfig = *in.ApprovalStepsConfig
	}
	if in.RollbackRequireApproval != nil {
		env.RollbackRequireApproval = *in.RollbackRequireApproval
	}
	if in.IsProduction != nil {
		env.IsProduction = *in.IsProduction
	}
	if err := s.validateApprovers(ctx, env); err != nil {
		return nil, err
	}
	if err := s.envs.Update(ctx, env); err != nil {
		return nil, err
	}
	return env, nil
}

// validateApprovers 部署审批或回滚审批任一开启都必须有审批人，
// 否则回滚审批要到故障回滚时才报错。审批单按 username 匹配审批人
// （审批链步骤才用 user_id），default_approvers 存入用户 ID 会让审批
// 永远无法通过，保存时即拒绝
func (s *EnvironmentService) validateApprovers(ctx context.Context, env *model.Environment) error {
	if (env.RequireApproval || env.RollbackRequireApproval) &&
		len(env.DefaultApprovers) == 0 && len(env.ApprovalStepsConfig) == 0 {
		return errx.Validation("开启部署审批或回滚审批后必须配置默认审批人（default_approvers）或审批链（approval_steps_config）")
	}
	invalid := make([]string, 0, len(env.DefaultApprovers))
	for _, name := range env.DefaultApprovers {
		if model.IsValidRole(name) {
			continue
		}
		if _, err := s.users.FindByUsername(ctx, name); err != nil {
			invalid = append(invalid, name)
		}
	}
	if len(invalid) > 0 {
		return errx.Validation("审批人必须是存在的用户名或内置角色（admin/developer/ops），未识别: " + strings.Join(invalid, "、"))
	}
	// 审批链步骤同样校验（R22）：Roles 比对 actor.Role、UserIDs 按用户名比对
	// （前端即按用户名采集），拼错的用户名会让该步骤永远无法通过、部署只能
	// 等审批超时——保存时即拒绝
	for _, step := range env.ApprovalStepsConfig {
		invalidRoles := make([]string, 0, len(step.Roles))
		for _, role := range step.Roles {
			if !model.IsValidRole(role) {
				invalidRoles = append(invalidRoles, role)
			}
		}
		if len(invalidRoles) > 0 {
			return errx.Validation(fmt.Sprintf("第 %d 步的角色必须是内置角色（admin/developer/ops），未识别: %s", step.Order, strings.Join(invalidRoles, "、")))
		}
		invalidUsers := make([]string, 0, len(step.UserIDs))
		for _, name := range step.UserIDs {
			if _, err := s.users.FindByUsername(ctx, name); err != nil {
				invalidUsers = append(invalidUsers, name)
			}
		}
		if len(invalidUsers) > 0 {
			return errx.Validation(fmt.Sprintf("第 %d 步的指名审批人必须是存在的用户名，未识别: %s", step.Order, strings.Join(invalidUsers, "、")))
		}
	}
	return nil
}

// cleanApprovers 去除空白项并去重
func cleanApprovers(approvers []string) model.StringList {
	seen := make(map[string]struct{}, len(approvers))
	out := make(model.StringList, 0, len(approvers))
	for _, name := range approvers {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

func (s *EnvironmentService) Delete(ctx context.Context, id string) error {
	if _, err := s.envs.FindByID(ctx, id); err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return errx.NotFound("环境不存在")
		}
		return err
	}
	// 环境删除前置校验：在途部署未收敛时静默删环境会让部署执行悬空
	if n, err := s.deploys.CountActiveByEnvironment(ctx, id); err != nil {
		return err
	} else if n > 0 {
		return errx.Conflict(fmt.Sprintf("环境存在 %d 条在途部署（待审批/执行中），请先取消或等待完成后再删除", n))
	}
	// registered 接管绑定表示环境仍被 GitOps 通道管理，删除会破坏接管回滚链
	if bound, err := s.apps.FindRegisteredTakeoverByEnvironment(ctx, id); err != nil {
		return err
	} else if len(bound) > 0 {
		names := make([]string, 0, len(bound))
		for _, a := range bound {
			names = append(names, a.Name)
		}
		if len(names) > 5 {
			names = append(names[:5], "…")
		}
		return errx.Conflict(fmt.Sprintf("环境存在 %d 个 registered 接管应用（%s），请先整批回滚后再删除", len(bound), strings.Join(names, "、")))
	}
	// GitOps 绑定（含毕业后接管应用与普通 GitOps 应用）同样依赖该环境的 ArgoCD/集群，
	// 删环境会让发布与回滚悬空
	if gitopsBound, err := s.apps.FindGitOpsByEnvironment(ctx, id); err != nil {
		return err
	} else if len(gitopsBound) > 0 {
		names := make([]string, 0, len(gitopsBound))
		for _, a := range gitopsBound {
			names = append(names, a.Name)
		}
		if len(names) > 5 {
			names = append(names[:5], "…")
		}
		return errx.Conflict(fmt.Sprintf("环境存在 %d 个 GitOps 绑定应用（%s），请先删除或迁移这些应用后再删除", len(gitopsBound), strings.Join(names, "、")))
	}
	if err := s.envs.Delete(ctx, id); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errx.NotFound("环境不存在")
		}
		return err
	}
	return nil
}

func (s *EnvironmentService) TestConnection(ctx context.Context, id string) (*ConnectionTestResult, error) {
	env, err := s.envs.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("环境不存在")
		}
		return nil, err
	}
	result, status := s.probeEnvironment(ctx, env)
	// 持久化连通结果，仪表盘与环境列表复用（集群健康以 K8s 连通性为准）
	now := time.Now()
	if err := s.envs.UpdateConnectionStatus(ctx, env.ID, status, &now); err != nil {
		return result, err
	}
	return result, nil
}

// probeEnvironment 对单个环境执行连通性探测（K8s Discovery + ArgoCD /api/v1/version），
// 手动 test-connection 与后台周期探活共用同一逻辑，保证两者判定口径一致
func (s *EnvironmentService) probeEnvironment(ctx context.Context, env *model.Environment) (*ConnectionTestResult, string) {
	result := &ConnectionTestResult{}
	if version, err := k8s.CheckConnectivity(ctx, []byte(env.K8sKubeconfig)); err != nil {
		result.K8s = ConnectionComponentResult{OK: false, Message: err.Error()}
	} else {
		result.K8s = ConnectionComponentResult{OK: true, Message: "连接成功", Version: version}
	}
	client := argocd.NewClient(env.ArgoCDURL, env.ArgoCDToken)
	if info, err := client.GetVersion(ctx); err != nil {
		result.ArgoCD = ConnectionComponentResult{OK: false, Message: err.Error()}
	} else {
		result.ArgoCD = ConnectionComponentResult{OK: true, Message: "连接成功", Version: info.Version}
	}
	// 双组件都通才算 healthy：ArgoCD 挂了部署链路不可用，只看 K8s 会假绿
	status := "unhealthy"
	if result.K8s.OK && result.ArgoCD.OK {
		status = "healthy"
	}
	return result, status
}

// ProbeAllEnvironments 后台周期探活：对全部环境（含停用，仪表盘健康卡片同样展示停用环境）
// 以 probeConcurrency 有界并发探测并落库 last_connection_status / last_connection_at。
// 单环境失败只记日志不中断其余环境；成功不记日志——每 5 分钟一轮的成功日志只会淹没真正的告警
func (s *EnvironmentService) ProbeAllEnvironments(ctx context.Context) (probed int, err error) {
	envs, err := s.envs.List(ctx, repository.EnvironmentListFilter{})
	if err != nil {
		return 0, err
	}
	var (
		done atomic.Int64
		wg   sync.WaitGroup
		sem  = make(chan struct{}, probeConcurrency)
	)
	for i := range envs {
		env := &envs[i]
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return int(done.Load()), ctx.Err()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			probeCtx, cancel := context.WithTimeout(ctx, probeHealthTimeout)
			defer cancel()
			result, status := s.probeEnvironment(probeCtx, env)
			now := time.Now()
			if updateErr := s.envs.UpdateConnectionStatus(probeCtx, env.ID, status, &now); updateErr != nil {
				logger.L.Error("环境探活结果写入失败",
					zap.String("environment", env.Name), zap.Error(updateErr))
			}
			done.Add(1)
			if status != "healthy" {
				logger.L.Warn("环境探活失败",
					zap.String("environment", env.Name),
					zap.Bool("k8s_ok", result.K8s.OK),
					zap.String("k8s_error", result.K8s.Message),
					zap.Bool("argocd_ok", result.ArgoCD.OK),
					zap.String("argocd_error", result.ArgoCD.Message),
				)
			}
		}()
	}
	wg.Wait()
	return int(done.Load()), nil
}

func validateURL(label string, value string) error {
	v := strings.TrimSpace(value)
	if v == "" {
		return errx.Validation(label + "不能为空")
	}
	if !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
		return errx.Validation(label + "必须以 http:// 或 https:// 开头")
	}
	return nil
}

func decodeKubeconfig(input string) (string, error) {
	cleaned := strings.TrimSpace(input)
	if cleaned == "" {
		return "", errx.Validation("kubeconfig 不能为空")
	}
	var candidate string
	if strings.Contains(cleaned, "apiVersion:") {
		candidate = cleaned
	} else {
		compact := strings.NewReplacer("\n", "", "\r", "", " ", "", "\t", "").Replace(cleaned)
		if data, err := base64.StdEncoding.DecodeString(compact); err == nil {
			candidate = string(data)
		} else if data, err := base64.RawStdEncoding.DecodeString(compact); err == nil {
			candidate = string(data)
		} else {
			return "", errx.Validation("kubeconfig 必须为合法的 base64 内容（或直接粘贴 kubeconfig YAML）")
		}
	}
	// 入库即清洗（P0 安全封堵）：剥离 exec/tokenFile/证书文件路径等本地执行面，
	// 仅保留内联凭证；使用侧 k8s.RESTConfigFromCleanKubeconfig 再兜底一次
	sanitized, err := k8s.SanitizeKubeconfig([]byte(candidate))
	if err != nil {
		return "", errx.Validation("kubeconfig 无法解析: " + err.Error())
	}
	return string(sanitized), nil
}
