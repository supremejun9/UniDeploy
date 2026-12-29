package native

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
)

// locatorSeparator 构建资源引用（run.ExternalRef / 节点 ExternalRef）中环境段的分隔符：
// K8s 资源名（RFC 1123）与 UUID 都不含该组合，历史纯 Job 名（无分隔符）即默认集群
const locatorSeparator = "/"

// Locator 组合构建集群环境 ID 与 Job 名；envID 为空返回纯 Job 名（默认集群形态）
func Locator(envID, jobName string) string {
	if strings.TrimSpace(envID) == "" {
		return jobName
	}
	return envID + locatorSeparator + jobName
}

// SplitLocator 解析资源引用，返回构建集群环境 ID 与纯 Job 名
func SplitLocator(locator string) (envID, jobName string) {
	if i := strings.Index(locator, locatorSeparator); i >= 0 {
		return locator[:i], locator[i+1:]
	}
	return "", locator
}

// EnvSource 构建集群环境凭证来源（repository.EnvironmentRepository 满足该接口）。
// 返回的 Environment.K8sKubeconfig 已由模型钩子解密为明文
type EnvSource interface {
	FindByID(ctx context.Context, id string) (*model.Environment, error)
}

// Resolver 按环境解析构建集群客户端：
// 允许所有环境（含 gitops 生产/UAT K8s 环境与 host 主机环境）配置 build_env_id 借用指定构建集群
// （如统一在测试 K8s 集群运行构建 Job Pod，实现生产集群 0 特权构建 Pod）。
// 无环境绑定的存量流水线回退默认客户端（BUILDER_KUBECONFIG / in-cluster）。
type Resolver struct {
	def               *Client
	envs              EnvSource
	defaultMode       string
	defaultDaemonAddr string
	mu                sync.Mutex
	clients           map[string]cachedClient
}

type cachedClient struct {
	fingerprint [sha256.Size]byte
	client      *Client
}

// NewResolver 创建解析器；def 为默认集群客户端（BUILDER_KUBECONFIG/in-cluster），
// envs 为 nil 时仅支持默认集群（等价于直接使用 def）
func NewResolver(def *Client, envs EnvSource) *Resolver {
	return &Resolver{def: def, envs: envs, clients: make(map[string]cachedClient)}
}

// SetDefaultBuildkitOptions 注入平台级默认 BuildKit 执行模式与守护池地址（BUILDKIT_MODE / BUILDKIT_DAEMON_ADDR）；
// 当环境未绑定或环境自身保持默认 job 模式且未配置独立 daemon 地址时自动回退平台级配置。
func (r *Resolver) SetDefaultBuildkitOptions(mode, daemonAddr string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.defaultMode = strings.ToLower(strings.TrimSpace(mode))
	r.defaultDaemonAddr = strings.TrimSpace(daemonAddr)
	r.mu.Unlock()
}

func (r *Resolver) fallbackBuildkitOptions(envMode, envDaemonAddr string) (string, string) {
	if r == nil {
		return envMode, envDaemonAddr
	}
	r.mu.Lock()
	defMode := r.defaultMode
	defAddr := r.defaultDaemonAddr
	r.mu.Unlock()

	envMode = strings.TrimSpace(envMode)
	envDaemonAddr = strings.TrimSpace(envDaemonAddr)
	if (envMode == "" || strings.EqualFold(envMode, BuildkitModeJob)) && envDaemonAddr == "" {
		if defMode != "" || defAddr != "" {
			if defMode != "" {
				return defMode, defAddr
			}
			return envMode, defAddr
		}
	}
	if strings.EqualFold(envMode, BuildkitModeDaemon) && envDaemonAddr == "" && defAddr != "" {
		return envMode, defAddr
	}
	return envMode, envDaemonAddr
}

// Default 默认集群客户端（无环境绑定的存量行为）
func (r *Resolver) Default() *Client { return r.def }

// ClientForEnvID 返回指定环境对应的构建集群客户端；envID 为空即默认集群。
// 若环境（无论 gitops 还是 host）配置了 BuildEnvID，透明路由到该指定构建集群执行；
// 每次读取环境记录，kubeconfig 指纹未变时复用缓存客户端，轮换后即时重建。
func (r *Resolver) ClientForEnvID(ctx context.Context, envID string) (*Client, error) {
	return r.clientForEnvID(ctx, envID, nil)
}

