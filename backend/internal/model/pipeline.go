package model

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

const (
	PipelineRunStatusPending = "pending"
	PipelineRunStatusRunning = "running"
	PipelineRunStatusSuccess = "success"
	PipelineRunStatusFailed  = "failed"
	PipelineRunStatusAborted = "aborted"
)

// 构建引擎类型（pipelines.provider / pipeline_runs.provider）
const (
	PipelineProviderJenkins = "jenkins"
	PipelineProviderNative  = "native"
	PipelineProviderDAG     = "dag"
)

// IsTerminalPipelineStatus 终态运行才可发布完成事件。
func IsTerminalPipelineStatus(status string) bool {
	switch status {
	case PipelineRunStatusSuccess, PipelineRunStatusFailed, PipelineRunStatusAborted:
		return true
	}
	return false
}

func IsValidPipelineProvider(p string) bool {
	switch p {
	case PipelineProviderJenkins, PipelineProviderNative, PipelineProviderDAG:
		return true
	}
	return false
}

// DAG 节点类型（pipeline_nodes.node_type），与 pipeline/executors 的执行器注册一致
const (
	NodeTypeShell         = "shell"          // 通用脚本节点（单容器 K8s Job，主容器 main）
	NodeTypeBuildKit      = "buildkit"       // 镜像构建节点（复用 native 构建链路，git-clone → buildkit 两容器）
	NodeTypeArgoCDDeploy  = "argocd_deploy"  // 部署节点（走部署记录链路，无 K8s Job 日志流）
	NodeTypeSSHDeploy     = "ssh_deploy"     // SSH 部署节点（K8s Job 内 ssh 客户端连目标机 docker 部署）
	NodeTypeGitClone      = "git_clone"      // 源码克隆节点（clone 后打包经对象存储中转给下游构建）
	NodeTypeNotify        = "notify"         // 消息通知节点（进程内 Webhook POST，无 K8s Job）
	NodeTypeApproval      = "approval"       // 人工审批节点（阻塞轮询审批单，支持重启重放）
	NodeTypeJavaCompile   = "java_compile"   // Java 源码编译与可选 CodeQL 数据库无侵入采集节点
	NodeTypeMurphySecScan = "murphysec_scan" // 墨菲安全开源组件 SCA 依赖漏洞扫描节点
	NodeTypeCodeQLScan    = "codeql_scan"    // CodeQL 深度代码安全扫描与 MonkeyCode AI 审计任务节点
	NodeTypeSonarQubeScan = "sonarqube_scan" // SonarQube 代码质量与技术债分析节点
)

// IsValidNodeType 校验节点类型合法性（编排保存时的白名单）
func IsValidNodeType(t string) bool {
	switch t {
	case NodeTypeShell, NodeTypeBuildKit, NodeTypeArgoCDDeploy, NodeTypeSSHDeploy,
		NodeTypeGitClone, NodeTypeNotify, NodeTypeApproval,
		NodeTypeJavaCompile, NodeTypeMurphySecScan, NodeTypeCodeQLScan, NodeTypeSonarQubeScan:
		return true
	}
	return false
}

// IsSecurityScanNodeType 判断是否为安全与代码质量扫描节点（支持条件直通跳过与投产后异步抢占）
func IsSecurityScanNodeType(t string) bool {
	switch t {
	case NodeTypeMurphySecScan, NodeTypeCodeQLScan, NodeTypeSonarQubeScan:
		return true
	}
	return false
}

// DAG 节点运行状态（pipeline_run_nodes.status）
const (
	NodeStatusPending = "pending"
	NodeStatusRunning = "running"
	NodeStatusSuccess = "success"
	NodeStatusWarning = "warning" // 旁路告警终态（对齐 Jenkins UNSTABLE：保留产出并放行下游，不触发 fail-fast）
	NodeStatusFailed  = "failed"
	NodeStatusSkipped = "skipped"
	NodeStatusAborted = "aborted"
)

