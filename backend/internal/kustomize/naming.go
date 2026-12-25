package kustomize

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

const (
	MaxK8sNameLen = 63

	AnnotationEnvironment = "unideploy.io/environment"
	AnnotationApplication = "unideploy.io/application"

	LabelManagedBy       = "app.kubernetes.io/managed-by"
	ManagedByUniDeploy   = "unideploy"
	LabelApplicationID   = "unideploy.io/application-id"
	LabelEnvironmentID   = "unideploy.io/environment-id"
	LabelEnvironmentName = "unideploy.io/environment-name"
)

var (
	sensitiveEnvRe          = regexp.MustCompile(`(?i)(password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential)`)
	nonSensitiveEnvSuffixRe = regexp.MustCompile(`(?i)(_(min|max)_length|_length|_len|_expire(_seconds|_ms|_minutes|_hours|_days)?|_ttl(_seconds|_ms)?|_timeout(_seconds|_ms)?|_path|_file|_dir|_header(_name)?|_name|_type|_enabled|_disabled|_required|_mode|_format|_algorithm|_alg|_issuer|_audience|_prefix|_suffix|_count|_retries|_limit|_policy)$`)
	credentialURIRe         = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://[^/\s:@]*:[^/\s@]+@`)
	inlineSecretFlagRe      = regexp.MustCompile(`(?i)(?:^|[\s,=;])(?:-D|--)?[a-z0-9_.-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key)\s*=\s*[^\s"'$]+`)
)

// EnvAppDir 返回 GitLab 配置仓中 4 层环境强隔离目录路径：envs/<env>/<app>。
// 即便开启按环境分分支（如 env/dev），分支内依然强制保持 envs/<env>/<app> 完整路径。
func EnvAppDir(envName, appName string) string {
	env := strings.Trim(strings.TrimSpace(envName), "/")
	app := strings.Trim(strings.TrimSpace(appName), "/")
	return "envs/" + env + "/" + app
}

// EnvAppFilePath 返回应用环境目录下的子文件完整相对路径：envs/<env>/<app>/<filename>。
func EnvAppFilePath(envName, appName, filename string) string {
	return EnvAppDir(envName, appName) + "/" + strings.TrimLeft(strings.TrimSpace(filename), "/")
}

