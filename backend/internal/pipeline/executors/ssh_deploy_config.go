package executors

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/sshclient"
)

// 配置白名单：容器名、镜像引用、卷/环境变量/网络/compose 项目名全部限定安全字符集，
// 从源头杜绝这些值进入 shell（本地脚本与远端命令各一层单引号包裹兜底）
var (
	containerNameRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	imageRefChars    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,511}$`)
	portSegRe        = regexp.MustCompile(`^([0-9]{1,5})(:[0-9]{1,5})?(/[a-z]+)?$`)
	envKeyRe         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	dockerNetworkRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	composeProjectRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	composeServiceRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	safePathRe       = regexp.MustCompile(`^/[A-Za-z0-9._/@+-]+(/[A-Za-z0-9._/@+-]+)*$`)
	volumeMountRe    = regexp.MustCompile(`^[A-Za-z0-9._/@+-]+:[A-Za-z0-9._/@+-]+(:(ro|rw|z|Z))?$`)
)

// parseSSHConfig 读取并校验手填单主机节点配置（向后兼容存量调用与单测）
func parseSSHConfig(cfg model.JSONMap, vars map[string]string) (*sshConfig, error) {
	return parseSSHDeploySpec(cfg, vars, true)
}

// parseSSHDeploySpec 解析并校验 ssh_deploy 节点部署规格；requireInlineHost=true 时
// 强制要求手填 host/username/auth_type/凭证，false 时表示目标机来自 host_ids。
func parseSSHDeploySpec(cfg model.JSONMap, vars map[string]string, requireInlineHost bool) (*sshConfig, error) {
	c := &sshConfig{
		port:       defaultSSHPort,
		deployMode: SSHDeployModeDockerRun,
	}
	var err error
	if mode := strings.TrimSpace(configStr(cfg, "deploy_mode")); mode != "" {
		switch mode {
		case SSHDeployModeDockerRun, SSHDeployModeDockerCompose:
			c.deployMode = mode
		default:
			return nil, fmt.Errorf("deploy_mode 仅支持 docker_run/docker_compose: %q", mode)
		}
	}
	if tr := strings.TrimSpace(configStr(cfg, "transport")); tr != "" {
		switch tr {
		case SSHTransportDirect, SSHTransportJob:
			c.transport = tr
		default:
			return nil, fmt.Errorf("transport 仅支持 direct/job: %q", tr)
		}
	}

	if requireInlineHost {
		if c.host, err = requireConfig(cfg, "host"); err != nil {
			return nil, err
		}
		if c.username, err = requireConfig(cfg, "username"); err != nil {
			return nil, err
		}
		if c.authType, err = requireConfig(cfg, "auth_type"); err != nil {
			return nil, err
		}
		if p := configStr(cfg, "port"); p != "" {
			v, convErr := strconv.Atoi(p)
			if convErr != nil || v < 1 || v > 65535 {
				return nil, fmt.Errorf("端口非法（须为 1-65535 的数字）: %s", p)
			}
			c.port = v
		}
		switch c.authType {
		case "password":
			if c.password, err = requireConfig(cfg, "password"); err != nil {
				return nil, err
			}
		case "private_key":
			if c.privateKey, err = requireConfig(cfg, "private_key"); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("auth_type 仅支持 password/private_key: %q", c.authType)
		}
		if err := sshclient.ValidateHost(c.host); err != nil {
			return nil, err
		}
		if err := sshclient.ValidateUsername(c.username); err != nil {
			return nil, err
		}
		c.knownHosts = configStr(cfg, "known_hosts")
	}

	// image 在 docker_run 必填；在 docker_compose 可选（若提供则展开变量并校验，同时注入 IMAGE_REF）
	rawImage := strings.TrimSpace(configStr(cfg, "image"))
	if c.deployMode == SSHDeployModeDockerRun {
		if rawImage == "" {
			return nil, fmt.Errorf("缺少必填配置 image")
		}
	}
	if rawImage != "" {
		if c.image, err = ExpandVars(rawImage, vars); err != nil {
			return nil, fmt.Errorf("镜像变量解析失败: %w", err)
		}
		if !imageRefChars.MatchString(c.image) {
			return nil, fmt.Errorf("镜像引用非法（含不允许的字符）: %s", c.image)
		}
	}

	// 公共环境变量解析（KEY=VALUE 多行）
	if rawEnv := configStr(cfg, "env_vars"); strings.TrimSpace(rawEnv) != "" {
		c.envVars, err = parseEnvVars(rawEnv, vars)
		if err != nil {
			return nil, err
		}
	}

	if c.deployMode == SSHDeployModeDockerRun {
		if c.containerName, err = requireConfig(cfg, "container_name"); err != nil {
			return nil, err
		}
		if !containerNameRe.MatchString(c.containerName) {
			return nil, fmt.Errorf("容器名非法（字母或数字开头，仅允许字母、数字与 . _ -）: %s", c.containerName)
		}
		if rawPorts := strings.TrimSpace(configStr(cfg, "ports")); rawPorts != "" {
			if c.ports, err = parsePortMappings(rawPorts); err != nil {
				return nil, err
			}
		} else if requireInlineHost {
			// 保持存量手填配置严格校验 ports（避免破坏旧行为）
			if _, ok := cfg["ports"]; ok {
				if c.ports, err = parsePortMappings(""); err != nil {
					return nil, err
				}
			}
		}
		if rp := strings.TrimSpace(configStr(cfg, "restart_policy")); rp != "" {
			switch rp {
			case "no", "always", "on-failure", "unless-stopped":
				c.restartPolicy = rp
			default:
				return nil, fmt.Errorf("restart_policy 仅支持 no/always/on-failure/unless-stopped: %q", rp)
			}
		}
		if rawVols := strings.TrimSpace(configStr(cfg, "volumes")); rawVols != "" {
			c.volumes, err = parseVolumes(rawVols)
			if err != nil {
				return nil, err
			}
		}
		if netName := strings.TrimSpace(configStr(cfg, "network")); netName != "" {
			if !dockerNetworkRe.MatchString(netName) {
				return nil, fmt.Errorf("network 名称非法: %s", netName)
			}
			c.network = netName
		}
	} else {
		// docker_compose 模式
		src := strings.TrimSpace(configStr(cfg, "compose_source"))
		if src == "" {
			src = SSHComposeSourceInline
		}
		switch src {
		case SSHComposeSourceInline:
			c.composeSource = src
			content := configStr(cfg, "compose_content")
			if strings.TrimSpace(content) == "" {
				return nil, fmt.Errorf("Compose 在线模式下 compose_content 不能为空")
			}
			c.composeContent = content
		case SSHComposeSourceRemotePath:
			c.composeSource = src
			p := strings.TrimSpace(configStr(cfg, "compose_path"))
			if p == "" {
				return nil, fmt.Errorf("Compose 远端路径模式下 compose_path 不能为空")
			}
			if strings.Contains(p, "..") || !safePathRe.MatchString(p) {
				return nil, fmt.Errorf("compose_path 路径非法（须为绝对路径且不含 ..）: %s", p)
			}
			c.composePath = p
		default:
			return nil, fmt.Errorf("compose_source 仅支持 inline/remote_path: %q", src)
		}
		proj := strings.ToLower(strings.TrimSpace(configStr(cfg, "project_name")))
		if proj == "" {
			proj = strings.ToLower(strings.TrimSpace(configStr(cfg, "container_name")))
		}
		if proj == "" {
			return nil, fmt.Errorf("Compose 模式缺少必填配置 project_name")
		}
		if !composeProjectRe.MatchString(proj) {
			return nil, fmt.Errorf("project_name 非法（仅允许小写字母、数字、-、_，以字母或数字开头）: %s", proj)
		}
		c.projectName = proj
		if svc := strings.TrimSpace(configStr(cfg, "service_name")); svc != "" {
			if !composeServiceRe.MatchString(svc) {
				return nil, fmt.Errorf("service_name 非法: %s", svc)
			}
			c.serviceName = svc
		}
	}
	return c, nil
}

// parsePortMappings 校验端口映射串（"8080:80 443:443/udp"），返回规范化段列表
func parsePortMappings(s string) ([]string, error) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return nil, fmt.Errorf("缺少端口映射（如 8080:80）")
	}
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		m := portSegRe.FindStringSubmatch(f)
		if m == nil {
			return nil, fmt.Errorf("端口映射非法（应为 宿主端口:容器端口[/协议]）: %s", f)
		}
		for _, part := range []string{m[1], strings.TrimPrefix(m[2], ":")} {
			if part == "" {
				continue
			}
			v, _ := strconv.Atoi(part)
			if v < 1 || v > 65535 {
				return nil, fmt.Errorf("端口超出范围（1-65535）: %s", part)
			}
		}
		out = append(out, f)
	}
	return out, nil
}

// parseEnvVars 解析多行 KEY=VALUE 环境变量（支持 ${VAR} 变量展开与 # 注释行）
func parseEnvVars(raw string, vars map[string]string) ([]string, error) {
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			return nil, fmt.Errorf("环境变量行格式非法（须为 KEY=VALUE）: %s", trimmed)
		}
		k = strings.TrimSpace(k)
		if !envKeyRe.MatchString(k) {
			return nil, fmt.Errorf("环境变量名非法: %s", k)
		}
		expanded, err := ExpandVars(v, vars)
		if err != nil {
			return nil, fmt.Errorf("环境变量 %s 变量解析失败: %w", k, err)
		}
		out = append(out, k+"="+expanded)
	}
	return out, nil
}

// parseVolumes 解析多行卷挂载配置（/host/path:/container/path[:ro|rw]）
func parseVolumes(raw string) ([]string, error) {
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(trimmed, "..") || !volumeMountRe.MatchString(trimmed) {
			return nil, fmt.Errorf("卷挂载格式非法（应为 宿主路径:容器路径[:ro|rw] 且不含 ..）: %s", trimmed)
		}
		out = append(out, trimmed)
	}
	return out, nil
}

// imageMatchesRegistryHost 判断镜像引用（如 harbor.local:8443/team/app:v1）的 host 段是否匹配凭证仓库 host
func imageMatchesRegistryHost(imageRef, registryURL string) bool {
	if imageRef == "" || registryURL == "" {
		return false
	}
	regHost := normalizeRegistryHost(registryURL)
	if regHost == "" {
		return false
	}
	firstSeg, _, hasSlash := strings.Cut(imageRef, "/")
	if !hasSlash {
		return false
	}
	return strings.EqualFold(firstSeg, regHost)
}

func normalizeRegistryHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			return u.Host
		}
	}
	host, _, _ := strings.Cut(s, "/")
	return host
}