// JSONMap 任意结构 JSONB 集合：节点 config / 节点 outputs / 流水线 variables 使用
type JSONMap map[string]any

func (m JSONMap) Value() (driver.Value, error) {
	if m == nil {
		return "{}", nil
	}
	buf, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return string(buf), nil
}

func (m *JSONMap) Scan(value any) error {
	if value == nil {
		*m = JSONMap{}
		return nil
	}
	var bytes []byte
	switch v := value.(type) {
	case []byte:
		bytes = v
	case string:
		bytes = []byte(v)
	default:
		return fmt.Errorf("无法将 %T 解析为 JSON 映射", value)
	}
	if len(bytes) == 0 {
		*m = JSONMap{}
		return nil
	}
	return json.Unmarshal(bytes, m)
}

// StringSlice 字符串数组 JSONB：pipeline_nodes.depends_on 使用
type StringSlice []string

func (s StringSlice) Value() (driver.Value, error) {
	if s == nil {
		return "[]", nil
	}
	buf, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	return string(buf), nil
}

func (s *StringSlice) Scan(value any) error {
	if value == nil {
		*s = StringSlice{}
		return nil
	}
	var bytes []byte
	switch v := value.(type) {
	case []byte:
		bytes = v
	case string:
		bytes = []byte(v)
	default:
		return fmt.Errorf("无法将 %T 解析为字符串数组", value)
	}
	if len(bytes) == 0 {
		*s = StringSlice{}
		return nil
	}
	return json.Unmarshal(bytes, s)
}

// ParamMap 以 JSONB 形式存放在 Postgres 中的字符串参数集合
type ParamMap map[string]string

func (p ParamMap) Value() (driver.Value, error) {
	if p == nil {
		return "{}", nil
	}
	buf, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	return string(buf), nil
}

func (p *ParamMap) Scan(value any) error {
	if value == nil {
		*p = ParamMap{}
		return nil
	}
	var bytes []byte
	switch v := value.(type) {
	case []byte:
		bytes = v
	case string:
		bytes = []byte(v)
	default:
		return fmt.Errorf("无法将 %T 解析为参数映射", value)
	}
	if len(bytes) == 0 {
		*p = ParamMap{}
		return nil
	}
	return json.Unmarshal(bytes, p)
}

type Pipeline struct {
	ID            string `gorm:"primaryKey;type:uuid" json:"id"`
	ApplicationID string `gorm:"column:application_id;type:uuid;not null;index" json:"application_id"`
	// EnvironmentID 流水线归属环境（空为兼容历史未选环境记录；按 application_id × environment_id 独立隔离）
	EnvironmentID *string  `gorm:"column:environment_id;type:uuid;index" json:"environment_id,omitempty"`
	JenkinsJob    string   `gorm:"column:jenkins_job_name;size:255;not null" json:"jenkins_job_name"`
	JenkinsParams ParamMap `gorm:"column:jenkins_params;type:jsonb;default:'{}'" json:"jenkins_params"`
	// Provider 构建引擎选型：jenkins / native / dag（见 PipelineProviderJenkins 等常量）
	Provider string `gorm:"column:provider;size:20;not null;default:jenkins" json:"provider"`
	// NativeConfig native 引擎私有配置（context_dir、build_args 等），空对象即全默认
	NativeConfig ParamMap `gorm:"column:native_config;type:jsonb;default:'{}'" json:"native_config"`
	// Variables DAG 流水线全局变量：节点 Variables 的基底（触发参数与上游 outputs 依次覆盖）
	Variables JSONMap `gorm:"column:variables;type:jsonb;default:'{}'" json:"variables"`
	// SourceTemplateID/SourceTemplateVersion 套用 DAG 模板时的溯源信息（快照复制，不随模板升级自动覆盖）
	SourceTemplateID      *string        `gorm:"column:source_template_id;type:uuid" json:"source_template_id,omitempty"`
	SourceTemplateVersion *int           `gorm:"column:source_template_version" json:"source_template_version,omitempty"`
	AutoTrigger           bool           `gorm:"column:auto_trigger;default:false" json:"auto_trigger"`
	AutoTriggerTag        bool           `gorm:"column:auto_trigger_tag;not null;default:false" json:"auto_trigger_tag"`
	TagFilter             string         `gorm:"column:tag_filter;size:128;not null;default:''" json:"tag_filter,omitempty"`
	WatchPaths            StringList     `gorm:"column:watch_paths;type:jsonb;not null;default:'[]'" json:"watch_paths,omitempty"`
	CreatedAt             time.Time      `json:"created_at"`
	UpdatedAt             time.Time      `json:"updated_at"`
	DeletedAt             gorm.DeletedAt `gorm:"index" json:"-"`

	Application *Application `gorm:"foreignKey:ApplicationID" json:"application,omitempty"`
}

