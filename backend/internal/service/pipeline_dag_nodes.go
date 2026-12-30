package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
)

// nodeNamePattern 节点名白名单：画布连线生成 depends_on 的键、Job/日志标签的来源，
// 限制为安全字符集（对比 K8s Job 名派生时的清洗成本，源头收紧）
var nodeNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// allNodeTypes 全部合法节点类型：顺序与 model 包 NodeType* 常量声明一致，
// 非法类型错误文案由该表生成——新增类型时只改这里，避免文案与白名单漂移
var allNodeTypes = []string{
	model.NodeTypeShell,
	model.NodeTypeGitClone,
	model.NodeTypeJavaCompile,
	model.NodeTypeBuildKit,
	model.NodeTypeMurphySecScan,
	model.NodeTypeCodeQLScan,
	model.NodeTypeSonarQubeScan,
	model.NodeTypeArgoCDDeploy,
	model.NodeTypeSSHDeploy,
	model.NodeTypeNotify,
	model.NodeTypeApproval,
}

// sensitiveMask 敏感值掩码：编辑器回显用；保存时该值视为"未修改"回退原值
const sensitiveMask = "******"

func isSensitiveNodeConfigKey(key string) bool {
	return model.IsSensitivePipelineConfigKey(key)
}

// maskSensitiveConfig 就地打码 config 中的敏感键：值非空字符串时替换为掩码。
// 编辑器加载编排与运行视图的 config 快照出接口前统一调用，对所有节点类型统一脱敏。
func maskSensitiveConfig(cfg model.JSONMap, _ string) {
	for key, v := range cfg {
		if !isSensitiveNodeConfigKey(key) {
			continue
		}
		if s, ok := v.(string); ok && s != "" {
			cfg[key] = sensitiveMask
		}
	}
}

// restoreSensitiveConfig 就地回退 config 中被掩码的敏感键：保存请求携带
// sensitiveMask 表示"保持原值"，从 old 中取回真实值（原值为空则存空串），
// 避免把掩码字面量落库导致执行器拿到假凭证
func restoreSensitiveConfig(cfg, old model.JSONMap) {
	for key, v := range cfg {
		if !isSensitiveNodeConfigKey(key) {
			continue
		}
		if s, ok := v.(string); !ok || s != sensitiveMask {
			continue
		}
		if oldVal, ok := old[key].(string); ok {
			cfg[key] = oldVal
		} else {
			cfg[key] = ""
		}
	}
}

// varRefPattern config 字符串值中的 ${VAR} 变量引用（与执行器 expandVars 的占位语法一致）
var varRefPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// nodeDeclaredOutputs 各类型节点的固定产出声明表（与 executors 实现保持同步维护）：
// 变量静态校验的"上游可达产出"合法集合来源。
// shell/notify/ssh_deploy 无固定产出（shell 脚本产出不可静态推导）
var nodeDeclaredOutputs = map[string][]string{
	model.NodeTypeGitClone:      {"WORKSPACE_REF", "GIT_COMMIT", "GIT_REF", "GIT_REPO_URL", "APP_NAME"},
	model.NodeTypeJavaCompile:   {"COMPILED_WORKSPACE_REF", "CODEQL_DB_REF", "JAR_PATH", "CODEQL_ENABLED"},
	model.NodeTypeBuildKit:      {"IMAGE_REF"},
	model.NodeTypeMurphySecScan: {"MURPHYSEC_STATUS", "MURPHYSEC_REPORT_URL"},
	model.NodeTypeCodeQLScan:    {"SARIF_ARTIFACT_KEY", "CODEQL_ISSUE_COUNT", "MONKEYCODE_TASK_ID", "MONKEYCODE_REPORT_URL", "BYTECODE_REF", "ISSUE_SUMMARY_JSON"},
	model.NodeTypeSonarQubeScan: {"SONAR_PROJECT_KEY", "SONAR_DASHBOARD_URL", "SONAR_QUALITY_GATE"},
	model.NodeTypeArgoCDDeploy:  {"DEPLOYMENT_ID"},
	model.NodeTypeSSHDeploy:     {"DEPLOY_STATUS", "DEPLOY_IMAGE", "DEPLOY_HOSTS", "DEPLOY_MODE"},
	model.NodeTypeApproval:      {"APPROVED_BY", "APPROVAL_COMMENT"},
}

