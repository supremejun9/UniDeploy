package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// auditRoute 审计动作映射：写操作路由模板 → (动作, 资源类型)。
// 未命中的路由不审计（只读接口不产生审计事件）
//
// 维护约定：router.go 新增写路由（POST/PUT/DELETE）时必须同步本表，
// 否则该路由静默脱离审计。键为 "METHOD " + gin 注册模板（:param 风格），
// 与 c.FullPath() 精确匹配；:id 资源 ID 自动提取，:itemID 等其他参数见 Audit 内 fallback。
// 最近与 router.go 对照日期：2026-10-31
var auditRoutes = map[string]struct {
	Action       string
	ResourceType string
}{
	"POST /api/v1/deployments":                            {"deployment.create", "deployment"},
	"POST /api/v1/deployments/:id/sync":                   {"deployment.sync", "deployment"},
	"POST /api/v1/deployments/:id/rollback":               {"deployment.rollback", "deployment"},
	"POST /api/v1/deployments/:id/promote":                {"deployment.promote", "deployment"},
	"POST /api/v1/deployments/:id/cancel":                 {"deployment.cancel", "deployment"},
	"POST /api/v1/deployments/:id/approval/approve":       {"approval.approve", "approval"},
	"POST /api/v1/deployments/:id/approval/reject":        {"approval.reject", "approval"},
	"POST /api/v1/environments":                           {"environment.create", "environment"},
	"PUT /api/v1/environments/:id":                        {"environment.update", "environment"},
	"DELETE /api/v1/environments/:id":                     {"environment.delete", "environment"},
	"POST /api/v1/environments/:id/test-connection":       {"environment.test", "environment"},
	"POST /api/v1/applications":                           {"application.create", "application"},
	"PUT /api/v1/applications/:id":                        {"application.update", "application"},
	"DELETE /api/v1/applications/:id":                     {"application.delete", "application"},
	"POST /api/v1/applications/:id/restart":               {"application.restart", "application"},
	"POST /api/v1/applications/:id/scale":                 {"application.scale", "application"},
	"DELETE /api/v1/applications/:id/environments/:envId": {"application.unbind_environment", "application"},
	// 项目/业务组及其成员继承授权
	"POST /api/v1/project-groups":                       {"project_group.create", "project_group"},
	"PUT /api/v1/project-groups/:id":                    {"project_group.update", "project_group"},
	"DELETE /api/v1/project-groups/:id":                 {"project_group.delete", "project_group"},
	"POST /api/v1/project-groups/:id/members":           {"project_group.add_member", "project_group"},
	"DELETE /api/v1/project-groups/:id/members/:userId": {"project_group.remove_member", "project_group"},
	// 免管字段与环境级 ArgoCD 同步策略变更直接改变漂移检测与自愈口径，须审计留痕
	"PUT /api/v1/applications/:id/takeover/ignore-fields": {"takeover.update_ignore_fields", "application"},
	"PUT /api/v1/applications/:id/gitops/sync-policy":     {"application.update_sync_policy", "application"},
	// 应用编排配置：模板渲染值与部署配置直写发布链路
	"PUT /api/v1/applications/:id/template-values":   {"application.update_template_values", "application"},
	"PUT /api/v1/applications/:id/deployment-config": {"application.update_deployment_config", "application"},
	// 按环境构建配置：镜像仓库/Dockerfile 环境化写入，影响构建推送目标
	"PUT /api/v1/applications/:id/build-config": {"application.update_build_config", "application"},
	// 接入新环境：初始化该环境 values.yaml 并登记按环境 GitOps 绑定
	"POST /api/v1/applications/:id/environments": {"application.bind_environment", "application"},
	"POST /api/v1/users":                         {"user.invite", "user"},
	"PUT /api/v1/users/:id/roles":                {"user.update_roles", "user"},
	"DELETE /api/v1/users/:id":                   {"user.delete", "user"},
	"POST /api/v1/roles":                         {"role.create", "role"},
	"PUT /api/v1/roles/:id":                      {"role.update", "role"},
	"DELETE /api/v1/roles/:id":                   {"role.delete", "role"},
	"PUT /api/v1/settings/notifications":         {"setting.update_notifications", "setting"},
	"PUT /api/v1/settings/webhooks":              {"setting.update_webhooks", "setting"},
	"PUT /api/v1/settings/ldap":                  {"setting.update_ldap", "setting"},
	"PUT /api/v1/settings/jenkins":               {"setting.update_jenkins", "setting"},
	"PUT /api/v1/settings/security-scanners":     {"setting.update_security_scanners", "setting"},
	"POST /api/v1/settings/ldap/sync":            {"setting.ldap_sync", "setting"},
	// GitLab 仓库接入配置（模板仓等，含出站凭据）
	"POST /api/v1/settings/gitlab/repos":       {"gitlab_repo.create", "gitlab_repo"},
	"PUT /api/v1/settings/gitlab/repos/:id":    {"gitlab_repo.update", "gitlab_repo"},
	"DELETE /api/v1/settings/gitlab/repos/:id": {"gitlab_repo.delete", "gitlab_repo"},
	// Native 基础镜像库（与 build-credentials 同构的 settings CUD）
	"POST /api/v1/settings/base-images":       {"base_image.create", "setting"},
	"PUT /api/v1/settings/base-images/:id":    {"base_image.update", "setting"},
	"DELETE /api/v1/settings/base-images/:id": {"base_image.delete", "setting"},
	// 平台托管 Dockerfile 模板（settings CUD，内容/参数变更升版本）
	"POST /api/v1/settings/build-templates":       {"build_template.create", "setting"},
	"PUT /api/v1/settings/build-templates/:id":    {"build_template.update", "setting"},
	"DELETE /api/v1/settings/build-templates/:id": {"build_template.delete", "setting"},
	// 全局部署主机池（SSH 凭证由 sanitizeForAudit 打码）
	"POST /api/v1/settings/deploy-hosts":          {"deploy_host.create", "deploy_host"},
	"PUT /api/v1/settings/deploy-hosts/:id":       {"deploy_host.update", "deploy_host"},
	"DELETE /api/v1/settings/deploy-hosts/:id":    {"deploy_host.delete", "deploy_host"},
	"POST /api/v1/settings/deploy-hosts/:id/test": {"deploy_host.test", "deploy_host"},
	// DAG 流水线编排模板
	"POST /api/v1/settings/pipeline-templates":                 {"pipeline_template.create", "setting"},
	"PUT /api/v1/settings/pipeline-templates/:id":              {"pipeline_template.update", "setting"},
	"DELETE /api/v1/settings/pipeline-templates/:id":           {"pipeline_template.delete", "setting"},
	"POST /api/v1/settings/pipeline-templates/:id/clone":       {"pipeline_template.clone", "setting"},
	"POST /api/v1/settings/pipeline-templates/:id/batch-apply": {"pipeline_template.batch_apply", "setting"},
	"POST /api/v1/pipelines/:id/apply-template":                {"pipeline.apply_template", "pipeline"},
	"POST /api/v1/pipelines/:id/save-as-template":              {"pipeline.save_as_template", "setting"},
	"POST /api/v1/applications/:id/docker/restart":             {"host_docker.restart", "application"},
	"POST /api/v1/applications/:id/pipeline":                   {"pipeline.configure", "pipeline"},
	"PUT /api/v1/pipelines/:id/nodes":                          {"pipeline.configure_nodes", "pipeline"},
	"POST /api/v1/pipelines/:id/build":                         {"pipeline.build", "pipeline"},
	// 流水线运行实例的编排操作
	"POST /api/v1/pipeline-runs/:id/cancel":            {"pipeline_run.cancel", "pipeline_run"},
	"POST /api/v1/pipeline-runs/:id/retry":             {"pipeline_run.retry", "pipeline_run"},
	"POST /api/v1/credentials":                         {"credential.create", "credential"},
	"PUT /api/v1/credentials/:id":                      {"credential.update", "credential"},
	"DELETE /api/v1/credentials/:id":                   {"credential.delete", "credential"},
	"POST /api/v1/credentials/:id/repush-pull-secrets": {"credential.repush_pull_secrets", "credential"},
	// Native 构建凭证（Maven/NPM/Git 私仓）生命周期
	"POST /api/v1/settings/build-credentials":       {"build_credential.create", "setting"},
	"PUT /api/v1/settings/build-credentials/:id":    {"build_credential.update", "setting"},
	"DELETE /api/v1/settings/build-credentials/:id": {"build_credential.delete", "setting"},
	// R06 审计盲区补全：登录（失败同样记录）、Pod 网络探测
	"POST /api/v1/login":                                               {"login", "auth"},
	"POST /api/v1/auth/refresh":                                        {"session.refresh", "auth"},
	"POST /api/v1/pods/:namespace/:name/network-test":                  {"pod.network_test", "pod"},
	"POST /api/v1/applications/:id/pods/:namespace/:name/network-test": {"pod.network_test", "pod"},
	"DELETE /api/v1/applications/:id/pods/:namespace/:name":            {"pod.delete", "pod"},
	// 评测 P1-2 盲区修补：改密、应用成员增删、流水线节点审批
	"PUT /api/v1/profile/password":                                     {"profile.change_password", "profile"},
	"POST /api/v1/applications/:id/members":                            {"application.add_member", "application"},
	"DELETE /api/v1/applications/:id/members/:userId":                  {"application.remove_member", "application"},
	"POST /api/v1/pipeline-runs/:id/nodes/:nodeRunId/approval/approve": {"approval.node_approve", "pipeline_approval"},
	"POST /api/v1/pipeline-runs/:id/nodes/:nodeRunId/approval/reject":  {"approval.node_reject", "pipeline_approval"},
	// R21 个人 API Token 生命周期（使用审计由认证路径首次使用记录）
	"POST /api/v1/tokens":       {"token.create", "api_token"},
	"DELETE /api/v1/tokens/:id": {"token.delete", "api_token"},
	// 存量接管：execute/retry/rollback 直写 GitOps 仓库（preview 为只读预览，不审计）
	"POST /api/v1/takeover/execute":                     {"takeover.execute", "takeover_task"},
	"POST /api/v1/dashboard/drift/backfill":             {"drift.backfill", "drift_item"},
	"POST /api/v1/dashboard/drift/ignore-fields":        {"drift.ignore_fields", "drift_item"},
	"PUT /api/v1/applications/:id/gitops/ignore-fields": {"application.update_ignore_fields", "application"},
	"POST /api/v1/takeover/tasks/:id/retry":             {"takeover.task_retry", "takeover_task"},
	"POST /api/v1/takeover/tasks/:id/sync":              {"takeover.batch_sync", "takeover_task"},
	"POST /api/v1/takeover/tasks/:id/register-failed":   {"takeover.register_failed", "takeover_task"},
	"POST /api/v1/takeover/items/:itemID/register":      {"takeover.register", "takeover_item"},
	"POST /api/v1/takeover/items/:itemID/sync":          {"takeover.sync", "takeover_item"},
	// 接管清理确认：删除集群内存量 Deployment，不可逆动作必须留痕
	"POST /api/v1/takeover/items/:itemID/confirm-cleanup": {"takeover.confirm_cleanup", "takeover_item"},
	// ssh_deploy 节点连通性探测：编辑器可直接触发集群内探测 Job，记录操作人/目标（凭证字段由 sanitizeForAudit 打码）
	"POST /api/v1/pipelines/ssh/test": {"pipeline.ssh_test", "pipeline"},
	// ArgoCD 写入确认：跳过预览直写目标环境，改变集群实际状态
	"POST /api/v1/deployments/:id/confirm-argo-write": {"deployment.confirm_argo_write", "deployment"},
	// 平台运行参数（并发上限/审批窗口/构建超时/健康分权重）热更新，影响全平台行为
	"PUT /api/v1/settings/platform": {"setting.update_platform", "setting"},
	// 制品库：仓库生命周期与制品上传/删除
	"POST /api/v1/artifact-repositories":               {"artifact_repository.create", "artifact_repository"},
	"DELETE /api/v1/artifact-repositories/:id":         {"artifact_repository.delete", "artifact_repository"},
	"POST /api/v1/artifact-repositories/:id/artifacts": {"artifact.upload", "artifact"},
	"DELETE /api/v1/artifacts/:id":                     {"artifact.delete", "artifact"},
	// SSO 身份绑定/解绑（存量账号迁移路径，issuer/subject 由 handler 经 CtxAuditDetail 补入）
	"POST /api/v1/users/:id/oauth-identity":   {"user.bind_oauth_identity", "user"},
	"DELETE /api/v1/users/:id/oauth-identity": {"user.unbind_oauth_identity", "user"},
	// Batch 3：受管配置文件（configMapGenerator）、加密业务 Secret、CronJob 触发、轻量金丝雀与多服务组合发版单
	"PUT /api/v1/applications/:id/config-files":            {"application.upsert_config_file", "application"},
	"DELETE /api/v1/applications/:id/config-files/:name":   {"application.delete_config_file", "application"},
	"POST /api/v1/applications/:id/secrets":                {"application.create_secret", "application_secret"},
	"PUT /api/v1/applications/:id/secrets/:secretId":       {"application.update_secret", "application_secret"},
	"DELETE /api/v1/applications/:id/secrets/:secretId":    {"application.delete_secret", "application_secret"},
	"POST /api/v1/applications/:id/secrets/:secretId/sync": {"application.sync_secret", "application_secret"},
	"POST /api/v1/applications/:id/cronjobs/trigger":       {"application.trigger_cronjob", "application"},
	"POST /api/v1/deployments/:id/canary/promote":          {"deployment.canary_promote", "deployment"},
	"POST /api/v1/deployments/:id/canary/abort":            {"deployment.canary_abort", "deployment"},
	"POST /api/v1/release-trains":                          {"release_train.create", "release_train"},
	"DELETE /api/v1/release-trains/:id":                    {"release_train.delete", "release_train"},
	"POST /api/v1/release-trains/:id/start":                {"release_train.start", "release_train"},
	"POST /api/v1/release-trains/:id/pause":                {"release_train.pause", "release_train"},
	"POST /api/v1/release-trains/:id/advance":              {"release_train.advance", "release_train"},
	"POST /api/v1/release-trains/:id/rollback":             {"release_train.rollback", "release_train"},
}