// EnvID 返回流水线绑定的环境 ID（未绑定返回空串）
func (p *Pipeline) EnvID() string {
	if p == nil || p.EnvironmentID == nil {
		return ""
	}
	return strings.TrimSpace(*p.EnvironmentID)
}

func (p *Pipeline) BeforeCreate(tx *gorm.DB) error {
	if p.ID == "" {
		p.ID = NewUUID()
	}
	if p.JenkinsParams == nil {
		p.JenkinsParams = ParamMap{}
	}
	if p.Provider == "" {
		p.Provider = PipelineProviderJenkins
	}
	if p.NativeConfig == nil {
		p.NativeConfig = ParamMap{}
	}
	if p.Variables == nil {
		p.Variables = JSONMap{}
	}
	if p.WatchPaths == nil {
		p.WatchPaths = StringSliceToList(nil)
	}
	return nil
}

func StringSliceToList(in []string) StringList {
	if in == nil {
		return StringList{}
	}
	return StringList(in)
}

// PipelineNode DAG 节点定义：一条流水线的编排骨架（活数据，可反复编辑）
type PipelineNode struct {
	ID         string `gorm:"primaryKey;type:uuid" json:"id"`
	PipelineID string `gorm:"column:pipeline_id;type:uuid;not null;uniqueIndex:uk_pipeline_nodes,priority:1;index" json:"pipeline_id"`
	NodeName   string `gorm:"column:node_name;size:64;not null;uniqueIndex:uk_pipeline_nodes,priority:2" json:"node_name"`
	NodeType   string `gorm:"column:node_type;size:32;not null" json:"node_type"`
	// Config 节点类型私有参数（镜像、命令、目标环境等），结构由 node_type 决定
	Config JSONMap `gorm:"column:config;type:jsonb;default:'{}'" json:"config"`
	// DependsOn 前置节点 node_name 数组；[] 即根节点，可立即调度
	DependsOn      StringSlice `gorm:"column:depends_on;type:jsonb;default:'[]'" json:"depends_on"`
	TimeoutSeconds *int        `gorm:"column:timeout_seconds" json:"timeout_seconds,omitempty"`
	PositionX      *int        `gorm:"column:position_x" json:"position_x,omitempty"`
	PositionY      *int        `gorm:"column:position_y" json:"position_y,omitempty"`
	// Archived 编排保存时被运行节点外键引用而无法物理删除的行置 true：
	// 执行链路与画布视图一律过滤，仅为保持 pipeline_run_nodes.node_id 外键完整
	Archived  bool      `gorm:"column:archived;not null;default:false" json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	Pipeline *Pipeline `gorm:"foreignKey:PipelineID" json:"pipeline,omitempty"`
}

func (n *PipelineNode) BeforeCreate(tx *gorm.DB) error {
	if n.ID == "" {
		n.ID = NewUUID()
	}
	if n.Config == nil {
		n.Config = JSONMap{}
	}
	if n.DependsOn == nil {
		n.DependsOn = StringSlice{}
	}
	if err := EncryptConfigSecrets(n.Config); err != nil {
		return err
	}
	return nil
}

// BeforeUpdate 对象路径保存（Save/Updates 结构体）时加密敏感键；
// config 内 password/private_key 与 PipelineRunNode.ConfigSnapshot 共用同一 helper
func (n *PipelineNode) BeforeUpdate(tx *gorm.DB) error {
	return EncryptConfigSecrets(n.Config)
}

// AfterFind 读取路径解密敏感键：历史明文（无 enc:v1: 前缀）原样返回，
// executor 与画布视图拿到的是明文，出接口掩码由 service 层负责
func (n *PipelineNode) AfterFind(tx *gorm.DB) error {
	return DecryptConfigSecrets(n.Config)
}

// PipelineRunNode 运行时节点状态（死数据）：name/type/config 冗余快照，
// 保证运行期间编辑节点定义不影响进行中运行与历史回看
type PipelineRunNode struct {
	ID       string `gorm:"primaryKey;type:uuid" json:"id"`
	RunID    string `gorm:"column:run_id;type:uuid;not null;uniqueIndex:uk_pipeline_run_nodes_run_node,priority:1;index" json:"run_id"`
	NodeID   string `gorm:"column:node_id;type:uuid;not null" json:"node_id"`
	NodeName string `gorm:"column:node_name;size:64;not null;uniqueIndex:uk_pipeline_run_nodes_run_node,priority:2" json:"node_name"`
	NodeType string `gorm:"column:node_type;size:32;not null" json:"node_type"`
	// ConfigSnapshot 节点类型私有参数快照（与 def.Config 脱离引用的克隆）
	ConfigSnapshot JSONMap `gorm:"column:config_snapshot;type:jsonb;default:'{}'" json:"config_snapshot"`
	// DependsOnSnapshot 前置依赖快照（node_name 数组）：随首次加载与 config 一并冻结，
	// 恢复重放不再读活定义。nil = 迁移前历史行（无快照，重放回退定义行）；
	// 非 nil（含空数组）= 触发时的真实依赖，空数组即快照声明「根节点」，不可当缺失处理
	DependsOnSnapshot *StringSlice `gorm:"column:depends_on;type:jsonb" json:"depends_on_snapshot,omitempty"`
	// TimeoutSecondsSnapshot 单节点超时快照；NULL 语义以 DependsOnSnapshot 是否为 nil
	// 判行级快照代次（本列为 nil 只表示「快照声明无超时」或「历史行」，由读端区分）
	TimeoutSecondsSnapshot *int `gorm:"column:timeout_seconds" json:"timeout_seconds_snapshot,omitempty"`
	// Status 节点状态：pending/running/success/failed/skipped/aborted（见 NodeStatus* 常量）
	Status      string `gorm:"size:20;not null;default:pending;index" json:"status"`
	ExternalRef string `gorm:"column:external_ref;size:255;not null;default:''" json:"external_ref"`
	// Attempt 节点执行代次：失败重试重置节点时 +1（PrepareRunRetry）。
	// 部署幂等键 dag:<node_run_id>:<attempt> 凭它区分重试——重跑生成新键，
	// 不复用上一代的失败部署；恢复重放（进程重启）不改代次，幂等键稳定可查回
	Attempt         int        `gorm:"column:attempt;not null;default:0" json:"attempt"`
	StartedAt       *time.Time `gorm:"column:started_at" json:"started_at"`
	FinishedAt      *time.Time `gorm:"column:finished_at" json:"finished_at"`
	DurationSeconds *int       `gorm:"column:duration_seconds" json:"duration_seconds"`
	LogSnapshot     *string    `gorm:"column:log_snapshot;type:text" json:"-"`
	// FailureDetail 失败诊断，结构复用 pipeline_runs.failure_detail
	FailureDetail *FailureDetail `gorm:"column:failure_detail;type:jsonb" json:"failure_detail,omitempty"`
	// Outputs 节点产出（如 IMAGE_REF），调度后继前合并进其 Variables
	Outputs   JSONMap   `gorm:"column:outputs;type:jsonb;default:'{}'" json:"outputs"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	Run  *PipelineRun  `gorm:"foreignKey:RunID" json:"-"`
	Node *PipelineNode `gorm:"foreignKey:NodeID" json:"-"`
}