func (r *Resolver) clientForEnvID(ctx context.Context, envID string, visited map[string]bool) (*Client, error) {
	envID = strings.TrimSpace(envID)
	if envID == "" {
		return r.def, nil
	}
	if r.envs == nil {
		return nil, fmt.Errorf("构建集群按环境解析未启用（缺少环境凭证来源）")
	}
	env, err := r.envs.FindByID(ctx, envID)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("查询构建集群环境凭证已取消或超时（environment_id=%s）: %w", envID, err)
		}
		r.forget(envID)
		return nil, fmt.Errorf("构建集群环境凭证不存在或已删除（environment_id=%s）", envID)
	}
	if env == nil {
		r.forget(envID)
		return nil, fmt.Errorf("构建集群环境凭证不存在或已删除（environment_id=%s）", envID)
	}

	// 全环境支持借用指定构建集群（build_env_id）：
	// 无论 Host 环境还是生产/UAT GitOps K8s 环境，配置了非自身的 BuildEnvID 均透明转发到目标构建集群
	if env.BuildEnvID != nil && strings.TrimSpace(*env.BuildEnvID) != "" {
		targetID := strings.TrimSpace(*env.BuildEnvID)
		if targetID == envID {
			if env.IsHost() {
				return r.def, nil
			}
		} else {
			if visited == nil {
				visited = map[string]bool{envID: true}
			} else if visited[targetID] {
				return nil, fmt.Errorf("环境 %s 的构建集群引用存在循环依赖（build_env_id=%s）", env.Name, targetID)
			} else {
				visited[envID] = true
			}
			buildEnv, berr := r.envs.FindByID(ctx, targetID)
			if berr != nil && (errors.Is(berr, context.Canceled) || errors.Is(berr, context.DeadlineExceeded)) {
				return nil, fmt.Errorf("查询目标构建集群环境凭证已取消或超时（build_env_id=%s）: %w", targetID, berr)
			}
			if berr != nil || buildEnv == nil || buildEnv.IsHost() {
				return nil, fmt.Errorf("环境 %s 指定的构建集群环境不可用（build_env_id=%s）", env.Name, targetID)
			}
			return r.clientForEnvID(ctx, targetID, visited)
		}
	}

	// 未配置 build_env_id 的 Host 环境本身无 K8s 集群，回退到平台默认构建集群客户端
	if env.IsHost() {
		return r.def, nil
	}
	if strings.TrimSpace(env.K8sKubeconfig) == "" {
		r.forget(envID)
		return nil, fmt.Errorf("环境 %s 未配置 K8s kubeconfig，无法作为构建集群", env.Name)
	}
	fp := sha256.Sum256([]byte(env.K8sKubeconfig))
	r.mu.Lock()
	defer r.mu.Unlock()
	if cached, ok := r.clients[envID]; ok && cached.fingerprint == fp {
		return cached.client, nil
	}
	cs, err := clientsetFromKubeconfig([]byte(env.K8sKubeconfig))
	if err != nil {
		delete(r.clients, envID)
		return nil, fmt.Errorf("环境 %s 的 kubeconfig 无法构造构建集群客户端: %w", env.Name, err)
	}
	c := NewClientWithClientset(r.def.Namespace(), cs)
	r.clients[envID] = cachedClient{fingerprint: fp, client: c}
	return c, nil
}

func (r *Resolver) forget(envID string) {
	r.mu.Lock()
	delete(r.clients, envID)
	r.mu.Unlock()
}

// Client 按资源引用（ExternalRef）解析客户端与纯 Job 名。
// 无前缀的历史引用落默认集群——其 Job 当年也确实在默认集群，语义自洽
func (r *Resolver) Client(ctx context.Context, locator string) (*Client, string, error) {
	envID, jobName := SplitLocator(locator)
	c, err := r.ClientForEnvID(ctx, envID)
	if err != nil {
		return nil, jobName, err
	}
	return c, jobName, nil
}

// ResolveBuildkitOptions 按环境（遵循 build_env_id 转发链）解析构建集群的 BuildKit 执行模式与常驻守护池地址。
// 当环境未绑定、未配置或保持默认 job 模式且无独立 daemon 地址时，回退平台级默认配置。
func (r *Resolver) ResolveBuildkitOptions(ctx context.Context, envID string) (mode, daemonAddr string) {
	if r == nil {
		return "", ""
	}
	cur := strings.TrimSpace(envID)
	if cur == "" || r.envs == nil {
		return r.fallbackBuildkitOptions("", "")
	}
	visited := make(map[string]bool)
	for cur != "" && !visited[cur] {
		visited[cur] = true
		env, err := r.envs.FindByID(ctx, cur)
		if err != nil || env == nil {
			return r.fallbackBuildkitOptions("", "")
		}
		if env.BuildEnvID != nil {
			next := strings.TrimSpace(*env.BuildEnvID)
			if next != "" && next != cur {
				cur = next
				continue
			}
		}
		return r.fallbackBuildkitOptions(env.BuildkitMode, env.BuildkitDaemonAddr)
	}
	return r.fallbackBuildkitOptions("", "")
}

func clientsetFromKubeconfig(kubeconfig []byte) (kubernetes.Interface, error) {
	clean, err := k8s.SanitizeKubeconfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	config, err := clientcmd.RESTConfigFromKubeConfig(clean)
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(config)
}
