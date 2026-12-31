import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { SettingOutlined } from '@ant-design/icons'
import { Button, Form, Input, InputNumber, Select, Spin, Switch, Tag, message } from 'antd'
import { buildNotifyScript, metaOfNode } from '../dagMeta'
import { testNotifyWebhook } from '../../../api/pipelines'
import { listUserOptions } from '../../../api/users'
import { listRoles } from '../../../api/settings'
import { listEnvironments } from '../../../api/environments'
import { queryKeys } from '../../../api/queryKeys'
import { extractErrorMessage } from '../../../api/client'
import { PERM, hasPerm } from '../../../auth/permissions'
import { useAuthStore } from '../../../stores/authStore'
import BuildKitPropertiesForm from './BuildKitPropertiesForm'
import GitRefSelect from './GitRefSelect'
import SecurityScanPropertiesForm from './SecurityScanPropertiesForm'
import SshDeployPropertiesForm from './SshDeployPropertiesForm'
import VariableInsertButton from './VariableInsertButton'
import type { UpstreamVarItem } from './upstreamVariables'
import { nodeConfigErrors } from './nodeValidation'
import type { Stage } from './stageModel'
import type { DagFlowNode, DagNodeData } from './types'

interface PropertiesPanelProps {
  selected: DagFlowNode | null
  /** 属性变更即回写画布节点 data（保存时统一转换提交） */
  onChange: (patch: Partial<DagNodeData>) => void
  /** 泳道阶段候选与当前所属列：提供后显示「所属阶段」下拉 */
  stages?: Stage[]
  stageId?: string | null
  onStageChange?: (stageId: string) => void
  /** 所属流水线：git_clone 节点拉取真实分支/Tag 列表用 */
  pipelineId?: string
  /** 写死目标应用（当前流水线所属应用）：提供后 argocd_deploy 的目标应用不可编辑并强制回写 */
  fixedAppName?: string
  /** 写死目标环境（进入流水线的环境页签）：提供后 argocd_deploy 的目标环境不可编辑并强制回写 */
  fixedEnvName?: string
  /** 当前流水线所属环境 ID：ssh_deploy 节点按环境主机标签过滤可用部署主机池 */
  fixedEnvId?: string
  /** 当前节点真实可达的上游变量与全局触发变量（供属性表单点选插入） */
  availableVars?: UpstreamVarItem[]
  /** 节点重命名回调（编辑器模式提供；返回是否成功）；缺省时隐藏改名输入框（如只读复用场景） */
  onRename?: (newName: string) => boolean
  /** 底部上下分栏配置坞模式：隐藏冗余顶头并启用横向多列网格排布 */
  dockMode?: boolean
}

/** 审批人候选中的可选项角色（与平台内置角色一致，value 即角色名） */
const APPROVER_ROLE_OPTIONS = ['admin', 'ops', 'developer']

/** 表单分区标题：11px 三级文本 + 底部细分隔线，把长表单切成「基础信息/节点参数/高级」区块 */
function SectionTitle({ children }: { children: React.ReactNode }) {
  return <div className="ud-props-section">{children}</div>
}