func (n *PipelineRunNode) BeforeCreate(tx *gorm.DB) error {
	if n.ID == "" {
		n.ID = NewUUID()
	}
	if n.Status == "" {
		n.Status = NodeStatusPending
	}
	if n.ConfigSnapshot == nil {
		n.ConfigSnapshot = JSONMap{}
	}
	if n.Outputs == nil {
		n.Outputs = JSONMap{}
	}
	// 快照来源为节点定义（已由 AfterFind 解密的明文 config），落库前同样加密
	if err := EncryptConfigSecrets(n.ConfigSnapshot); err != nil {
		return err
	}
	return nil
}

// BuildImageReservation survives run history pruning so a previously pushed tag is never reissued.
type BuildImageReservation struct {
	ImageRef     string  `gorm:"column:image_ref;type:text;primaryKey"`
	NodeRunID    *string `gorm:"column:node_run_id;type:uuid;uniqueIndex:ux_build_image_reservation_attempt"`
	Attempt      *int    `gorm:"column:attempt;uniqueIndex:ux_build_image_reservation_attempt"`
	RequestedRef *string `gorm:"column:requested_ref;type:text;index:idx_build_image_reservation_requested"`
	Ordinal      *int    `gorm:"column:ordinal;index:idx_build_image_reservation_requested"`
}