// collectConfigVarRefs 扫描 config 顶层字符串值中的 ${VAR} 引用名集合
func collectConfigVarRefs(cfg model.JSONMap) map[string]struct{} {
	refs := map[string]struct{}{}
	for _, v := range cfg {
		s, ok := v.(string)
		if !ok {
			continue
		}
		for _, m := range varRefPattern.FindAllStringSubmatch(s, -1) {
			refs[m[1]] = struct{}{}
		}
	}
	return refs
}

// collectVarWarnings 保存期 ${VAR} 静态校验（警告非阻塞）：
// 合法集合 = 触发参数白名单（BranchParamKeys）∪ 流水线全局变量 ∪ 上游可达节点
// （沿 depends_on 的间接前驱闭包）声明产出；不可达引用生成警告文案聚合返回，
// 保存本身不失败
func collectVarWarnings(defs []*model.PipelineNode, globalVars model.JSONMap) []string {
	byName := make(map[string]*model.PipelineNode, len(defs))
	for _, def := range defs {
		byName[def.NodeName] = def
	}
	// 每个节点的上游可达闭包（含间接前驱）
	reachable := make(map[string]map[string]struct{}, len(defs))
	var visit func(name string, seen map[string]struct{})
	visit = func(name string, seen map[string]struct{}) {
		for _, dep := range byName[name].DependsOn {
			if _, ok := seen[dep]; ok {
				continue
			}
			seen[dep] = struct{}{}
			visit(dep, seen)
		}
	}
	for _, def := range defs {
		seen := map[string]struct{}{}
		visit(def.NodeName, seen)
		reachable[def.NodeName] = seen
	}
	legal := map[string]struct{}{}
	for _, key := range BranchParamKeys {
		legal[key] = struct{}{}
	}
	for _, key := range pipeline.AllSecurityParamKeys {
		legal[key] = struct{}{}
	}
	for key := range globalVars {
		legal[key] = struct{}{}
	}
	warnings := []string{}
	for _, def := range defs {
		available := map[string]struct{}{}
		for dep := range reachable[def.NodeName] {
			for _, out := range nodeDeclaredOutputs[byName[dep].NodeType] {
				available[out] = struct{}{}
			}
		}
		for ref := range collectConfigVarRefs(def.Config) {
			if _, ok := legal[ref]; ok {
				continue
			}
			if _, ok := available[ref]; ok {
				continue
			}
			warnings = append(warnings,
				fmt.Sprintf("节点 %s 引用了不可达变量 ${%s}（可来自：全局变量、触发参数、上游节点产出）", def.NodeName, ref))
		}
	}
	return warnings
}

// latestNodeUpdatedAt 节点集合的最新 updated_at：编排保存的乐观锁版本源。
// ReplaceNodes 落库时对全部存活节点行写 updated_at，每次保存必然推进版本；
// 空集合（首次保存）返回零值
func latestNodeUpdatedAt(nodes []*model.PipelineNode) time.Time {
	var latest time.Time
	for _, n := range nodes {
		if n.UpdatedAt.After(latest) {
			latest = n.UpdatedAt
		}
	}
	return latest
}

// SaveNodesInput 画布全量保存请求：nodes 即画布上的全部节点
type SaveNodesInput struct {
	NodeName       string        `json:"node_name"`
	NodeType       string        `json:"node_type"`
	Config         model.JSONMap `json:"config"`
	DependsOn      []string      `json:"depends_on"`
	TimeoutSeconds *int          `json:"timeout_seconds"`
	PositionX      *float64      `json:"position_x"` // 画布坐标为浮点，落库取整（int 精度对像素坐标足够）
	PositionY      *float64      `json:"position_y"`
}