// auditIgnoredWriteRoutes 显式豁免审计的写路由（键与 auditRoutes 同格式）：
// 外部回调（无用户上下文，鉴权走 webhook 令牌）与无状态连通性探测
var auditIgnoredWriteRoutes = map[string]struct{}{
	"POST /api/v1/logout":                          {},
	"POST /api/v1/webhooks/argocd":                 {},
	"POST /api/v1/webhooks/jenkins":                {},
	"POST /api/v1/webhooks/git":                    {},
	"POST /api/v1/webhooks/gitops":                 {},
	"POST /api/v1/open/pipelines/callback":         {},
	"POST /api/v1/settings/ldap/test":              {},
	"POST /api/v1/settings/jenkins/test":           {},
	"POST /api/v1/settings/security-scanners/test": {},
	"POST /api/v1/settings/notifications/test":     {},
	"POST /api/v1/settings/gitlab/repos/:id/test":  {},
	"POST /api/v1/pipelines/notify/test":           {},
	"POST /api/v1/credentials/:id/test":            {},
	// 接管预览：反推 values 并干跑渲染，不写入任何目标（Git/ArgoCD/K8s）
	"POST /api/v1/takeover/preview": {},
	// 漂移回填预览：以集群反推 values 并 diff，只读不写入
	"POST /api/v1/dashboard/drift/backfill/preview": {},
	// 模板试渲染：纯函数渲染正文与 build-arg，不写入任何目标
	"POST /api/v1/settings/build-templates/:id/preview": {},
}