// AfterFind 读取路径解密快照敏感键：LoadRunGraph（executor 消费 config）与
// 运行视图查询拿到明文，运行视图出接口掩码由 service 层负责
func (n *PipelineRunNode) AfterFind(tx *gorm.DB) error {
	return DecryptConfigSecrets(n.ConfigSnapshot)
}

// 失败原因来源：jenkins=上游原文提取；platform=平台推断（证据不足时不冒充上游原文）
const (
	SourceJenkins  = "jenkins"
	SourcePlatform = "platform"
)

// FailureDetail 构建失败诊断：终态落库后随记录持久化，
// 刷新页面、平台重启或 Jenkins 离线后仍可回看当时原因
type FailureDetail struct {
	Stage          string    `json:"stage"`                     // 失败阶段（如“提交构建请求，尚未获得构建号”）
	Category       string    `json:"category"`                  // params/auth/forbidden/not_found/server/network/timeout 等
	Summary        string    `json:"summary"`                   // 简短原因（脱敏后）
	Evidence       string    `json:"evidence,omitempty"`        // 错误证据摘要（脱敏后，≤8KB）
	Suggestion     string    `json:"suggestion,omitempty"`      // 处理建议
	UpstreamStatus int       `json:"upstream_status,omitempty"` // 上游 HTTP 状态码
	Method         string    `json:"method,omitempty"`          // 请求方法
	Path           string    `json:"path,omitempty"`            // 请求路径
	RequestID      string    `json:"request_id,omitempty"`      // 触发请求的追踪 ID
	Source         string    `json:"source"`                    // jenkins / platform
	Truncated      bool      `json:"truncated,omitempty"`       // 证据正文是否被截断
	OccurredAt     time.Time `json:"occurred_at"`               // 失败发生时间
}

func (f FailureDetail) Value() (driver.Value, error) {
	buf, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	return string(buf), nil
}