// SaveNodesResult 编排保存响应：保存后的全量定义（config 敏感键已掩码）、
// 新版本号（下次保存回传 expected_updated_at 做乐观锁）与变量引用警告（非阻塞）
type SaveNodesResult struct {
	Nodes     []*model.PipelineNode `json:"nodes"`
	UpdatedAt time.Time             `json:"updated_at"`
	Warnings  []string              `json:"warnings,omitempty"`
}

// ListPipelineNodes 返回流水线的节点编排（画布初始化数据源）；
// config 敏感键（password/private_key）出接口前统一掩码
func (s *PipelineService) ListPipelineNodes(ctx context.Context, pipelineID string) ([]*model.PipelineNode, error) {
	nodes, err := s.pipelines.FindNodesByPipeline(ctx, pipelineID)
	if err != nil {
		return nil, err
	}
	for _, n := range nodes {
		maskSensitiveConfig(n.Config, n.NodeType)
	}
	return nodes, nil
}

// SavePipelineNodes 全量保存画布编排：请求体为唯一事实源。
// 校验顺序：结构合法（名字/类型/依赖去重）→ BuildGraph 拓扑校验（存在性/成环）→
// 乐观锁（expectedUpdatedAt 非空且 ≠ 库中编排版本时 409，空值兼容旧客户端跳过）→
// 事务落库。返回保存后的全量定义（config 敏感键掩码）、新版本号与变量引用警告。
// 运行中/历史运行读 run_nodes 快照，保存不影响进行中的运行
func (s *PipelineService) SavePipelineNodes(ctx context.Context, pipelineID string, inputs []SaveNodesInput, expectedUpdatedAt string) (*SaveNodesResult, error) {
	dag, err := s.pipelines.FindByID(ctx, pipelineID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, model.ErrPipelineNotFound) {
			return nil, errx.NotFound("流水线不存在")
		}
		return nil, err
	}
	if len(inputs) == 0 {
		return nil, errx.Validation("编排至少需要一个节点")
	}
	if len(inputs) > 100 {
		return nil, errx.Validation("节点数量超过上限（100）")
	}
	// 旧定义一次查询两用：敏感键掩码回退的真实值来源 + 乐观锁版本比较基准
	olds, err := s.pipelines.FindNodesByPipeline(ctx, pipelineID)
	if err != nil {
		return nil, err
	}
	oldByName := make(map[string]model.JSONMap, len(olds))
	for _, old := range olds {
		oldByName[old.NodeName] = old.Config
	}
	// 乐观锁：expected 非空时与库中编排版本（存活节点最新 updated_at）比对，
	// 不一致说明他人已保存，返回 409 让客户端刷新画布合并后重试
	if expected := strings.TrimSpace(expectedUpdatedAt); expected != "" {
		// RFC3339Nano 兼容带/不带亚秒的版本串（JSON 序列化的 time.Time 带微秒）
		expectedTime, perr := time.Parse(time.RFC3339Nano, expected)
		if perr != nil {
			return nil, errx.Validation("expected_updated_at 需为 RFC3339 格式")
		}
		if current := latestNodeUpdatedAt(olds); !current.IsZero() && !expectedTime.Equal(current) {
			return nil, errx.Conflict("编排已被他人更新，请刷新画布后重新保存")
		}
	}
	// 若流水线已绑定单一环境（方案 A），解析该环境以校验 argocd_deploy / ssh_deploy 目标不越界
	var lockedEnv *model.Environment
	var lockedEnvName string
	if envID := dag.EnvID(); envID != "" && s.envs != nil {
		env, eerr := s.envs.FindByID(ctx, envID)
		if eerr != nil {
			if errors.Is(eerr, model.ErrEnvironmentNotFound) {
				return nil, errx.NotFound("流水线绑定的目标环境不存在或已删除")
			}
			return nil, eerr
		}
		lockedEnv = env
		lockedEnvName = strings.TrimSpace(env.Name)
	}
	seen := make(map[string]struct{}, len(inputs))
	defs := make([]*model.PipelineNode, 0, len(inputs))
	for i := range inputs {
		in := inputs[i]
		name := strings.TrimSpace(in.NodeName)
		if name == "" {
			return nil, errx.Validation(fmt.Sprintf("第 %d 个节点缺少 node_name", i+1))
		}
		if !nodeNamePattern.MatchString(name) {
			return nil, errx.Validation(fmt.Sprintf("节点名 %q 非法（仅允许字母、数字与 . _ -，字母或数字开头）", name))
		}
		if _, dup := seen[name]; dup {
			return nil, errx.Validation(fmt.Sprintf("节点名 %q 重复", name))
		}
		seen[name] = struct{}{}
		if !model.IsValidNodeType(in.NodeType) {
			return nil, errx.Validation(fmt.Sprintf("节点 %q 的类型 %q 非法（仅支持 %s）", name, in.NodeType, strings.Join(allNodeTypes, "/")))
		}
		// S8 特性开关：关闭 ssh_deploy 时禁止新建该类节点（已有存量节点允许原样保留编辑其他节点）
		if in.NodeType == model.NodeTypeSSHDeploy && s.sshDeployDisabled {
			if _, existed := oldByName[name]; !existed {
				return nil, errx.Forbidden("SSH 主机部署节点为实验性能力，当前环境未启用（SSH_DEPLOY_ENABLED=false）")
			}
		}
		// 依赖去空去重保序：画布重复连线不应造成脏数据
		deps := make([]string, 0, len(in.DependsOn))
		depSeen := make(map[string]struct{}, len(in.DependsOn))
		for _, dep := range in.DependsOn {
			dep = strings.TrimSpace(dep)
			if dep == "" {
				continue
			}
			if _, dup := depSeen[dep]; dup {
				continue
			}
			depSeen[dep] = struct{}{}
			deps = append(deps, dep)
		}
		def := &model.PipelineNode{
			PipelineID:     pipelineID,
			NodeName:       name,
			NodeType:       in.NodeType,
			Config:         in.Config,
			DependsOn:      model.StringSlice(deps),
			TimeoutSeconds: in.TimeoutSeconds,
		}
		if in.PositionX != nil {
			x := int(*in.PositionX)
			def.PositionX = &x
		}
		if in.PositionY != nil {
			y := int(*in.PositionY)
			def.PositionY = &y
		}
		if def.Config == nil {
			def.Config = model.JSONMap{}
		}
		// 敏感键写路径：掩码值回退库中原值（同名节点不存在时回退空串）
		restoreSensitiveConfig(def.Config, oldByName[name])
		if def.NodeType == model.NodeTypeBuildKit {
			if err := s.validateBuildKitNodeConfig(ctx, name, def.Config); err != nil {
				return nil, err
			}
		}
		if def.NodeType == model.NodeTypeArgoCDDeploy && lockedEnvName != "" {
			if lockedEnv != nil && lockedEnv.IsHost() {
				return nil, errx.Validation(fmt.Sprintf("节点 %q 为 ArgoCD 部署节点，不能用于 Docker 主机环境 %q", name, lockedEnvName))
			}
			if targetEnv, _ := def.Config["env_name"].(string); strings.TrimSpace(targetEnv) != "" && strings.TrimSpace(targetEnv) != lockedEnvName {
				return nil, errx.Validation(fmt.Sprintf("节点 %q 的目标环境 %q 与该流水线绑定环境 %q 不一致", name, strings.TrimSpace(targetEnv), lockedEnvName))
			}
		}
		if def.NodeType == model.NodeTypeSSHDeploy {
			if err := s.validateSSHDeployNodeConfig(ctx, name, def.Config, lockedEnv); err != nil {
				return nil, err
			}
		}
		defs = append(defs, def)
	}
	// 拓扑校验与引擎执行共用同一实现：保存合法 ⇔ 触发可执行
	if _, err := pipeline.BuildGraph(defs); err != nil {
		return nil, errx.Validation("流水线编排非法: " + err.Error())
	}
	if err := s.pipelines.ReplaceNodes(ctx, pipelineID, defs); err != nil {
		return nil, err
	}
	saved, err := s.pipelines.FindNodesByPipeline(ctx, pipelineID)
	if err != nil {
		return nil, err
	}
	for _, n := range saved {
		maskSensitiveConfig(n.Config, n.NodeType)
	}
	return &SaveNodesResult{
		Nodes:     saved,
		UpdatedAt: latestNodeUpdatedAt(saved),
		Warnings:  collectVarWarnings(defs, dag.Variables),
	}, nil
}

