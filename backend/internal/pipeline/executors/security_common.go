package executors

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/internal/storage"
)

// SecurityExecutorDeps DevSecOps 扫描执行器共享基础设施依赖
type SecurityExecutorDeps struct {
	Resolver       *native.Resolver
	Runs           *repository.PipelineRepository
	Apps           *repository.ApplicationRepository
	BuildCreds     *repository.BuildCredentialRepository
	Provider       *service.NativeProvider
	Settings       *service.SettingService
	WorkspaceStore *storage.Client // 临时工作区桶（S3_BUCKET_WORKSPACE，run 成功后自动回收）
	ReportStore    *storage.Client // 持久化制品桶（S3_BUCKET_ARTIFACTS，存放 SARIF 报告长期下载与回溯）
}

var (
	sonarSanitizeRe = regexp.MustCompile(`[^A-Za-z0-9_.:-]`)
	multiSlashRe    = regexp.MustCompile(`/+`)
	scpGitPrefixRe  = regexp.MustCompile(`^[^@/]+@[^:/]+:`)
)

// ResolveScanPolicy 解析扫描节点阻断策略：默认 advisory（旁路告警不阻断发版，对齐 Jenkins UNSTABLE），可选 enforcing（阻断门禁）
func ResolveScanPolicy(cfg model.JSONMap) string {
	if strings.EqualFold(configStr(cfg, "policy"), "enforcing") {
		return "enforcing"
	}
	return "advisory"
}

// cleanGitRepoURL 剥离 Git URL 中可能包含的 user:token@ 认证段，确保传递给 MonkeyCode / 日志 / .git/config 的地址零凭据泄露
func cleanGitRepoURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") || strings.HasPrefix(trimmed, "ssh://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return ""
		}
		u.User = nil
		return u.String()
	}
	return trimmed
}

// DeriveSonarProjectKey 100% 复刻原 Jenkins SonarQubeScan.groovy 的 ProjectKey 派生公式：
// 从 GitRepo 剥离协议/主机名与 .git 后缀，将路径斜杠替换为冒号，最后拼接 ":<appName>"，
// 例如 git@gitlab.bitv-ex.com:uc/bitex-uc.git + bitex-uc-ga-local-kr -> uc:bitex-uc:bitex-uc-ga-local-kr，
// 确保迁移至 UniDeploy DAG 后无缝延续 SonarQube 历史质量趋势线与技术债基线。
func DeriveSonarProjectKey(gitRepo, appName string) string {
	repoPart := strings.TrimSpace(gitRepo)
	if strings.HasPrefix(repoPart, "http://") || strings.HasPrefix(repoPart, "https://") || strings.HasPrefix(repoPart, "ssh://") {
		if u, err := url.Parse(repoPart); err == nil {
			repoPart = strings.TrimPrefix(u.Path, "/")
		}
	} else if loc := scpGitPrefixRe.FindStringIndex(repoPart); loc != nil {
		repoPart = repoPart[loc[1]:]
	}
	repoPart = strings.TrimSuffix(repoPart, ".git")
	repoPart = strings.Trim(repoPart, "/")
	repoPart = multiSlashRe.ReplaceAllString(repoPart, ":")
	repoPart = sonarSanitizeRe.ReplaceAllString(repoPart, "-")
	repoPart = strings.Trim(repoPart, ":-")

	safeApp := sonarSanitizeRe.ReplaceAllString(strings.TrimSpace(appName), "-")
	safeApp = strings.Trim(safeApp, ":-")
	if safeApp == "" {
		safeApp = "app"
	}
	if repoPart == "" {
		return safeApp
	}
	return repoPart + ":" + safeApp
}

// DeriveMurphyProjectsGroup 从源码仓库路径提取一级项目组名（供墨菲安全 --projects-name 兜底归类）
func DeriveMurphyProjectsGroup(gitRepo, fallback string) string {
	fb := strings.TrimSpace(fallback)
	if fb != "" {
		return fb
	}
	repoPart := strings.TrimSpace(gitRepo)
	if strings.HasPrefix(repoPart, "http://") || strings.HasPrefix(repoPart, "https://") || strings.HasPrefix(repoPart, "ssh://") {
		if u, err := url.Parse(repoPart); err == nil {
			repoPart = strings.TrimPrefix(u.Path, "/")
		}
	} else if loc := scpGitPrefixRe.FindStringIndex(repoPart); loc != nil {
		repoPart = repoPart[loc[1]:]
	}
	repoPart = strings.Trim(repoPart, "/")
	if idx := strings.Index(repoPart, "/"); idx > 0 {
		return repoPart[:idx]
	}
	return "default"
}

// resolveMavenSettingsXML 按节点 config["maven_credential_id"] -> config["build_credential_ids"] -> pipeline.NativeConfig["build_credential_ids"]
// 查找绑定的 Maven settings.xml 构建凭证内容；未绑定时返回空串（走容器默认 Maven 源）。
func resolveMavenSettingsXML(ctx context.Context, buildCreds *repository.BuildCredentialRepository, cfg model.JSONMap, pl *model.Pipeline) (string, error) {
	if buildCreds == nil {
		return "", nil
	}
	var ids []string
	if explicit := configStr(cfg, "maven_credential_id"); explicit != "" {
		ids = append(ids, explicit)
	}
	for _, id := range configStringList(cfg, "build_credential_ids") {
		ids = append(ids, id)
	}
	if len(ids) == 0 && pl != nil {
		raw := strings.TrimSpace(pl.NativeConfig["build_credential_ids"])
		if raw != "" {
			for _, part := range strings.Split(raw, ",") {
				if trimmed := strings.TrimSpace(part); trimmed != "" {
					ids = append(ids, trimmed)
				}
			}
		}
	}
	if len(ids) == 0 {
		return "", nil
	}
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			unique = append(unique, id)
		}
	}
	creds, err := buildCreds.FindByIDs(ctx, unique)
	if err != nil {
		return "", fmt.Errorf("加载 Maven 构建凭证失败: %w", err)
	}
	for i := range creds {
		if creds[i].Type == model.BuildCredentialTypeMavenSettings && strings.TrimSpace(creds[i].Secret) != "" {
			return creds[i].Secret, nil
		}
	}
	return "", nil
}

func configIntDefault(cfg model.JSONMap, key string, def int) int {
	if cfg == nil {
		return def
	}
	switch v := cfg[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return parsed
		}
	}
	return def
}

func configBoolLoose(cfg model.JSONMap, key string, def bool) bool {
	if cfg == nil {
		return def
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return def
	}
	switch typed := v.(type) {
	case bool:
		return typed
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "true", "1", "yes", "on":
			return true
		case "false", "0", "no", "off":
			return false
		}
	}
	return def
}
