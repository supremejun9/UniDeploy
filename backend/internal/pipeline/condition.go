package pipeline

import (
	"path"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
)

// 安全扫描运行时开关与紧急豁免触发参数键
const (
	ParamSkipSecurityScan = "SKIP_SECURITY_SCAN"
	ParamRunComponentScan = "RUN_COMPONENT_SCAN"
	ParamEnableCodeQLScan = "ENABLE_CODEQL_SCAN"
	ParamRunSonarQubeScan = "RUN_SONARQUBE_SCAN"
	// ParamSecurityGateBypassActor 仅由服务端在校验 admin/ops 身份后签发写入，
	// 用于授权跳过 policy=enforcing 的安全门禁节点并留痕，外部入参一律剥离。
	ParamSecurityGateBypassActor = "__UNIDEPLOY_SECURITY_BYPASS_BY"
)

// IsEnforcingSecurityNode 判断安全扫描节点是否配置了严格阻断策略（enforcing）。
func IsEnforcingSecurityNode(cfg model.JSONMap) bool {
	return strings.EqualFold(configString(cfg, "policy"), "enforcing")
}

// EnforcingNodesRequestedToSkip 返回本次触发参数试图跳过的所有 policy=enforcing 安全扫描节点名称。
func EnforcingNodesRequestedToSkip(defs []*model.PipelineNode, vars map[string]string) []string {
	if len(defs) == 0 || len(vars) == 0 {
		return nil
	}
	skipAll := isTruthyValue(vars[ParamSkipSecurityScan])
	var matched []string
	for _, n := range defs {
		if n == nil || !model.IsSecurityScanNodeType(n.NodeType) || !IsEnforcingSecurityNode(n.Config) {
			continue
		}
		requested := skipAll
		if !requested {
			switch n.NodeType {
			case model.NodeTypeMurphySecScan:
				requested = isFalsyValue(vars[ParamRunComponentScan])
			case model.NodeTypeCodeQLScan:
				requested = isFalsyValue(vars[ParamEnableCodeQL_compat(vars)])
			case model.NodeTypeSonarQubeScan:
				requested = isFalsyValue(vars[ParamRunSonarQubeScan])
			}
		}
		if requested {
			name := strings.TrimSpace(n.NodeName)
			if name == "" {
				name = n.NodeType
			}
			matched = append(matched, name)
		}
	}
	return matched
}

// AllSecurityParamKeys 供编排静态变量检查放行的安全扫描内置触发参数键
var AllSecurityParamKeys = []string{
	ParamSkipSecurityScan,
	ParamRunComponentScan,
	ParamEnableCodeQLScan,
	ParamRunSonarQubeScan,
}

func isTruthyValue(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes", "on":
		return true
	default:
		return false
	}
}

func isFalsyValue(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "false", "0", "no", "off":
		return true
	default:
		return false
	}
}

// EffectiveGitRef 从节点上下文变量中提取当前生效的源码分支或 Tag 名
func EffectiveGitRef(vars map[string]string) string {
	for _, k := range []string{"GIT_REF", "BRANCH", "GIT_BRANCH", "TAG"} {
		if v := strings.TrimSpace(vars[k]); v != "" {
			return strings.TrimPrefix(strings.TrimPrefix(v, "refs/heads/"), "refs/tags/")
		}
	}
	return ""
}

// MatchBranchPattern 支持逗号分隔的分支通配模式（如 "release/*,hotfix/*,master,main"），
// 兼容带斜杠的多级分支（如 feature/sec/fix 匹配 feature/*）
func MatchBranchPattern(patternsRaw, gitRef string) (bool, string) {
	ref := strings.TrimSpace(gitRef)
	if ref == "" {
		return false, ""
	}
	for _, rawPat := range strings.Split(patternsRaw, ",") {
		pat := strings.TrimSpace(rawPat)
		if pat == "" {
			continue
		}
		if pat == "*" || pat == ref {
			return true, pat
		}
		if strings.HasSuffix(pat, "/*") {
			prefix := strings.TrimSuffix(pat, "*")
			if strings.HasPrefix(ref, prefix) {
				return true, pat
			}
		}
		if matched, err := path.Match(pat, ref); err == nil && matched {
			return true, pat
		}
	}
	return false, ""
}

func configBoolDefault(cfg model.JSONMap, key string, def bool) bool {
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
		if isTruthyValue(typed) {
			return true
		}
		if isFalsyValue(typed) {
			return false
		}
	}
	return def
}

func configString(cfg model.JSONMap, key string) string {
	if cfg == nil {
		return ""
	}
	switch v := cfg[key].(type) {
	case string:
		return strings.TrimSpace(v)
	default:
		return ""
	}
}