// RunNodeView 运行节点视图：运行时行 + 定义侧的 depends_on 与画布坐标，
// 前端单次请求即可初始化运行画布（节点、连线、布局）
type RunNodeView struct {
	model.PipelineRunNode
	// DependsOn 定义侧依赖（按 node_id 关联；定义已被编辑对不上时回退按名匹配，
	// 仍对不上为 nil——前端回退自动布局）
	DependsOn model.StringSlice `json:"depends_on"`
	PositionX *int              `json:"position_x"`
	PositionY *int              `json:"position_y"`
}

// GetRunNodeViews 运行节点视图查询：run 存在性校验 + 运行节点行 + 定义关联。
// run_nodes 为空（DAG 触发前/非 DAG 运行）返回空数组而非 404
func (s *PipelineService) GetRunNodeViews(ctx context.Context, runID string) ([]RunNodeView, error) {
	run, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNotFound) {
			return nil, errx.NotFound("流水线运行记录不存在")
		}
		return nil, err
	}
	runNodes, err := s.pipelines.FindRunNodesByRun(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	defs, err := s.pipelines.FindNodesByPipeline(ctx, run.PipelineID)
	if err != nil {
		return nil, err
	}
	// 定义索引：node_id 优先（运行时快照的精确锚点），同名回退（定义被全量重排后 ID 变更的历史运行）
	byID := make(map[string]*model.PipelineNode, len(defs))
	byName := make(map[string]*model.PipelineNode, len(defs))
	for _, def := range defs {
		byID[def.ID] = def
		byName[def.NodeName] = def
	}
	views := make([]RunNodeView, 0, len(runNodes))
	for _, rn := range runNodes {
		view := RunNodeView{PipelineRunNode: rn}
		// 运行视图与编辑器同策略：config 快照敏感键掩码后出接口
		maskSensitiveConfig(view.ConfigSnapshot, view.NodeType)
		def := byID[rn.NodeID]
		if def == nil {
			def = byName[rn.NodeName]
		}
		if def != nil {
			view.PositionX = def.PositionX
			view.PositionY = def.PositionY
		}
		// 依赖边优先取运行时冻结快照：运行后编辑定义（改连线）不得改写历史运行画布；
		// nil 为迁移前历史行才回退定义侧（非 nil 空数组即真实根节点，不可当缺失）
		if rn.DependsOnSnapshot != nil {
			view.DependsOn = *rn.DependsOnSnapshot
		} else if def != nil {
			view.DependsOn = def.DependsOn
		}
		views = append(views, view)
	}
	return views, nil
}