// ValidateAuditCoverage 启动时审计覆盖 diff：扫描全部已注册路由，
// 返回未进 auditRoutes 且未显式豁免的写路由。新增写路由忘记同步审计表时
// 启动日志即暴露，消除"注释人工同步"的漂移风险（评测 P1-2）
func ValidateAuditCoverage(routes gin.RoutesInfo) []string {
	missing := make([]string, 0)
	for _, route := range routes {
		if route.Method == http.MethodGet || route.Method == http.MethodHead || route.Method == http.MethodOptions {
			continue
		}
		key := route.Method + " " + route.Path
		if _, ok := auditRoutes[key]; ok {
			continue
		}
		if _, ok := auditIgnoredWriteRoutes[key]; ok {
			continue
		}
		missing = append(missing, key)
	}
	return missing
}

// CtxAuditDetail handler 补充的审计详情（map[string]any）：请求体之外由服务端
// 决定的关键字段（如固定取配置的 issuer），合并进 Detail，同样经敏感字段打码
const CtxAuditDetail = "audit.detail"

// redactedValue 敏感字段打码后的占位值
const redactedValue = "[REDACTED]"

// sensitiveKeyFragments 命中即打码的 JSON 键片段（不区分大小写）；
// sensitiveExactKeys 仅在键名完整等于时打码（避免 sk 等短片段误伤 task 之类的普通键）
var (
	sensitiveKeyFragments = []string{"password", "token", "secret", "kubeconfig", "private", "apikey", "api_key", "webhook_url", "access_key", "credential"}
	sensitiveExactKeys    = map[string]struct{}{"sk": {}, "ak": {}}
)