/** 右侧属性面板：按节点类型/变体渲染对应 config 表单 + 所属阶段下拉，变更实时同步画布 */
export default function PropertiesPanel({
  selected,
  onChange,
  stages,
  stageId,
  onStageChange,
  pipelineId,
  fixedAppName,
  fixedEnvName,
  fixedEnvId,
  availableVars,
  onRename,
  dockMode = false,
}: PropertiesPanelProps) {
  const [testing, setTesting] = useState(false)
  const [nameDraft, setNameDraft] = useState(selected?.data.nodeName ?? '')
  useEffect(() => {
    setNameDraft(selected?.data.nodeName ?? '')
  }, [selected?.data.nodeName])

  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canListRoles = !user || hasPerm(user, permissions, PERM.SettingsView)

  const usersQuery = useQuery({
    queryKey: ['user-options', 'approvers'],
    queryFn: () => listUserOptions(),
    enabled: selected?.data.nodeType === 'approval',
    staleTime: 60_000,
    retry: false,
  })
  const canListUsers = !usersQuery.isError
  const rolesQuery = useQuery({
    queryKey: ['roles'],
    queryFn: listRoles,
    enabled: selected?.data.nodeType === 'approval' && canListRoles,
    retry: false,
  })
  const rawRoleOptions =
    rolesQuery.data && rolesQuery.data.length > 0
      ? rolesQuery.data.map((r) => ({
          value: r.name,
          label: r.is_system ? r.name : `${r.name}（自定义）`,
        }))
      : APPROVER_ROLE_OPTIONS.map((r) => ({ value: r, label: r }))
  const seenApproverValues = new Set<string>()
  const roleOptions = rawRoleOptions.filter((r) => {
    if (!r.value || seenApproverValues.has(r.value)) return false
    seenApproverValues.add(r.value)
    return true
  })
  const userOptions = (usersQuery.data ?? []).flatMap((u) => {
    if (!u.username || seenApproverValues.has(u.username)) return []
    seenApproverValues.add(u.username)
    return [
      {
        value: u.username,
        label: u.email ? `${u.username}（${u.email}）` : u.username,
      },
    ]
  })

  const deployEnvsQuery = useQuery({
    queryKey: queryKeys.environments.active,
    queryFn: () => listEnvironments({ is_active: true }),
    enabled: selected?.data.nodeType === 'argocd_deploy' && !fixedEnvName,
    staleTime: 60_000,
    retry: false,
  })

  const deployTarget = selected && selected.data.nodeType === 'argocd_deploy' ? selected : null
  useEffect(() => {
    if (!deployTarget || (!fixedAppName && !fixedEnvName)) return
    const cfg = deployTarget.data.config
    const patch: Record<string, unknown> = {}
    if (fixedAppName && cfg.app_name !== fixedAppName) patch.app_name = fixedAppName
    if (fixedEnvName && cfg.env_name !== fixedEnvName) patch.env_name = fixedEnvName
    if (Object.keys(patch).length > 0) onChange({ config: { ...cfg, ...patch } })
  }, [deployTarget, fixedAppName, fixedEnvName, onChange])

  if (!selected) {
    return (
      <aside className="ud-properties" aria-label="属性配置" data-testid="properties-empty">
        <div className="ud-dag-panel-head">
          <h2><SettingOutlined aria-hidden="true" /> 属性配置</h2>
          <span className="ud-dag-panel-hint">未选中节点</span>
        </div>
        <div className="ud-dag-empty">从编排大纲或画布选择节点，查看并编辑参数。</div>
      </aside>
    )
  }

  const config = selected.data.config
  const meta = metaOfNode(selected.data.nodeType, config)
  const isNotify = config.preset === 'notify'
  const str = (key: string): string => {
    const v = config[key]
    return typeof v === 'string' ? v : ''
  }
  const maskedWebhook = str('webhook_url') === '******'
  const setConfig = (key: string, value: unknown) =>
    onChange({ config: { ...config, [key]: value } })
  const setNotify = (patch: { webhook_url?: string; message?: string }) => {
    const webhook_url = patch.webhook_url ?? str('webhook_url')
    const messageText = patch.message ?? str('message')
    const nextConfig: Record<string, unknown> = { ...config, webhook_url, message: messageText }
    if (webhook_url !== '******') {
      nextConfig.script = buildNotifyScript(webhook_url, messageText)
    }
    onChange({ config: nextConfig })
  }

  const effectiveConfig = {
    ...config,
    ...(fixedAppName ? { app_name: fixedAppName } : {}),
    ...(fixedEnvName ? { env_name: fixedEnvName } : {}),
  }
  const configIssues = nodeConfigErrors(selected.data.nodeType, effectiveConfig)

  return (
    <aside className="ud-properties" aria-label="属性配置">
      {!dockMode && (
        <div className="ud-dag-panel-head">
          <h2><SettingOutlined aria-hidden="true" /> 属性配置</h2>
          <span className="ud-dag-panel-hint">当前草稿</span>
        </div>
      )}
      <div className="ud-dag-node-heading" style={dockMode ? { marginBottom: 10, paddingBottom: 8 } : undefined}>
        <span className="ud-palette-icon" style={{ background: `${meta.color}1A`, color: meta.color }} aria-hidden="true">
          <meta.icon />
        </span>
        <div>
          <h3>{selected.data.nodeName}</h3>
          <span>{meta.label}</span>
        </div>
        <span
          className={`ud-dag-config-pill${configIssues.length > 0 ? ' is-incomplete' : ''}`}
          data-testid="prop-config-pill"
        >
          {configIssues.length > 0 ? `待完善 ${configIssues.length} 项` : '已配置'}
        </span>
      </div>
      {configIssues.length > 0 && (
        <div className="ud-prop-issues-strip" role="alert" data-testid="prop-config-issues">
          <span className="ud-prop-issues-title">待完善：</span>
          <span className="ud-prop-issues-list">
            {configIssues.map((issue) => `${issue.label}：${issue.message}`).join('；')}
          </span>
        </div>
      )}
      <Form layout="vertical" size="small" component={false}>
        <div className="ud-props-form-grid">
        {!dockMode && <SectionTitle>基础信息</SectionTitle>}
        {onRename && (
          <Form.Item label="节点名" style={{ marginBottom: 10 }}>
            <Input
              data-testid="prop-node-name"
              value={nameDraft}
              onChange={(e) => setNameDraft(e.target.value)}
              onBlur={() => {
                if (nameDraft.trim() !== selected.data.nodeName) onRename(nameDraft)
              }}
              onPressEnter={(e) => (e.target as HTMLInputElement).blur()}
            />
          </Form.Item>
        )}
        {stages && onStageChange && (
          <Form.Item label="所属阶段（列）" style={{ marginBottom: 10 }}>
            <Select
              data-testid="prop-stage"
              value={stageId ?? undefined}
              onChange={onStageChange}
              options={stages.map((s) => ({ value: s.id, label: s.name }))}
              style={{ width: '100%' }}
            />
          </Form.Item>
        )}
        {!dockMode && <SectionTitle>节点参数</SectionTitle>}
        {selected.data.nodeType === 'notify' && (
          <>
            <Form.Item label="Webhook URL" required style={{ marginBottom: 10 }}>
              <Input
                data-testid="prop-notify-webhook"
                placeholder="https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=…"
                value={str('webhook_url')}
                onChange={(e) => setConfig('webhook_url', e.target.value)}
              />
            </Form.Item>
            <Form.Item label="消息格式" style={{ marginBottom: 10 }}>
              <Select
                data-testid="prop-notify-format"
                value={str('format') || 'wecom'}
                options={[
                  { value: 'wecom', label: '企业微信' },
                  { value: 'dingtalk', label: '钉钉' },
                  { value: 'feishu', label: '飞书' },
                ]}
                onChange={(v) => setConfig('format', v)}
                style={{ width: '100%' }}
              />
            </Form.Item>
            <Form.Item
              className="ud-props-wide"
              label={
                <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
                  <span>消息内容</span>
                  <VariableInsertButton
                    vars={availableVars}
                    testId="insert-var-notify-message"
                    onInsert={(token) => setConfig('message', `${str('message')}${token}`)}
                  />
                </span>
              }
              required
              style={{ marginBottom: 10 }}
            >
              <Input.TextArea
                data-testid="prop-notify-message"
                rows={dockMode ? 3 : 5}
                placeholder={'部署完成：${APP} 已发布（镜像 ${IMAGE_REF}）'}
                value={str('message')}
                onChange={(e) => setConfig('message', e.target.value)}
              />
            </Form.Item>
            <Form.Item style={{ marginBottom: 10 }}>
              <Button
                data-testid="prop-notify-test"
                size="small"
                loading={testing}
                onClick={async () => {
                  if (!str('webhook_url') || !str('message')) {
                    message.warning('请先填写 Webhook URL 与消息内容')
                    return
                  }
                  if (maskedWebhook) {
                    message.warning('已保存的 Webhook URL 已脱敏，请重新填写后再测试')
                    return
                  }
                  setTesting(true)
                  try {
                    await testNotifyWebhook({
                      webhook_url: str('webhook_url'),
                      format: str('format') || 'wecom',
                      message: str('message'),
                    })
                    message.success('测试消息已发送，请到群内确认')
                  } catch (err) {
                    message.error(`测试发送失败：${extractErrorMessage(err)}`)
                  } finally {
                    setTesting(false)
                  }
                }}
              >
                测试发送
              </Button>
            </Form.Item>
          </>
        )}
        {selected.data.nodeType === 'approval' && (
          <>
            <Form.Item label="审批人（用户或角色）" required style={{ marginBottom: 10 }}>
              <Select
                data-testid="prop-approval-approvers"
                mode="tags"
                showSearch
                allowClear
                tokenSeparators={[',']}
                optionFilterProp="label"
                placeholder="搜索选择或直接输入用户名 / 角色名"
                loading={usersQuery.isLoading || rolesQuery.isLoading}
                notFoundContent={
                  usersQuery.isLoading || rolesQuery.isLoading ? <Spin size="small" /> : '输入用户名或角色名后回车添加'
                }
                options={[
                  ...(canListUsers
                    ? [
                        {
                          label: '用户',
                          title: '用户',
                          options: userOptions,
                        },
                      ]
                    : []),
                  {
                    label: '角色',
                    title: '角色',
                    options: roleOptions,
                  },
                ]}
                value={str('approvers').split(',').map((s) => s.trim()).filter(Boolean)}
                onChange={(v) => setConfig('approvers', v.join(', '))}
                style={{ width: '100%' }}
              />
            </Form.Item>
            <Form.Item label="审批时限（小时，超时转失败）" style={{ marginBottom: 10 }}>
              <InputNumber
                data-testid="prop-approval-timeout"
                min={1}
                style={{ width: '100%' }}
                placeholder="48"
                value={str('timeout_hours') ? Number(str('timeout_hours')) : undefined}
                onChange={(v) => setConfig('timeout_hours', v == null ? '' : String(v))}
              />
            </Form.Item>
          </>
        )}
        {selected.data.nodeType === 'shell' && isNotify && (
          <>
            <Form.Item
              label="Webhook URL"
              required
              style={{ marginBottom: 10 }}
              extra={
                maskedWebhook
                  ? '已脱敏隐藏；留空或保持掩码将保留原配置，修改消息内容时请重新填写完整 URL'
                  : undefined
              }
            >
              <Input
                data-testid="prop-notify-webhook"
                placeholder="https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=…"
                value={str('webhook_url')}
                onChange={(e) => setNotify({ webhook_url: e.target.value })}
              />
            </Form.Item>
            <Form.Item
              className="ud-props-wide"
              label={
                <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
                  <span>消息内容</span>
                  <VariableInsertButton
                    vars={availableVars}
                    testId="insert-var-notify-message"
                    onInsert={(token) => setNotify({ message: `${str('message')}${token}` })}
                  />
                </span>
              }
              required
              style={{ marginBottom: 10 }}
            >
              <Input.TextArea
                data-testid="prop-notify-message"
                rows={dockMode ? 3 : 5}
                placeholder={'构建成功：${APP} 已发布'}
                value={str('message')}
                onChange={(e) => setNotify({ message: e.target.value })}
              />
            </Form.Item>
            <Form.Item label="镜像" style={{ marginBottom: 10 }}>
              <Input
                data-testid="prop-shell-image"
                placeholder="curlimages/curl:8.12.1"
                value={str('image')}
                onChange={(e) => setConfig('image', e.target.value)}
              />
            </Form.Item>
          </>
        )}
        {selected.data.nodeType === 'shell' && !isNotify && (
          <>
            <Form.Item label="镜像" style={{ marginBottom: 10 }}>
              <Input
                data-testid="prop-shell-image"
                placeholder="留空使用平台默认（ALPINE_IMAGE）"
                value={str('image')}
                onChange={(e) => setConfig('image', e.target.value)}
              />
            </Form.Item>
            <Form.Item
              className="ud-props-wide"
              label={
                <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
                  <span>脚本（sh）</span>
                  <VariableInsertButton
                    vars={availableVars}
                    testId="insert-var-shell-script"
                    onInsert={(token) => setConfig('script', `${str('script')}${token}`)}
                  />
                </span>
              }
              required
              style={{ marginBottom: 10 }}
            >
              <Input.TextArea
                data-testid="prop-shell-script"
                rows={dockMode ? 4 : 8}
                placeholder={'set -e\necho hello'}
                value={str('script')}
                onChange={(e) => setConfig('script', e.target.value)}
              />
            </Form.Item>
          </>
        )}
        {selected.data.nodeType === 'git_clone' && (
          <>
            <Form.Item label="分支 / Tag" style={{ marginBottom: 10 }}>
              <GitRefSelect pipelineId={pipelineId} value={str('git_ref')} onChange={(v) => setConfig('git_ref', v)} />
            </Form.Item>
            <Form.Item label="克隆深度" style={{ marginBottom: 10 }}>
              <InputNumber
                data-testid="prop-clone-depth"
                min={1}
                max={1000}
                style={{ width: '100%' }}
                placeholder="1"
                value={str('depth') ? Number(str('depth')) : undefined}
                onChange={(v) => setConfig('depth', v == null ? '' : String(v))}
              />
            </Form.Item>
            <Form.Item label="拉取子模块" style={{ marginBottom: 10 }}>
              <Select
                data-testid="prop-clone-submodules"
                value={str('submodules') === 'true'}
                options={[
                  { value: false, label: '不拉取' },
                  { value: true, label: '初始化并拉取（--recurse）' },
                ]}
                onChange={(v) => setConfig('submodules', v ? 'true' : '')}
                style={{ width: '100%' }}
              />
            </Form.Item>
            <Form.Item
              label="保留脱敏 .git 元数据"
              style={{ marginBottom: 10 }}
              extra="开启后打包前自动剥离 OAuth 凭证保留提交历史，供下游 SonarQube SCM Blame 归因代码作者"
            >
              <Switch
                checked={str('include_git_dir') === 'true' || config.include_git_dir === true}
                onChange={(v) => setConfig('include_git_dir', v ? 'true' : '')}
              />
            </Form.Item>
          </>
        )}
        {(selected.data.nodeType === 'java_compile' ||
          selected.data.nodeType === 'murphysec_scan' ||
          selected.data.nodeType === 'codeql_scan' ||
          selected.data.nodeType === 'sonarqube_scan') && (
          <SecurityScanPropertiesForm
            nodeType={selected.data.nodeType}
            config={config}
            str={str}
            setConfig={setConfig}
          />
        )}
        {selected.data.nodeType === 'buildkit' && (
          <BuildKitPropertiesForm config={config} str={str} setConfig={setConfig} />
        )}
        {selected.data.nodeType === 'argocd_deploy' && (
          <>
            <Form.Item
              label="目标应用"
              required
              style={{ marginBottom: 10 }}
              extra={fixedAppName ? '写死为当前流水线所属应用，不可修改' : undefined}
            >
              <Input
                data-testid="prop-deploy-app"
                placeholder="应用名（平台内注册名）"
                value={fixedAppName ?? str('app_name')}
                disabled={!!fixedAppName}
                onChange={(e) => setConfig('app_name', e.target.value)}
              />
            </Form.Item>
            <Form.Item
              label="目标环境"
              required
              style={{ marginBottom: 10 }}
              extra={
                fixedEnvName
                  ? '写死为进入流水线的环境页签：从 uat 进入只能发 uat，dev 发布到 dev'
                  : '可为不同部署节点选择不同环境（如先发 dev、审批后再发 prod）'
              }
            >
              <Input
                data-testid="prop-deploy-env"
                placeholder="环境名（如 dev / uat / prod）"
                value={fixedEnvName ?? str('env_name')}
                disabled={!!fixedEnvName}
                onChange={(e) => setConfig('env_name', e.target.value)}
              />
              {!fixedEnvName && (deployEnvsQuery.data ?? []).length > 0 && (
                <div style={{ display: 'flex', flexWrap: 'wrap', gap: 4, marginTop: 6 }}>
                  {(deployEnvsQuery.data ?? []).map((env) => {
                    const active = str('env_name') === env.name
                    return (
                      <Tag
                        key={env.id}
                        color={active ? 'blue' : env.is_production ? 'orange' : 'default'}
                        style={{ cursor: 'pointer', marginRight: 0 }}
                        onClick={() => setConfig('env_name', env.name)}
                      >
                        {env.name}{env.is_production ? '（生产）' : ''}
                      </Tag>
                    )
                  })}
                </div>
              )}
            </Form.Item>
            <Form.Item
              label="确认工作负载差异"
              style={{ marginBottom: 10 }}
              extra="接管应用迁移首部署存在工作负载差异时默认拦截（40901）；开启表示编排者已确认差异，等价人工部署的确认后重提交"
            >
              <Switch
                data-testid="prop-deploy-force"
                checked={str('force') === 'true'}
                onChange={(checked) => setConfig('force', checked ? 'true' : 'false')}
              />
            </Form.Item>
          </>
        )}
        {selected.data.nodeType === 'ssh_deploy' && (
          <SshDeployPropertiesForm
            nodeId={selected.id}
            config={config}
            fixedEnvId={fixedEnvId}
            availableVars={availableVars}
            str={str}
            setConfig={setConfig}
            onPatchConfig={(patch) => onChange({ config: { ...config, ...patch } })}
          />
        )}
        {!dockMode && <SectionTitle>高级</SectionTitle>}
        <Form.Item label="超时（秒，留空按节点类型默认）" style={{ marginBottom: 0 }}>
          <InputNumber
            data-testid="prop-timeout"
            min={1}
            style={{ width: '100%' }}
            value={selected.data.timeoutSeconds ?? undefined}
            onChange={(v) => onChange({ timeoutSeconds: typeof v === 'number' ? v : null })}
          />
        </Form.Item>
        </div>
      </Form>
      {!dockMode && (
        <div className="ud-dag-hintbox">参数修改会实时写入本地草稿；点击「保存编排」后才写回服务端。</div>
      )}
    </aside>
  )
}