// ShouldEnableCodeQL 供 java_compile（编译期无侵入拦截建库）与 codeql_scan（深度扫描分析）
// 共用同一套开启判定口径，确保两侧行为 100% 对齐：
//  1. SKIP_SECURITY_SCAN=true -> 关闭
//  2. ENABLE_CODEQL_SCAN 显式 true/false -> 按显式值决定
//  3. 未传或 auto -> 按 auto_enable_branches 分支规则匹配；未命中则默认关闭（对齐原 Jenkins ENABLE_CODEQL_SCAN=false 默认轻量构建体验）
func ShouldEnableCodeQL(cfg model.JSONMap, vars map[string]string) (bool, string) {
	enforcing := IsEnforcingSecurityNode(cfg)
	bypassActor := strings.TrimSpace(vars[ParamSecurityGateBypassActor])
	if isTruthyValue(vars[ParamSkipSecurityScan]) {
		if !enforcing {
			return false, "已启用紧急跳过全部安全扫描 (SKIP_SECURITY_SCAN=true)"
		}
		if bypassActor != "" {
			return false, "已启用紧急跳过全部安全扫描 (SKIP_SECURITY_SCAN=true) [紧急豁免 enforcing 门禁，操作人: " + bypassActor + "]"
		}
	}
	explicit := strings.TrimSpace(vars[ParamEnableCodeQL_compat(vars)])
	if isTruthyValue(explicit) {
		return true, "触发参数显式开启 CodeQL 深度扫描"
	}
	if isFalsyValue(explicit) {
		if !enforcing {
			return false, "触发参数显式关闭 CodeQL 深度扫描 (ENABLE_CODEQL_SCAN=false)"
		}
		if bypassActor != "" {
			return false, "触发参数显式关闭 CodeQL 深度扫描 (ENABLE_CODEQL_SCAN=false) [紧急豁免 enforcing 门禁，操作人: " + bypassActor + "]"
		}
	}
	autoBranches := configString(cfg, "auto_enable_branches")
	if autoBranches == "" {
		autoBranches = strings.TrimSpace(vars["CODEQL_AUTO_BRANCHES"])
	}
	gitRef := EffectiveGitRef(vars)
	if autoBranches != "" && gitRef != "" {
		if ok, pat := MatchBranchPattern(autoBranches, gitRef); ok {
			return true, "当前分支 " + gitRef + " 命中 CodeQL 自动开启规则 (" + pat + ")"
		}
	}
	if configBoolDefault(cfg, "default_enabled", false) {
		return true, "节点配置默认开启 CodeQL 扫描"
	}
	if gitRef != "" && autoBranches != "" {
		return false, "当前分支 " + gitRef + " 未命中 CodeQL 自动开启分支规则 (" + autoBranches + ")，自动跳过"
	}
	return false, "本次构建未开启 CodeQL 深度扫描（默认关闭，可在触发弹窗按需开启或配置自动开启分支）"
}

func ParamEnableCodeQL_compat(vars map[string]string) string {
	if _, ok := vars[ParamEnableCodeQLScan]; ok {
		return ParamEnableCodeQLScan
	}
	if _, ok := vars["ENABLE_CODEQL"]; ok {
		return "ENABLE_CODEQL"
	}
	return ParamEnableCodeQLScan
}

// evaluateNodeSkipCondition 在节点置 running 前评估是否按条件直通跳过（pass-through skip）：
// 返回 skip=true 时，引擎将节点置为 skipped 并正常递减下游节点入度，不会阻塞汇合节点（如 SonarQube）。
func evaluateNodeSkipCondition(node *model.PipelineNode, vars map[string]string) (bool, string) {
	if node == nil {
		return false, ""
	}
	enforcing := model.IsSecurityScanNodeType(node.NodeType) && IsEnforcingSecurityNode(node.Config)
	bypassActor := strings.TrimSpace(vars[ParamSecurityGateBypassActor])
	if model.IsSecurityScanNodeType(node.NodeType) && isTruthyValue(vars[ParamSkipSecurityScan]) {
		if !enforcing {
			return true, "已启用紧急跳过全部安全扫描 (SKIP_SECURITY_SCAN=true)"
		}
		if bypassActor != "" {
			return true, "已启用紧急跳过全部安全扫描 (SKIP_SECURITY_SCAN=true) [紧急豁免 enforcing 门禁，操作人: " + bypassActor + "]"
		}
	}

	if branchFilter := configString(node.Config, "branch_filter"); branchFilter != "" {
		gitRef := EffectiveGitRef(vars)
		if gitRef != "" {
			if ok, _ := MatchBranchPattern(branchFilter, gitRef); !ok {
				return true, "当前分支 " + gitRef + " 未命中节点分支过滤规则 (" + branchFilter + ")"
			}
		}
	}

	switch node.NodeType {
	case model.NodeTypeMurphySecScan:
		raw := strings.TrimSpace(vars[ParamRunComponentScan])
		if isFalsyValue(raw) {
			if !enforcing {
				return true, "本次触发关闭了墨菲安全组件扫描 (RUN_COMPONENT_SCAN=false)"
			}
			if bypassActor != "" {
				return true, "本次触发关闭了墨菲安全组件扫描 (RUN_COMPONENT_SCAN=false) [紧急豁免 enforcing 门禁，操作人: " + bypassActor + "]"
			}
		}
		if !isTruthyValue(raw) && !configBoolDefault(node.Config, "default_enabled", true) {
			return true, "节点默认关闭墨菲安全组件扫描"
		}
	case model.NodeTypeCodeQLScan:
		if enabled, reason := ShouldEnableCodeQL(node.Config, vars); !enabled {
			return true, reason
		}
	case model.NodeTypeSonarQubeScan:
		raw := strings.TrimSpace(vars[ParamRunSonarQubeScan])
		if isFalsyValue(raw) {
			if !enforcing {
				return true, "本次触发关闭了 SonarQube 代码质量分析 (RUN_SONARQUBE_SCAN=false)"
			}
			if bypassActor != "" {
				return true, "本次触发关闭了 SonarQube 代码质量分析 (RUN_SONARQUBE_SCAN=false) [紧急豁免 enforcing 门禁，操作人: " + bypassActor + "]"
			}
		}
		if !isTruthyValue(raw) && !configBoolDefault(node.Config, "default_enabled", true) {
			return true, "节点默认关闭 SonarQube 代码质量分析"
		}
	}

	if runIfParam := configString(node.Config, "run_if_param"); runIfParam != "" {
		if !isTruthyValue(vars[runIfParam]) {
			return true, "触发参数 " + runIfParam + " 未开启，条件跳过"
		}
	}
	return false, ""
}
