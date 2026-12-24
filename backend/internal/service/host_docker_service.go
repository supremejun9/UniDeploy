package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/sshclient"
	"github.com/unideploy/unideploy/pkg/errx"
)

var dockerContainerNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// HostDockerContainer 目标主机上单个 Docker 容器的实时状态
type HostDockerContainer struct {
	HostID      string `json:"host_id"`
	HostName    string `json:"host_name"`
	HostAddr    string `json:"host_addr"`
	ContainerID string `json:"container_id"`
	Name        string `json:"name"`
	Image       string `json:"image"`
	State       string `json:"state"` // running | exited | restarting | created | paused
	Status      string `json:"status"`
	Ports       string `json:"ports"`
	CreatedAt   string `json:"created_at"`
	CPUPercent  string `json:"cpu_percent,omitempty"`
	MemUsage    string `json:"mem_usage,omitempty"`
	MemPercent  string `json:"mem_percent,omitempty"`
}

// HostDockerHostError 单台主机查询失败时的非阻塞提示（不阻断其他正常主机）
type HostDockerHostError struct {
	HostID   string `json:"host_id"`
	HostName string `json:"host_name"`
	HostAddr string `json:"host_addr"`
	Error    string `json:"error"`
}

// HostDockerListResult Docker 容器列表实时查询结果
type HostDockerListResult struct {
	EnvironmentID string                `json:"environment_id"`
	FilterPrefix  string                `json:"filter_prefix"`
	Containers    []HostDockerContainer `json:"containers"`
	HostErrors    []HostDockerHostError `json:"host_errors,omitempty"`
}

type HostDockerService struct {
	apps           *repository.ApplicationRepository
	envs           *repository.EnvironmentRepository
	hosts          *repository.DeployHostRepository
	pipelines      *repository.PipelineRepository
	prodOpsEnabled bool
	// execFn 仅用于单元测试替换 sshclient.Exec；生产代码为 nil 时默认调用 sshclient.Exec
	execFn func(ctx context.Context, cfg sshclient.Config, command string, stdin io.Reader, onLine func(string)) error
}

func NewHostDockerService(
	apps *repository.ApplicationRepository,
	envs *repository.EnvironmentRepository,
	hosts *repository.DeployHostRepository,
	pipelines *repository.PipelineRepository,
) *HostDockerService {
	return &HostDockerService{
		apps:      apps,
		envs:      envs,
		hosts:     hosts,
		pipelines: pipelines,
	}
}

// SetProdOperationsEnabled 对齐 K8s Pod 的 POD_PROD_OPERATIONS_ENABLED 全局门禁
func (s *HostDockerService) SetProdOperationsEnabled(enabled bool) {
	s.prodOpsEnabled = enabled
}

func (s *HostDockerService) runSSH(ctx context.Context, cfg sshclient.Config, command string, onLine func(string)) error {
	if s.execFn != nil {
		return s.execFn(ctx, cfg, command, nil, onLine)
	}
	return sshclient.Exec(ctx, cfg, command, nil, onLine)
}

func (s *HostDockerService) resolveAppAndHostEnv(ctx context.Context, appID, envID string) (*model.Application, *model.Environment, error) {
	if _, err := uuid.Parse(appID); err != nil {
		return nil, nil, errx.NotFound("应用不存在")
	}
	if _, err := uuid.Parse(envID); err != nil {
		return nil, nil, errx.Validation("请选择有效的 Docker 主机环境")
	}
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, nil, errx.NotFound("应用不存在")
		}
		return nil, nil, err
	}
	env, err := s.envs.FindByID(ctx, envID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, nil, errx.NotFound("环境不存在")
		}
		return nil, nil, err
	}
	if !env.IsHost() {
		return nil, nil, errx.Validation("仅 Docker 主机环境支持查询主机容器")
	}
	return app, env, nil
}