func isSensitiveKey(key string) bool {
	lower := strings.ToLower(key)
	if _, ok := sensitiveExactKeys[lower]; ok {
		return true
	}
	for _, frag := range sensitiveKeyFragments {
		if strings.Contains(lower, frag) {
			return true
		}
	}
	return false
}

// sanitizeForAudit 递归打码请求体中的敏感字段；仅保留 JSON 可序列化结构，
// 序列化失败时返回 nil（宁可丢失摘要也不阻塞主请求）
func sanitizeForAudit(raw []byte) model.JSONValue {
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil
	}
	sanitized := sanitizeValue(parsed)
	if m, ok := sanitized.(map[string]any); ok {
		return model.JSONValue(m)
	}
	return nil
}

func sanitizeValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, val := range typed {
			if isSensitiveKey(k) {
				if !isBlankValue(val) {
					out[k] = redactedValue
				}
				continue
			}
			out[k] = sanitizeValue(val)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = sanitizeValue(item)
		}
		return out
	default:
		return v
	}
}

func isBlankValue(v any) bool {
	switch typed := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(typed) == ""
	default:
		return false
	}
}

// isSecretPayloadRoute 判定是否为业务 Secret 写入路由（请求体 data 内含任意明文键值，必须整段脱敏）。
func isSecretPayloadRoute(ruleAction, ruleResourceType, fullPath string) bool {
	if ruleResourceType == "application_secret" ||
		ruleAction == "application.create_secret" ||
		ruleAction == "application.update_secret" {
		return true
	}
	return strings.Contains(fullPath, "/secrets")
}