// GetRunNode 定位单个运行节点（节点日志 WS 用）；不存在返回 NotFound
func (s *PipelineService) GetRunNode(ctx context.Context, nodeRunID string) (*model.PipelineRunNode, error) {
	node, err := s.pipelines.FindRunNodeByID(ctx, nodeRunID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.NotFound("运行节点不存在")
		}
		return nil, err
	}
	return node, nil
}

// parseConfigStringList 严格解析节点 config 中的字符串列表字段（支持 JSON 字符串数组或逗号分隔串）。
func parseConfigStringList(cfg model.JSONMap, key, nodeName string) ([]string, error) {
	raw, ok := cfg[key]
	if !ok || raw == nil {
		return nil, nil
	}
	switch v := raw.(type) {
	case string:
		return splitIDs(v), nil
	case []string:
		return splitIDs(strings.Join(v, ",")), nil
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			str, isStr := item.(string)
			if !isStr {
				return nil, errx.Validation(fmt.Sprintf("节点 %q 的 %s 元素需为字符串", nodeName, key))
			}
			parts = append(parts, str)
		}
		return splitIDs(strings.Join(parts, ",")), nil
	default:
		return nil, errx.Validation(fmt.Sprintf("节点 %q 的 %s 格式非法", nodeName, key))
	}
}