// resolveTargetsAndFilter 从该 (app, env) 流水线的 ssh_deploy 节点解析目标主机与容器过滤名；
// 若尚未编排 ssh_deploy 或未选主机，回退到该主机环境 host_tags 匹配的全部主机，过滤名回退 app.Name
func (s *HostDockerService) resolveTargetsAndFilter(
	ctx context.Context,
	app *model.Application,
	env *model.Environment,
) ([]model.DeployHost, string, error) {
	filterName := app.Name
	var pinnedHostIDs []string

	if s.pipelines != nil {
		if p, err := s.pipelines.FindByApplicationAndEnv(ctx, app.ID, env.ID); err == nil && p != nil {
			if nodes, nerr := s.pipelines.FindNodesByPipeline(ctx, p.ID); nerr == nil {
				for _, n := range nodes {
					if n.NodeType != model.NodeTypeSSHDeploy {
						continue
					}
					if cn, ok := n.Config["container_name"].(string); ok && strings.TrimSpace(cn) != "" && !strings.Contains(cn, "${") {
						filterName = strings.TrimSpace(cn)
					} else if pn, ok := n.Config["project_name"].(string); ok && strings.TrimSpace(pn) != "" && !strings.Contains(pn, "${") {
						filterName = strings.TrimSpace(pn)
					}
					pinnedHostIDs = extractStringListFromConfig(n.Config, "host_ids")
					break
				}
			}
		}
	}

	allHosts, err := s.hosts.List(ctx)
	if err != nil {
		return nil, filterName, err
	}
	envHosts := make([]model.DeployHost, 0, len(allHosts))
	byID := make(map[string]model.DeployHost, len(allHosts))
	for _, h := range allHosts {
		if h.MatchesEnvTags(env.HostTags) {
			envHosts = append(envHosts, h)
			byID[h.ID] = h
		}
	}
	if len(pinnedHostIDs) > 0 {
		selected := make([]model.DeployHost, 0, len(pinnedHostIDs))
		for _, id := range pinnedHostIDs {
			if h, ok := byID[id]; ok {
				selected = append(selected, h)
			}
		}
		if len(selected) > 0 {
			return selected, filterName, nil
		}
	}
	return envHosts, filterName, nil
}

func extractStringListFromConfig(cfg model.JSONMap, key string) []string {
	return extractConfigStringList(cfg, key)
}