func (f *FailureDetail) Scan(value any) error {
	if value == nil {
		*f = FailureDetail{}
		return nil
	}
	var bytes []byte
	switch v := value.(type) {
	case []byte:
		bytes = v
	case string:
		bytes = []byte(v)
	default:
		return fmt.Errorf("无法将 %T 解析为失败详情", value)
	}
	if len(bytes) == 0 {
		*f = FailureDetail{}
		return nil
	}
	return json.Unmarshal(bytes, f)
}

// FormatLines 将诊断信息格式化为日志行：无对应字段时不输出空行；
// 平台推断的摘要标注 [推断原因]，与 Jenkins 原文（[Jenkins 原因]）区分
func (f *FailureDetail) FormatLines(runID string, jobName string) []string {
	lines := []string{}
	appendLine := func(prefix, value string) {
		if value != "" {
			lines = append(lines, prefix+" "+value)
		}
	}
	appendLine("[失败原因]", f.Summary)
	appendLine("[失败阶段]", f.Stage)
	appendLine("[任务名称]", jobName)
	switch f.Source {
	case SourceJenkins:
		appendLine("[原因来源]", "Jenkins 原文")
	default:
		appendLine("[原因来源]", "平台推断")
	}
	if f.Method != "" && f.Path != "" {
		appendLine("[请求信息]", f.Method+" "+f.Path)
	}
	if f.UpstreamStatus > 0 {
		appendLine("[返回状态]", fmt.Sprintf("HTTP %d", f.UpstreamStatus))
	}
	switch {
	case f.Source == SourceJenkins:
		appendLine("[Jenkins 原因]", f.Evidence)
	case f.Evidence != "":
		appendLine("[推断原因]", f.Evidence)
	}
	appendLine("[处理建议]", f.Suggestion)
	if f.Truncated {
		appendLine("[证据截断]", "错误正文超过上限，仅保留摘要")
	}
	trace := ""
	if f.RequestID != "" {
		trace = "request_id=" + f.RequestID
	}
	if runID != "" {
		if trace != "" {
			trace += " "
		}
		trace += "run_id=" + runID
	}
	appendLine("[追踪编号]", trace)
	return lines
}