// extractConfigStringList 宽松提取节点 config 中的字符串列表（忽略非法元素，用于只读读取路径）。
func extractConfigStringList(cfg model.JSONMap, key string) []string {
	raw, ok := cfg[key]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []string:
		return splitIDs(strings.Join(v, ","))
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case string:
		return splitIDs(v)
	default:
		return nil
	}
}

// validateBuildKitNodeConfig 校验 DAG buildkit 节点级构建配置（S2-C）：
//   - context_dir 禁止包含 .. 路径段（防止逃逸 /workspace）；
//   - build_credential_ids（支持 JSON 字符串数组或逗号分隔串）需全部存在且未软删。
func (s *PipelineService) validateBuildKitNodeConfig(ctx context.Context, nodeName string, cfg model.JSONMap) error {
	if rawDir, ok := cfg["context_dir"]; ok && rawDir != nil {
		dirStr, isStr := rawDir.(string)
		if !isStr {
			return errx.Validation(fmt.Sprintf("节点 %q 的 context_dir 需为字符串", nodeName))
		}
		for _, seg := range strings.FieldsFunc(strings.TrimSpace(dirStr), func(r rune) bool { return r == '/' || r == '\\' }) {
			if seg == ".." {
				return errx.Validation(fmt.Sprintf("节点 %q 的构建上下文目录不允许包含 .. 路径段", nodeName))
			}
		}
	}
	ids, err := parseConfigStringList(cfg, "build_credential_ids", nodeName)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	return s.validateBuildCredentialIDs(ctx, ids)
}

// validateSSHDeployNodeConfig 校验 ssh_deploy 节点的环境隔离与 host_ids 引用：
// 1) K8s/GitOps 绑定环境禁止编排 ssh_deploy 节点（与 argocd_deploy 禁止用于主机环境对称）；
// 2) 引用全局主机池 host_ids 必须绑定主机型环境且全部命中该环境的 host_tags 允许范围，防止跨环境越权部署到生产主机。
func (s *PipelineService) validateSSHDeployNodeConfig(ctx context.Context, nodeName string, cfg model.JSONMap, lockedEnv *model.Environment) error {
	if lockedEnv != nil && !lockedEnv.IsHost() {
		return errx.Validation(fmt.Sprintf("节点 %q 为 SSH 部署节点，不能用于 K8s 环境 %q", nodeName, lockedEnv.Name))
	}
	ids, err := parseConfigStringList(cfg, "host_ids", nodeName)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	if lockedEnv == nil || !lockedEnv.IsHost() {
		return errx.Validation(fmt.Sprintf("节点 %q 引用了部署主机池（host_ids），仅允许在 Docker 主机环境流水线中使用", nodeName))
	}
	if s.deployHosts == nil {
		return errx.ServiceUnavailable("部署主机服务未配置")
	}
	loaded, err := s.deployHosts.FindByIDsSummary(ctx, ids)
	if err != nil {
		return err
	}
	byID := make(map[string]model.DeployHost, len(loaded))
	for _, h := range loaded {
		byID[h.ID] = h
	}
	allowedTags := lockedEnv.HostTags
	for _, id := range ids {
		h, exists := byID[id]
		if !exists {
			return errx.Validation(fmt.Sprintf("节点 %q 引用的部署主机不存在或已删除（%s）", nodeName, id))
		}
		if !h.MatchesEnvTags(allowedTags) {
			return errx.Validation(fmt.Sprintf("节点 %q 引用的主机 %q 不在环境 %q 允许的标签范围内", nodeName, h.Name, lockedEnv.Name))
		}
	}
	return nil
}