// ListContainers 并发 SSH 查询目标主机上与该应用相关的 Docker 容器实时状态
func (s *HostDockerService) ListContainers(ctx context.Context, appID, envID string) (*HostDockerListResult, error) {
	app, env, err := s.resolveAppAndHostEnv(ctx, appID, envID)
	if err != nil {
		return nil, err
	}
	targets, filterPrefix, err := s.resolveTargetsAndFilter(ctx, app, env)
	if err != nil {
		return nil, err
	}
	res := &HostDockerListResult{
		EnvironmentID: env.ID,
		FilterPrefix:  filterPrefix,
		Containers:    []HostDockerContainer{},
	}
	if len(targets) == 0 {
		return res, nil
	}

	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, 6)
	)
	const statsSentinel = "---UNIDEPLOY_DOCKER_STATS---"
	cmd := fmt.Sprintf(
		`docker ps -a --filter %s --format '{{.ID}}\t{{.Names}}\t{{.Image}}\t{{.State}}\t{{.Status}}\t{{.Ports}}\t{{.CreatedAt}}\t{{.Label "unideploy.app_id"}}' && echo %s && (docker stats --no-stream --format '{{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.MemPerc}}' 2>/dev/null || true)`,
		sshclient.ShellQuote("name="+filterPrefix),
		statsSentinel,
	)

	for i := range targets {
		h := targets[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			qctx, cancel := context.WithTimeout(ctx, 12*time.Second)
			defer cancel()

			var lines []string
			err := s.runSSH(qctx, deployHostSSHConfig(&h, env.IsProduction, 8*time.Second), cmd, func(line string) {
				if strings.TrimSpace(line) != "" {
					lines = append(lines, line)
				}
			})

			mu.Lock()
			defer mu.Unlock()
			addr := fmt.Sprintf("%s:%d", h.Host, h.Port)
			if err != nil {
				res.HostErrors = append(res.HostErrors, HostDockerHostError{
					HostID:   h.ID,
					HostName: h.Name,
					HostAddr: addr,
					Error:    err.Error(),
				})
				return
			}
			inStats := false
			type containerStat struct {
				cpu  string
				mem  string
				memP string
			}
			statsByName := make(map[string]containerStat)
			hostContainers := make([]HostDockerContainer, 0, len(lines))
			for _, line := range lines {
				if strings.TrimSpace(line) == statsSentinel {
					inStats = true
					continue
				}
				parts := strings.Split(line, "\t")
				get := func(idx int) string {
					if idx < len(parts) {
						return strings.TrimSpace(parts[idx])
					}
					return ""
				}
				if inStats {
					if len(parts) >= 3 && get(0) != "" {
						statsByName[get(0)] = containerStat{
							cpu:  get(1),
							mem:  get(2),
							memP: get(3),
						}
					}
					continue
				}
				if len(parts) < 5 {
					continue
				}
				name := get(1)
				labelAppID := cleanDockerTemplateValue(get(7))
				// 共享宿主机隔离：docker ps --filter name= 是子串匹配，需按归属标签或严格前缀过滤兄弟应用容器
				if labelAppID != "" {
					if labelAppID != app.ID {
						continue
					}
				} else if !matchesLegacyContainerPrefix(name, filterPrefix) {
					continue
				}
				hostContainers = append(hostContainers, HostDockerContainer{
					HostID:      h.ID,
					HostName:    h.Name,
					HostAddr:    addr,
					ContainerID: get(0),
					Name:        name,
					Image:       get(2),
					State:       strings.ToLower(get(3)),
					Status:      get(4),
					Ports:       get(5),
					CreatedAt:   get(6),
				})
			}
			for i := range hostContainers {
				if st, ok := statsByName[hostContainers[i].Name]; ok {
					hostContainers[i].CPUPercent = st.cpu
					hostContainers[i].MemUsage = st.mem
					hostContainers[i].MemPercent = st.memP
				}
			}
			res.Containers = append(res.Containers, hostContainers...)
		}()
	}
	wg.Wait()
	return res, nil
}

// matchesLegacyContainerPrefix 兼容存量无 unideploy.app_id 标签的容器名归属校验：
// 要求容器名等于过滤前缀，或以 "<prefix>-" / "<prefix>_" / "<prefix>." 开头（覆盖 docker compose 命名）。
func matchesLegacyContainerPrefix(container, prefix string) bool {
	c := strings.ToLower(strings.TrimSpace(container))
	p := strings.ToLower(strings.TrimSpace(prefix))
	if c == "" || p == "" {
		return false
	}
	if c == p {
		return true
	}
	for _, sep := range []string{"-", "_", "."} {
		if strings.HasPrefix(c, p+sep) {
			return true
		}
	}
	return false
}

// cleanDockerTemplateValue 清洗 Go template 在缺失键/空 map 时输出的占位符（如 "<no value>" / "<nil>"）
func cleanDockerTemplateValue(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || v == "<no value>" || v == "<nil>" {
		return ""
	}
	return v
}