// ParseEnvAppDir 解析 envs/<env>/<app> 形式的目录路径。
func ParseEnvAppDir(dir string) (envName, appName string, ok bool) {
	cleaned := strings.Trim(path.Clean(strings.TrimSpace(dir)), "/")
	parts := strings.Split(cleaned, "/")
	if len(parts) != 3 || parts[0] != "envs" || parts[1] == "" || parts[2] == "" || parts[1] == "." || parts[2] == "." {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// IsManagedEnvAppDir 校验给定 source.path 是否严格命中预期 envs/<env>/<app> 目录。
func IsManagedEnvAppDir(dir, envName, appName string) bool {
	gotEnv, gotApp, ok := ParseEnvAppDir(dir)
	return ok && gotEnv == strings.TrimSpace(envName) && gotApp == strings.TrimSpace(appName)
}

// ArgoCDApplicationName 生成共享 ArgoCD 安全的 Application 名称：<appName>-<envName>。
// 当总长度超过 K8s 63 字符上限时，仅截断前缀 <appName> 并固定保留尾部 -<hash6>-<envName>，
// 防止环境后缀被切丢或长名前缀碰撞。
func ArgoCDApplicationName(appName, envName string) string {
	app := strings.TrimSpace(appName)
	env := strings.TrimSpace(envName)
	candidate := app + "-" + env
	if len(candidate) <= MaxK8sNameLen {
		return candidate
	}

	sum := sha256.Sum256([]byte(app + "\x00" + env))
	hash6 := hex.EncodeToString(sum[:])[:6]
	tail := "-" + hash6 + "-" + env

	if len(tail) >= MaxK8sNameLen-1 {
		// 极端超长环境名兜底：保留首字符 + hash6 + 环境名尾部，严格 <= 63 字符
		maxEnv := MaxK8sNameLen - len("a-"+hash6+"-")
		if maxEnv < 1 {
			return ("a-" + hash6)[:MaxK8sNameLen]
		}
		trimmedEnv := strings.TrimLeft(env[len(env)-maxEnv:], "-._")
		if trimmedEnv == "" {
			trimmedEnv = "e"
		}
		prefix := "a"
		if len(app) > 0 && isAlphaNum(app[0]) {
			prefix = strings.ToLower(app[:1])
		}
		return prefix + "-" + hash6 + "-" + trimmedEnv
	}

	maxPrefix := MaxK8sNameLen - len(tail)
	prefix := strings.TrimRight(app[:maxPrefix], "-._")
	if prefix == "" {
		prefix = "a"
	}
	return prefix + tail
}

func isAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// HeaderMeta 描述写入 YAML 顶部环境身份横幅与顶层元数据的上下文。
type HeaderMeta struct {
	EnvName      string
	EnvDisplay   string
	ClusterName  string
	Namespace    string
	AppName      string
	WorkloadKind string
	WorkloadName string
}

// RenderBanner 生成写入每个受管 YAML 顶部的只读环境身份横幅。
func RenderBanner(meta HeaderMeta) string {
	envLabel := strings.TrimSpace(meta.EnvName)
	if disp := strings.TrimSpace(meta.EnvDisplay); disp != "" && disp != envLabel {
		envLabel = fmt.Sprintf("%s (%s)", envLabel, disp)
	}
	cluster := strings.TrimSpace(meta.ClusterName)
	if cluster == "" {
		cluster = "default-cluster"
	}
	ns := strings.TrimSpace(meta.Namespace)
	if ns == "" {
		ns = "default"
	}
	kind := strings.TrimSpace(meta.WorkloadKind)
	if kind == "" {
		kind = "Deployment"
	}
	workload := strings.TrimSpace(meta.WorkloadName)
	if workload == "" {
		workload = strings.TrimSpace(meta.AppName)
	}
	return fmt.Sprintf(
		"# ============================================================================\n"+
			"# [UniDeploy Managed] 环境: %s | 目标集群: %s | Namespace: %s\n"+
			"# 平台应用: %s | 集群负载: %s/%s\n"+
			"# 警告: 本目录仅作用于 [%s] 环境，请勿与其他环境混淆！\n"+
			"# ============================================================================\n",
		envLabel, cluster, ns, strings.TrimSpace(meta.AppName), kind, workload, strings.TrimSpace(meta.EnvName),
	)
}

// FormatCommitMessage 生成强制带 (<env>/<app>) 前缀的 GitLab 提交信息。
func FormatCommitMessage(action, envName, appName, summary, operator string) string {
	act := strings.TrimSpace(action)
	if act == "" {
		act = "update"
	}
	sum := strings.ReplaceAll(strings.TrimSpace(summary), "\n", " ")
	if sum == "" {
		sum = "update manifests"
	}
	op := strings.TrimSpace(operator)
	if op == "" {
		op = "system"
	}
	return fmt.Sprintf("%s(%s/%s): %s by %s", act, strings.TrimSpace(envName), strings.TrimSpace(appName), sum, op)
}

// IsPlaintextSensitiveEnv 判断单个普通字面值环境变量是否疑似包含明文凭证。
func IsPlaintextSensitiveEnv(name, value string) bool {
	if strings.TrimSpace(value) == "" {
		return false
	}
	keySensitive := sensitiveEnvRe.MatchString(name) && !nonSensitiveEnvSuffixRe.MatchString(name)
	valSensitive := credentialURIRe.MatchString(value) || inlineSecretFlagRe.MatchString(value)
	return keySensitive || valSensitive
}

// ValidatePlaintextEnv 校验普通环境变量（进入 GitLab 的字面值）不得携带明文密钥。
func ValidatePlaintextEnv(name, value string) error {
	if IsPlaintextSensitiveEnv(name, value) {
		return fmt.Errorf("环境变量 %q 疑似包含明文敏感凭证，禁止直接写入 GitLab，请改用平台加密 Secret 引用", name)
	}
	return nil
}

// DetectPlaintextSensitiveEnvs 扫描容器 EnvVar 切片中疑似明文敏感项，返回排序后的键名列表。
func DetectPlaintextSensitiveEnvs(containerName string, envs []corev1.EnvVar) []string {
	var out []string
	for _, e := range envs {
		if e.ValueFrom != nil || e.Value == "" {
			continue
		}
		if IsPlaintextSensitiveEnv(e.Name, e.Value) {
			if containerName != "" {
				out = append(out, containerName+"/"+e.Name)
			} else {
				out = append(out, e.Name)
			}
		}
	}
	sort.Strings(out)
	return out
}