// redactSecretAuditData 脱敏业务 Secret 审计详情中的 data 字段：
// 仅保留排序后的键名列表 data_keys，原 data 整体替换为 [REDACTED]，严禁任何明文值进入审计库或 outbox。
func redactSecretAuditData(detail model.JSONValue) {
	if detail == nil {
		return
	}
	rawData, hasData := detail["data"]
	if !hasData {
		return
	}
	if dataMap, ok := rawData.(map[string]any); ok {
		keys := make([]string, 0, len(dataMap))
		for k := range dataMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		detail["data_keys"] = keys
	}
	detail["data"] = redactedValue
}

// extractUsername 从登录请求体提取 username（仅取键名，不做打码——username 非敏感）
func extractUsername(body []byte) string {
	var parsed struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || parsed.Username == "" {
		return "anonymous"
	}
	return parsed.Username
}

// AuditRecorder 审计事件接收器：同步写入审计发件箱并在入队后即时投递一次，
// 投递失败由 leader 派发器按退避重试（生产就绪第 15 项）。
// 实现见 repository.AuditOutboxRepository
type AuditRecorder interface {
	RecordAudit(ctx context.Context, dedupeKey string, entry *model.AuditLog) error
}

// Audit 审计中间件：命中 auditRoutes 的写操作在请求完成后写入审计发件箱
// （同步入队 + 即时投递；入库失败不影响业务请求结果，仅记应用日志）。
// 记录内容：操作人（未认证为 anonymous）、动作、资源 ID、打码后的请求体摘要、
// 来源 IP、Request ID 与响应状态码（失败操作同样留痕）
func Audit(rec AuditRecorder) gin.HandlerFunc {
	return func(c *gin.Context) {
		rule, ok := auditRoutes[c.Request.Method+" "+c.FullPath()]
		if !ok {
			c.Next()
			return
		}

		// 请求体已被 handler 消费前缓存一份用于审计摘要：只缓存前 64KB 做摘要，
		// 剩余部分必须原样接回——直接把 Body 换成截断缓冲会让超过该阈值的请求体
		// （大 JSON、制品 multipart）在 handler 侧解析失败。
		// multipart 整体跳过：文件二进制对审计摘要无信息量，且 c.FormFile 依赖完整流。
		var body []byte
		if c.Request.Body != nil && !strings.HasPrefix(c.ContentType(), "multipart/") {
			original := c.Request.Body
			body, _ = io.ReadAll(io.LimitReader(original, 64<<10))
			c.Request.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(bytes.NewReader(body), original), original}
		}

		c.Next()

		entry := &model.AuditLog{
			Action:       rule.Action,
			ResourceType: rule.ResourceType,
			ResourceID:   c.Param("id"),
			IP:           c.ClientIP(),
			RequestID:    c.GetString("request_id"),
		}
		status := c.Writer.Status()
		entry.StatusCode = &status

		user := GetUser(c)
		if user.ID != "" {
			id := user.ID
			entry.ActorID = &id
			entry.ActorUsername = user.Username
			entry.ActorRole = user.Role
		} else if rule.Action == "login" {
			// R06：登录时无 Auth 上下文，操作人取请求体 username；
			// body 已打码（password 命中词表），成败以 status_code 区分
			entry.ActorUsername = extractUsername(body)
		} else {
			entry.ActorUsername = "anonymous"
		}
		secretRoute := isSecretPayloadRoute(rule.Action, rule.ResourceType, c.FullPath())
		if len(body) > 0 {
			entry.Detail = sanitizeForAudit(body)
			if secretRoute {
				redactSecretAuditData(entry.Detail)
			}
		}
		// B11 environment_id 审计留痕：query 中的环境 ID 一并写入 Detail，
		// 同名应用多环境 values/构建配置变更可按环境区分（应用级 :id 无法区分）。
		// 仅记录合法 UUID，避免把任意文本注入审计明细
		if envID := strings.TrimSpace(c.Query("environment_id")); envID != "" {
			if _, err := uuid.Parse(envID); err == nil {
				if entry.Detail == nil {
					entry.Detail = model.JSONValue{}
				}
				entry.Detail["environment_id"] = envID
			} else {
				// 非法值不进入审计明细，但保留可观测性，避免无痕丢弃
				logger.L.Debug("审计 environment_id 非法，已忽略", zap.String("environment_id", envID))
			}
		}
		if extra, ok := c.Get(CtxAuditDetail); ok {
			if m, ok := extra.(map[string]any); ok {
				if entry.Detail == nil {
					entry.Detail = model.JSONValue{}
				}
				for k, v := range sanitizeValue(m).(map[string]any) {
					entry.Detail[k] = v
				}
				if secretRoute {
					redactSecretAuditData(entry.Detail)
				}
			}
		}
		// 流水线节点审批路由同时包含 :id（runID）与 :nodeRunId，资源 ID 优先记具体节点审批 ID
		if rule.ResourceType == "pipeline_approval" {
			if nodeRunID := c.Param("nodeRunId"); nodeRunID != "" {
				entry.ResourceID = nodeRunID
			}
		}
		// 无 :id 参数的路由资源 ID fallback：network-test 用 namespace/name 拼接，
		// takeover items 用 :itemID（param 名非 id，需显式兼容），
		// 流水线节点审批用 :nodeRunId
		if entry.ResourceID == "" {
			if itemID := c.Param("itemID"); itemID != "" {
				entry.ResourceID = itemID
			} else if nodeRunID := c.Param("nodeRunId"); nodeRunID != "" {
				entry.ResourceID = nodeRunID
			} else if ns, name := c.Param("namespace"), c.Param("name"); ns != "" || name != "" {
				entry.ResourceID = ns + "/" + name
			}
		}

		entry.ID = model.NewUUID()
		// 同步入队：请求返回前事件已持久化（进程在响应后被杀也不丢）；
		// dedupe_key 由 Request ID + 路由构成，重放不产生重复审计
		func(entry *model.AuditLog) {
			defer func() {
				if r := recover(); r != nil {
					logger.L.Error("审计日志写入 panic", zap.Any("panic", r))
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			key := "req:" + entry.RequestID + ":" + rule.Action
			if entry.RequestID == "" {
				key = "audit:" + entry.ID
			}
			if err := rec.RecordAudit(ctx, key, entry); err != nil {
				logger.L.Error("审计发件箱写入失败",
					zap.String("action", entry.Action),
					zap.String("actor", entry.ActorUsername),
					zap.Error(err),
				)
			}
		}(entry)
	}
}