func isValidOwnerLabelID(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// parseDockerOwnerLabels 从 docker inspect 输出中提取 unideploy.app_id / unideploy.env_id 标签：
// - 优先解析带 __UD_OWNER__= 哨兵前缀的行，避免 SSH 登录欢迎语（MOTD）或非标准包装器输出被误判为跨应用 ID；
// - 兼容直接返回 "<appID>\t<envID>" 的测试桩格式（要求 ID 为合法标识符字符）；
// - 非标准回显（如 mock-docker 回显命令）按无标签处理，交由下方 matchesLegacyContainerPrefix 严格按容器名前缀鉴权。
func parseDockerOwnerLabels(lines []string) (labelAppID, labelEnvID string, notFound bool) {
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if line == "__NOT_FOUND__" {
			return "", "", true
		}
		if strings.HasPrefix(line, "__UD_OWNER__=") {
			payload := strings.TrimPrefix(line, "__UD_OWNER__=")
			parts := strings.SplitN(payload, "\t", 2)
			labelAppID = cleanDockerTemplateValue(parts[0])
			if len(parts) > 1 {
				labelEnvID = cleanDockerTemplateValue(parts[1])
			}
			return labelAppID, labelEnvID, false
		}
	}
	// 兼容直接返回 "<appID>\t<envID>" 的单行输出（如单测桩）
	joined := strings.TrimSpace(strings.Join(lines, "\n"))
	if strings.Contains(joined, "\t") && !strings.Contains(joined, "\n") {
		parts := strings.SplitN(joined, "\t", 2)
		appCandidate := cleanDockerTemplateValue(parts[0])
		envCandidate := cleanDockerTemplateValue(parts[1])
		if isValidOwnerLabelID(appCandidate) && (envCandidate == "" || isValidOwnerLabelID(envCandidate)) {
			return appCandidate, envCandidate, false
		}
	}
	return "", "", false
}

// verifyContainerOwnership 校验目标容器确实归属当前 (app, env)，防止共享宿主机上的跨应用越权查看日志或重启：
// 1) 若容器带有 unideploy.app_id 标签，必须精确匹配当前 app.ID（带 env_id 时同时匹配 env.ID）；
// 2) 若为升级前存量无标签容器，回退校验容器名是否命中该应用前缀（matchesLegacyContainerPrefix）。
func (s *HostDockerService) verifyContainerOwnership(
	ctx context.Context,
	app *model.Application,
	env *model.Environment,
	host *model.DeployHost,
	container string,
	filterPrefix string,
) error {
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cmd := fmt.Sprintf(
		`docker inspect --format '__UD_OWNER__={{index .Config.Labels "unideploy.app_id"}}	{{index .Config.Labels "unideploy.env_id"}}' %s 2>/dev/null || echo '__NOT_FOUND__'`,
		sshclient.ShellQuote(container),
	)
	var outLines []string
	err := s.runSSH(qctx, deployHostSSHConfig(host, env.IsProduction, 8*time.Second), cmd, func(line string) {
		outLines = append(outLines, line)
	})
	if err != nil {
		return errx.ServiceUnavailable("校验目标容器归属失败: " + err.Error())
	}
	labelAppID, labelEnvID, notFound := parseDockerOwnerLabels(outLines)
	if notFound {
		return errx.NotFound("目标主机上未找到容器: " + container)
	}
	if labelAppID != "" {
		if labelAppID != app.ID {
			return errx.Forbidden("该容器归属于其他应用，拒绝跨应用操作")
		}
		if labelEnvID != "" && labelEnvID != env.ID {
			return errx.Forbidden("该容器归属于其他环境，拒绝跨环境操作")
		}
		return nil
	}
	if !matchesLegacyContainerPrefix(container, filterPrefix) {
		return errx.Forbidden("该容器未命中当前应用归属标识，拒绝越权操作")
	}
	return nil
}

