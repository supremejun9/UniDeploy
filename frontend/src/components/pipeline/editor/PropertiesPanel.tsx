import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { SettingOutlined } from '@ant-design/icons'
import { Alert, Button, Collapse, Form, Input, InputNumber, Select, Spin, Switch, Tag, message } from 'antd'
import { buildNotifyScript, metaOfNode } from '../dagMeta'
import { testNotifyWebhook, testSSHConnection } from '../../../api/pipelines'
import { listUsers } from '../../../api/users'
import { listBaseImageOptions, listBuildCredentialOptions, listRoles } from '../../../api/settings'
import { listEnvironments } from '../../../api/environments'
import { extractErrorMessage } from '../../../api/client'
import { PERM, hasPerm } from '../../../auth/permissions'
import { useAuthStore } from '../../../stores/authStore'
import GitRefSelect from './GitRefSelect'
import { nodeConfigErrors, sshFieldErrors } from './nodeValidation'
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
  /** 节点重命名回调（编辑器模式提供；返回是否成功）；缺省时隐藏改名输入框（如只读复用场景） */
  onRename?: (newName: string) => boolean
}

/** 审批人候选中的可选项角色（与平台内置角色一致，value 即角色名） */
const APPROVER_ROLE_OPTIONS = ['admin', 'ops', 'developer']

/** 表单分区标题：11px 三级文本 + 底部细分隔线，把长表单切成「基础信息/节点参数/高级」区块 */
function SectionTitle({ children }: { children: React.ReactNode }) {
  return <div className="ud-props-section">{children}</div>
}