type PipelineRun struct {
	ID         string `gorm:"primaryKey;type:uuid" json:"id"`
	PipelineID string `gorm:"column:pipeline_id;type:uuid;not null;index" json:"pipeline_id"`
	// ApplicationName 触发时的应用名快照：应用/流水线删除后历史构建仍可读；
	// 迁移前旧记录由 migrations/0069 按现存应用回填
	ApplicationName string `gorm:"column:application_name;size:255;not null;default:''" json:"application_name"`
	JenkinsBuildID  int    `gorm:"column:jenkins_build_id;default:0" json:"jenkins_build_id"`
	// Provider 触发时的引擎快照：引擎切换后历史记录仍按原引擎解释（回看日志、恢复轮询）
	Provider string `gorm:"column:provider;size:20;not null;default:jenkins" json:"provider"`
	// ExternalRef 引擎侧外部引用：native 存 namespace/job-name，jenkins 为空串
	ExternalRef     string     `gorm:"column:external_ref;size:255;not null;default:''" json:"external_ref"`
	Status          string     `gorm:"size:50;not null;default:pending;index" json:"status"`
	TriggeredBy     string     `gorm:"column:triggered_by;size:255" json:"triggered_by"`
	Parameters      ParamMap   `gorm:"column:parameters;type:jsonb" json:"parameters"`
	StartedAt       *time.Time `gorm:"column:started_at" json:"started_at"`
	FinishedAt      *time.Time `gorm:"column:finished_at" json:"finished_at"`
	DurationSeconds *int       `gorm:"column:duration_seconds" json:"duration_seconds"`
	LogSnapshot     *string    `gorm:"column:log_snapshot;type:text" json:"-"`
	// FailureDetail 失败诊断（触发失败/轮询超时等无日志场景的原因回看）
	FailureDetail *FailureDetail `gorm:"column:failure_detail;type:jsonb" json:"failure_detail,omitempty"`
	// EnvironmentIDs 目标环境快照（migrations/0071）：触发时按编排定义 argocd_deploy
	// 节点的 env_name 解析为环境 ID 定死，环境改名不影响历史 run 归属；流水线 tab
	// 环境过滤据此在部署执行前即可归属 run。纯构建 run（无部署节点）为 NULL
	EnvironmentIDs StringList `gorm:"column:environment_ids;type:jsonb" json:"environment_ids,omitempty"`
	// DAG 租约三列（migrations/0053）：单执行者约束。lease_owner 空串/租约过期 = 可认领；
	// 认领/续租/过期判断一律用数据库 now()，这些字段仅供读回展示与测试断言
	LeaseOwner      string     `gorm:"column:lease_owner;size:80" json:"-"`
	LeaseGeneration int64      `gorm:"column:lease_generation;not null;default:0" json:"-"`
	LeaseExpiresAt  *time.Time `gorm:"column:lease_expires_at" json:"-"`
	// CancelRequested 跨副本取消请求：落库后由 owner 副本心跳观察收敛 aborted，
	// 消费（FinishRun 落终态）时清回 false
	CancelRequested bool `gorm:"column:cancel_requested;not null;default:false" json:"-"`
	// HasWarning / WarningCount DAG 运行是否存在 warning（UNSTABLE 旁路安全告警）终态节点及其计数（migrations/0090）
	HasWarning   bool `gorm:"column:has_warning;not null;default:false" json:"has_warning"`
	WarningCount int  `gorm:"column:warning_count;not null;default:0" json:"warning_count"`
	// 构建创建时间：构建列表按时间倒序，索引对齐 migrations/0019
	CreatedAt time.Time `gorm:"index:idx_pipeline_runs_created_at,sort:desc" json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	Pipeline *Pipeline `gorm:"foreignKey:PipelineID" json:"pipeline,omitempty"`
}

func (r *PipelineRun) BeforeCreate(tx *gorm.DB) error {
	if r.ID == "" {
		r.ID = NewUUID()
	}
	if r.Status == "" {
		r.Status = PipelineRunStatusPending
	}
	if r.Provider == "" {
		r.Provider = PipelineProviderJenkins
	}
	return nil
}

// PipelineApproval 以轮次隔离裁决；-1 表示旧数据无法证明裁决属于当前轮次。
type PipelineApproval struct {
	ID        string `gorm:"primaryKey;type:uuid" json:"id"`
	RunID     string `gorm:"column:run_id;type:uuid;not null;index" json:"run_id"`
	NodeRunID string `gorm:"column:node_run_id;type:uuid;not null;uniqueIndex:uk_pipeline_approvals_node_run" json:"node_run_id"`
	Attempt   int    `gorm:"column:attempt;not null;default:0" json:"attempt"`
	// Status 复用部署审批状态常量：pending/approved/rejected/expired
	Status     string     `gorm:"size:20;not null;default:pending;index" json:"status"`
	Approvers  StringList `gorm:"column:approvers;type:jsonb;not null" json:"approvers"`
	ApprovedBy *string    `gorm:"column:approved_by;size:255" json:"approved_by"`
	RejectedBy *string    `gorm:"column:rejected_by;size:255" json:"rejected_by"`
	Comment    *string    `gorm:"column:comment;type:text" json:"comment"`
	ExpiresAt  time.Time  `gorm:"column:expires_at;not null" json:"expires_at"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// TableName 固定物理表名与 migrations/0044 一致
func (PipelineApproval) TableName() string { return "pipeline_approvals" }

func (a *PipelineApproval) BeforeCreate(tx *gorm.DB) error {
	if a.ID == "" {
		a.ID = NewUUID()
	}
	if a.Status == "" {
		a.Status = ApprovalStatusPending
	}
	return nil
}