func (s *HostDockerService) resolveAuthorizedHost(ctx context.Context, appID, envID, hostID, container, actionLabel string) (*model.Application, *model.Environment, *model.DeployHost, error) {
	app, env, err := s.resolveAppAndHostEnv(ctx, appID, envID)
	if err != nil {
		return nil, nil, nil, err
	}
	if env.IsProduction && !s.prodOpsEnabled {
		return nil, nil, nil, errx.Forbidden("生产环境" + actionLabel + "已被全局禁用（POD_PROD_OPERATIONS_ENABLED=true 可开启）")
	}
	if _, err := uuid.Parse(hostID); err != nil {
		return nil, nil, nil, errx.Validation("主机 ID 无效")
	}
	container = strings.TrimSpace(container)
	if !dockerContainerNamePattern.MatchString(container) {
		return nil, nil, nil, errx.Validation("容器名称非法")
	}
	targets, filterPrefix, err := s.resolveTargetsAndFilter(ctx, app, env)
	if err != nil {
		return nil, nil, nil, err
	}
	var host *model.DeployHost
	for i := range targets {
		if targets[i].ID == hostID {
			h := targets[i]
			host = &h
			break
		}
	}
	if host == nil {
		// 区分“主机不存在”与“不在当前应用/环境允许范围”
		if _, ferr := s.hosts.FindByID(ctx, hostID); ferr != nil {
			if errors.Is(ferr, model.ErrDeployHostNotFound) {
				return nil, nil, nil, errx.NotFound("部署主机不存在")
			}
			return nil, nil, nil, ferr
		}
		return nil, nil, nil, errx.Forbidden("目标主机不在当前应用与环境的允许范围内")
	}
	if err := s.verifyContainerOwnership(ctx, app, env, host, container, filterPrefix); err != nil {
		return nil, nil, nil, err
	}
	return app, env, host, nil
}

// IsProductionEnv 查询指定环境是否为生产环境（供 Handler 对齐 K8s Pod 生产权限门禁）
func (s *HostDockerService) IsProductionEnv(ctx context.Context, envID string) (bool, error) {
	if strings.TrimSpace(envID) == "" {
		return false, nil
	}
	env, err := s.envs.FindByID(ctx, envID)
	if err != nil {
		return false, err
	}
	return env.IsProduction, nil
}

const maxHostContainerLogBytes = 4 << 20 // 4 MiB 上限，防止超大单行日志导致服务端 OOM

// GetContainerLogs 通过 SSH 获取目标主机上指定容器最近 N 行日志
func (s *HostDockerService) GetContainerLogs(ctx context.Context, appID, envID, hostID, container string, tail int) (string, bool, error) {
	_, env, host, err := s.resolveAuthorizedHost(ctx, appID, envID, hostID, container, "主机容器日志")
	if err != nil {
		return "", false, err
	}
	if tail <= 0 {
		tail = 200
	}
	if tail > 2000 {
		tail = 2000
	}
	qctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	cmd := fmt.Sprintf("docker logs --tail %s --timestamps %s 2>&1", strconv.Itoa(tail), sshclient.ShellQuote(strings.TrimSpace(container)))
	var b strings.Builder
	truncated := false
	err = s.runSSH(qctx, deployHostSSHConfig(host, env.IsProduction, 8*time.Second), cmd, func(line string) {
		if truncated {
			return
		}
		if b.Len()+len(line)+1 > maxHostContainerLogBytes {
			truncated = true
			b.WriteString("\n...[日志超过 4MB 上限已截断，请调小 tail 行数]...\n")
			return
		}
		b.WriteString(line)
		b.WriteByte('\n')
	})
	if err != nil {
		return "", env.IsProduction, errx.ServiceUnavailable("读取容器日志失败: " + err.Error())
	}
	return b.String(), env.IsProduction, nil
}

// RestartContainer 通过 SSH 重启目标主机上的指定容器
func (s *HostDockerService) RestartContainer(ctx context.Context, appID, envID, hostID, container string) error {
	_, env, host, err := s.resolveAuthorizedHost(ctx, appID, envID, hostID, container, "主机容器重启")
	if err != nil {
		return err
	}
	qctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := fmt.Sprintf("docker restart %s", sshclient.ShellQuote(strings.TrimSpace(container)))
	err = s.runSSH(qctx, deployHostSSHConfig(host, env.IsProduction, 8*time.Second), cmd, nil)
	if err != nil {
		return errx.ServiceUnavailable("重启容器失败: " + err.Error())
	}
	return nil
}