/** 右侧属性面板：按节点类型/变体渲染对应 config 表单 + 所属阶段下拉，变更实时同步画布 */
export default function PropertiesPanel({ selected, onChange, stages, stageId, onStageChange, pipelineId, fixedAppName, fixedEnvName, onRename }: PropertiesPanelProps) {
  const [testing, setTesting] = useState(false)
  const [sshTesting, setSshTesting] = useState(false)
  // ssh_deploy 字段失焦后才显示对应错误（避免一进来满屏红），点「测试连接」时全量展示
  const [sshTouched, setSshTouched] = useState<Record<string, boolean>>({})
  useEffect(() => {
    setSshTouched({})
  }, [selected?.id])
  // 节点名输入框草稿：切换选中节点时同步为当前名，失焦/回车提交校验
  const [nameDraft, setNameDraft] = useState(selected?.data.nodeName ?? '')
  useEffect(() => {
    setNameDraft(selected?.data.nodeName ?? '')
  }, [selected?.data.nodeName])
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canListUsers = !user || hasPerm(user, permissions, PERM.UsersView)
  const canListRoles = !user || hasPerm(user, permissions, PERM.SettingsView)
  // 审批人候选：平台用户与角色搜索选择，缺权限时仍可通过 tags 模式手输用户名或角色名
  const usersQuery = useQuery({
    queryKey: ['users'],
    queryFn: () => listUsers(),
    enabled: selected?.data.nodeType === 'approval' && canListUsers,
    retry: false,
  })
  const rolesQuery = useQuery({
    queryKey: ['roles'],
    queryFn: listRoles,
    enabled: selected?.data.nodeType === 'approval' && canListRoles,
    retry: false,
  })
  const roleOptions =
    rolesQuery.data && rolesQuery.data.length > 0
      ? rolesQuery.data.map((r) => ({
          value: r.name,
          label: r.is_system ? r.name : `${r.name}（自定义）`,
        }))
      : APPROVER_ROLE_OPTIONS.map((r) => ({ value: r, label: r }))
  // buildkit 基础镜像候选：系统设置 → 基础镜像库（与流水线级配置同源）
  const baseImagesQuery = useQuery({
    queryKey: ['base-image-options'],
    queryFn: listBaseImageOptions,
    enabled: selected?.data.nodeType === 'buildkit',
    retry: false,
  })
  // buildkit 构建凭证候选：系统设置 → 构建凭证（Maven/NPM/Git 私有依赖）
  const buildCredentialsQuery = useQuery({
    queryKey: ['build-credential-options'],
    queryFn: listBuildCredentialOptions,
    enabled: selected?.data.nodeType === 'buildkit',
    retry: false,
  })
  // argocd_deploy 目标环境候选：应用级 DAG 允许不同部署节点选择不同环境
  const deployEnvsQuery = useQuery({
    queryKey: ['environments-active'],
    queryFn: () => listEnvironments({ is_active: true }),
    enabled: selected?.data.nodeType === 'argocd_deploy' && !fixedEnvName,
    staleTime: 60_000,
    retry: false,
  })
  // argocd_deploy 目标写死强制回写：从应用详情环境页签进入编辑器时，
  // 部署节点只能发「当前应用 + 进入时的环境」；旧草稿手填的其他目标在选中该节点时立即纠正
  const deployTarget = selected && selected.data.nodeType === 'argocd_deploy' ? selected : null
  useEffect(() => {
    if (!deployTarget || (!fixedAppName && !fixedEnvName)) return
    const cfg = deployTarget.data.config
    const patch: Record<string, unknown> = {}
    if (fixedAppName && cfg.app_name !== fixedAppName) patch.app_name = fixedAppName
    if (fixedEnvName && cfg.env_name !== fixedEnvName) patch.env_name = fixedEnvName
    if (Object.keys(patch).length > 0) onChange({ config: { ...cfg, ...patch } })
  }, [deployTarget, fixedAppName, fixedEnvName, onChange])
  const baseImageOptions = (baseImagesQuery.data ?? []).map((o) => ({ value: o.image_ref, label: o.name }))
  const buildCredentialOptions = (buildCredentialsQuery.data ?? []).map((o) => ({
    value: o.id,
    label: o.host ? `${o.name} (${o.type} · ${o.host})` : `${o.name} (${o.type})`,
  }))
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
  // 通知变体：Webhook/消息内容变更时同步合成执行脚本（后端 ShellExecutor 只认 config.script）；
  // 若 webhook_url 仍为后端脱敏掩码（******），切勿用掩码覆写已有 script
  const setNotify = (patch: { webhook_url?: string; message?: string }) => {
    const webhook_url = patch.webhook_url ?? str('webhook_url')
    const message = patch.message ?? str('message')
    const nextConfig: Record<string, unknown> = { ...config, webhook_url, message }
    if (webhook_url !== '******') {
      nextConfig.script = buildNotifyScript(webhook_url, message)
    }
    onChange({ config: nextConfig })
  }
  // 写死目标写回前也按写死值参与校验，避免加载瞬间误报缺目标
  const effectiveConfig = {
    ...config,
    ...(fixedAppName ? { app_name: fixedAppName } : {}),
    ...(fixedEnvName ? { env_name: fixedEnvName } : {}),
  }
  const configIssues = nodeConfigErrors(selected.data.nodeType, effectiveConfig)
  const sshErrors = selected.data.nodeType === 'ssh_deploy' ? sshFieldErrors(config) : {}
  const sshItemProps = (key: string) =>
    sshTouched[key] && sshErrors[key]
      ? ({ validateStatus: 'error' as const, help: sshErrors[key] } as const)
      : {}
  const touchSsh = (key: string) => setSshTouched((t) => ({ ...t, [key]: true }))
  // 「已配置」掩码标记：当前认证方式对应的凭证非空即视为已配置（不展示明文）
  const sshCredConfigured =
    ((str('auth_type') || 'password') === 'password' ? str('password') : str('private_key')).trim().length > 0

  return (
    <aside className="ud-properties" aria-label="属性配置">
      <div className="ud-dag-panel-head">
        <h2><SettingOutlined aria-hidden="true" /> 属性配置</h2>
        <span className="ud-dag-panel-hint">当前草稿</span>
      </div>
      <div className="ud-dag-node-heading">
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
        <Alert
          type="warning"
          showIcon
          data-testid="prop-config-issues"
          style={{ marginBottom: 12 }}
          message="节点配置待完善"
          description={
            <ul className="ud-dag-config-issues">
              {configIssues.map((issue) => (
                <li key={`${issue.field}-${issue.message}`}>{`${issue.label}：${issue.message}`}</li>
              ))}
            </ul>
          }
        />
      )}
      <Form layout="vertical" size="small" component={false}>
        <SectionTitle>基础信息</SectionTitle>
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
        <SectionTitle>节点参数</SectionTitle>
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
            <Form.Item label="消息内容" required style={{ marginBottom: 10 }}>
              <Input.TextArea
                data-testid="prop-notify-message"
                rows={5}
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
                    await testNotifyWebhook({ webhook_url: str('webhook_url'), format: str('format') || 'wecom', message: str('message') })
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
                          options: (usersQuery.data ?? []).map((u) => ({
                            value: u.username,
                            label: `${u.username}（${u.role}）`,
                          })),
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
            <Form.Item label="消息内容" required style={{ marginBottom: 10 }}>
              <Input.TextArea
                data-testid="prop-notify-message"
                rows={5}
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
            <Form.Item label="脚本（sh）" required style={{ marginBottom: 10 }}>
              <Input.TextArea
                data-testid="prop-shell-script"
                rows={8}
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
          </>
        )}
        {selected.data.nodeType === 'buildkit' && (
          <>
            <Form.Item label="源码来源" style={{ marginBottom: 10 }}>
              <Select
                data-testid="prop-buildkit-source"
                value={str('source') || 'git'}
                options={[
                  { value: 'git', label: '原生 Git 拉取（流水线仓库）' },
                  { value: 'upstream', label: '上游节点提供（源码克隆产出）' },
                ]}
                onChange={(v) => setConfig('source', v === 'git' ? '' : v)}
                style={{ width: '100%' }}
              />
            </Form.Item>
            {(str('source') || 'git') === 'upstream' && (
              <Form.Item label="上游工作区" style={{ marginBottom: 10 }}>
                <Input
                  value="由上游源码克隆节点产出，构建时自动注入"
                  disabled
                />
              </Form.Item>
            )}
            <Form.Item
              label="基础镜像"
              style={{ marginBottom: 10 }}
              extra="编译底座，Dockerfile 编译阶段首行须为 FROM ${BUILD_BASE_IMAGE}；留空使用 Dockerfile 自带的 FROM"
            >
              <Select
                data-testid="prop-buildkit-base-image"
                allowClear
                showSearch
                optionFilterProp="label"
                placeholder={
                  baseImagesQuery.isError
                    ? '镜像库暂不可用，请稍后重试或联系管理员'
                    : baseImageOptions.length > 0
                      ? '选择基础镜像'
                      : '镜像库为空，请到系统设置 → 基础镜像中添加'
                }
                loading={baseImagesQuery.isPending}
                options={baseImageOptions}
                value={str('base_image') || undefined}
                onChange={(v) => setConfig('base_image', v ?? '')}
                style={{ width: '100%' }}
              />
            </Form.Item>
            <Form.Item
              label="运行镜像"
              style={{ marginBottom: 10 }}
              extra="运行底座，Dockerfile 运行阶段首行须为 FROM ${RUNTIME_BASE_IMAGE}；留空使用 Dockerfile 自带的 FROM"
            >
              <Select
                data-testid="prop-buildkit-runtime-image"
                allowClear
                showSearch
                optionFilterProp="label"
                placeholder={
                  baseImagesQuery.isError
                    ? '镜像库暂不可用，请稍后重试或联系管理员'
                    : baseImageOptions.length > 0
                      ? '选择运行镜像'
                      : '镜像库为空，请到系统设置 → 基础镜像中添加'
                }
                loading={baseImagesQuery.isPending}
                options={baseImageOptions}
                value={str('runtime_base_image') || undefined}
                onChange={(v) => setConfig('runtime_base_image', v ?? '')}
                style={{ width: '100%' }}
              />
            </Form.Item>
            <Form.Item label="镜像 Tag" style={{ marginBottom: 10 }}>
              <Input
                data-testid="prop-buildkit-tag"
                placeholder="留空则由触发参数 TAG 推导"
                value={str('image_tag')}
                onChange={(e) => setConfig('image_tag', e.target.value)}
              />
            </Form.Item>
            <Form.Item
              label="构建凭证"
              style={{ marginBottom: 10 }}
              extra="可选：挂载进构建容器的私有依赖凭证（Maven settings.xml / NPM .npmrc / Git Token）"
            >
              <Select
                data-testid="prop-buildkit-credentials"
                mode="multiple"
                allowClear
                showSearch
                optionFilterProp="label"
                placeholder={
                  buildCredentialsQuery.isError
                    ? '构建凭证列表暂不可用，请稍后重试'
                    : buildCredentialOptions.length > 0
                      ? '选择构建凭证（可多选）'
                      : '暂无构建凭证，可到系统设置 → 构建凭证中添加'
                }
                loading={buildCredentialsQuery.isPending}
                options={buildCredentialOptions}
                value={
                  Array.isArray(config.build_credential_ids)
                    ? config.build_credential_ids.filter((x): x is string => typeof x === 'string' && x.trim().length > 0)
                    : str('build_credential_ids')
                        .split(',')
                        .map((x) => x.trim())
                        .filter(Boolean)
                }
                onChange={(vals: string[]) => setConfig('build_credential_ids', vals.length > 0 ? vals : undefined)}
                style={{ width: '100%' }}
              />
            </Form.Item>
            <Form.Item
              label="构建上下文目录"
              style={{ marginBottom: 10 }}
              extra="Monorepo 场景可指定相对仓库根的子目录（如 services/api），留空默认仓库根目录"
            >
              <Input
                data-testid="prop-buildkit-context-dir"
                placeholder="留空表示仓库根目录"
                value={str('context_dir')}
                onChange={(e) => setConfig('context_dir', e.target.value)}
              />
            </Form.Item>
          </>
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
          <Collapse
            size="small"
            defaultActiveKey={['conn', 'auth', 'target']}
            items={[
              {
                key: 'conn',
                label: '连接',
                children: (
                  <>
                    <Form.Item label="主机 IP" required style={{ marginBottom: 10 }} {...sshItemProps('host')}>
                      <Input
                        data-testid="prop-ssh-host"
                        placeholder="192.168.1.10 或 deploy.example.com"
                        value={str('host')}
                        onChange={(e) => setConfig('host', e.target.value)}
                        onBlur={() => touchSsh('host')}
                      />
                    </Form.Item>
                    <Form.Item label="SSH 端口" style={{ marginBottom: 10 }} {...sshItemProps('port')}>
                      <Input
                        data-testid="prop-ssh-port"
                        placeholder="22"
                        value={str('port')}
                        onChange={(e) => setConfig('port', e.target.value)}
                        onBlur={() => touchSsh('port')}
                      />
                    </Form.Item>
                    <Form.Item label="用户名" required style={{ marginBottom: 10 }} {...sshItemProps('username')}>
                      <Input
                        data-testid="prop-ssh-username"
                        placeholder="root"
                        value={str('username')}
                        onChange={(e) => setConfig('username', e.target.value)}
                        onBlur={() => touchSsh('username')}
                      />
                    </Form.Item>
                    <Form.Item style={{ marginBottom: 10 }}>
                      <Button
                        data-testid="prop-ssh-test"
                        size="small"
                        loading={sshTesting}
                        onClick={async () => {
                          const errs = sshFieldErrors(config)
                          const keys = Object.keys(errs)
                          if (keys.length > 0) {
                            setSshTouched(Object.fromEntries(keys.map((k) => [k, true])))
                            message.warning('请先修正表单校验错误')
                            return
                          }
                          setSshTesting(true)
                          try {
                            await testSSHConnection({
                              host: str('host'),
                              ...(str('port') ? { port: str('port') } : {}),
                              username: str('username'),
                              auth_type: str('auth_type') || 'password',
                              ...((str('auth_type') || 'password') === 'password' ? { password: str('password') } : { private_key: str('private_key') }),
                              ...(str('known_hosts') ? { known_hosts: str('known_hosts') } : {}),
                            })
                            message.success('SSH 连接成功')
                          } catch (err) {
                            message.error(`连接测试失败：${extractErrorMessage(err)}`)
                          } finally {
                            setSshTesting(false)
                          }
                        }}
                      >
                        测试连接
                      </Button>
                    </Form.Item>
                  </>
                ),
              },
              {
                key: 'auth',
                label: (
                  <span>
                    认证
                    {sshCredConfigured && (
                      <Tag
                        color="success"
                        data-testid="prop-ssh-cred-configured"
                        style={{ marginLeft: 8, fontSize: 11, lineHeight: '16px', padding: '0 6px', marginRight: 0 }}
                      >
                        已配置
                      </Tag>
                    )}
                  </span>
                ),
                children: (
                  <>
                    <Form.Item label="认证方式" required style={{ marginBottom: 10 }}>
                      <Select
                        data-testid="prop-ssh-auth-type"
                        value={str('auth_type') || 'password'}
                        options={[
                          { value: 'password', label: '密码' },
                          { value: 'private_key', label: '私钥' },
                        ]}
                        onChange={(v) => setConfig('auth_type', v)}
                        style={{ width: '100%' }}
                      />
                    </Form.Item>
                    {(str('auth_type') || 'password') === 'password' ? (
                      <Form.Item label="密码" required style={{ marginBottom: 10 }} {...sshItemProps('password')}>
                        <Input.Password
                          data-testid="prop-ssh-password"
                          placeholder="目标机登录密码（经 K8s Secret 挂载，不落日志）"
                          value={str('password')}
                          onChange={(e) => setConfig('password', e.target.value)}
                          onBlur={() => touchSsh('password')}
                        />
                      </Form.Item>
                    ) : (
                      <Form.Item label="私钥内容" required style={{ marginBottom: 10 }} {...sshItemProps('private_key')}>
                        <Input.TextArea
                          data-testid="prop-ssh-private-key"
                          rows={5}
                          placeholder={'-----BEGIN OPENSSH PRIVATE KEY-----\n…\n-----END OPENSSH PRIVATE KEY-----'}
                          value={str('private_key')}
                          onChange={(e) => setConfig('private_key', e.target.value)}
                          onBlur={() => touchSsh('private_key')}
                        />
                      </Form.Item>
                    )}
                  </>
                ),
              },
              {
                key: 'target',
                label: '部署目标',
                children: (
                  <>
                    <Form.Item label="镜像地址" required style={{ marginBottom: 10 }}>
                      <Input
                        data-testid="prop-ssh-image"
                        placeholder="harbor.local/dist/app:v1 或 ${IMAGE_REF}"
                        value={str('image')}
                        onChange={(e) => setConfig('image', e.target.value)}
                      />
                    </Form.Item>
                    <Form.Item label="容器名" required style={{ marginBottom: 10 }}>
                      <Input
                        data-testid="prop-ssh-container"
                        placeholder="my-app"
                        value={str('container_name')}
                        onChange={(e) => setConfig('container_name', e.target.value)}
                      />
                    </Form.Item>
                    <Form.Item label="端口映射" required style={{ marginBottom: 10 }}>
                      <Input
                        data-testid="prop-ssh-ports"
                        placeholder="8080:80"
                        value={str('ports')}
                        onChange={(e) => setConfig('ports', e.target.value)}
                      />
                    </Form.Item>
                  </>
                ),
              },
            ]}
          />
        )}
        <SectionTitle>高级</SectionTitle>
        <Form.Item label="超时（秒，留空按节点类型默认）" style={{ marginBottom: 0 }}>
          <InputNumber
            data-testid="prop-timeout"
            min={1}
            style={{ width: '100%' }}
            value={selected.data.timeoutSeconds ?? undefined}
            onChange={(v) => onChange({ timeoutSeconds: typeof v === 'number' ? v : null })}
          />
        </Form.Item>
      </Form>
      <div className="ud-dag-hintbox">参数修改会实时写入本地草稿；点击「保存编排」后才写回服务端。</div>
    </aside>
  )
}
