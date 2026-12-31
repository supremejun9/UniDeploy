import { useEffect } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { DeleteOutlined, PlusOutlined } from '@ant-design/icons'
import { Button, DatePicker, Divider, Form, Input, InputNumber, Modal, Radio, Select, Space, Switch, Tag, message } from 'antd'
import dayjs, { type Dayjs } from 'dayjs'
import { createEnvironment, listEnvironments, updateEnvironment } from '../api/environments'
import { queryKeys } from '../api/queryKeys'
import {
  listCredentialOptions,
  listCredentialProjects,
  listDeployHostOptions,
  listGitLabRepos,
  listPipelineTemplateOptions,
  listRoles,
} from '../api/settings'
import { listUserOptions } from '../api/users'
import { extractErrorMessage } from '../api/client'
import { PERM, hasPerm } from '../auth/permissions'
import { useAuthStore } from '../stores/authStore'
import type { ApprovalStepConfig, Environment, EnvironmentType } from '../types/environment'

interface ApprovalFormValues {
  require_approval: boolean
  rollback_require_approval: boolean
  default_approvers?: string[]
  // 审批模式：single 单级（default_approvers）| chain 多级审批链（R22）
  approval_mode?: 'single' | 'chain'
  approval_steps_config?: ApprovalStepConfig[]
}

/** 表单值 → 后端审批链配置：链模式时按索引生成 order；单级模式返回空数组清空链 */
function normalizeApprovalChain(values: ApprovalFormValues): ApprovalStepConfig[] | undefined {
  if (values.approval_mode !== 'chain') return []
  const steps = values.approval_steps_config ?? []
  if (steps.length === 0) return undefined
  return steps.map((step, index) => ({
    order: index + 1,
    mode: step.mode === 'all' ? 'all' : 'any',
    roles: step.roles ?? [],
    userIds: step.userIds ?? [],
  }))
}

/** 环境数据 → 表单初始值：有链配置时默认选中链模式 */
function approvalFormDefaults(env: {
  require_approval: boolean
  rollback_require_approval: boolean
  default_approvers?: string[] | null
  approval_steps_config?: ApprovalStepConfig[] | null
}): ApprovalFormValues {
  const chain = env.approval_steps_config ?? []
  return {
    require_approval: env.require_approval,
    rollback_require_approval: env.rollback_require_approval,
    default_approvers: env.default_approvers ?? [],
    approval_mode: chain.length > 0 ? 'chain' : 'single',
    approval_steps_config: chain,
  }
}

const ROLE_LABEL_MAP: Record<string, string> = {
  admin: '管理员 (admin)',
  ops: '运维 (ops)',
  qa: '测试 (QA)',
  developer: '开发 (developer)',
}

const BUILTIN_DEPLOY_ROLE_OPTIONS = [
  { value: 'admin', label: '管理员 (admin)' },
  { value: 'ops', label: '运维 (ops)' },
  { value: 'qa', label: '测试 (QA)' },
  { value: 'developer', label: '开发 (developer)' },
]

/** 角色下拉选项：动态拉取 /v1/roles，无权限或接口异常时回退内置角色列表 */
function useDynamicRoleOptions(enabled = true) {
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canListRoles = hasPerm(user, permissions, PERM.SettingsView)
  const rolesQuery = useQuery({
    queryKey: ['roles'],
    queryFn: listRoles,
    enabled: enabled && canListRoles,
    retry: false,
  })
  const dynamicOptions = (rolesQuery.data ?? []).map((r) => ({
    value: r.name,
    label: `${ROLE_LABEL_MAP[r.name] ?? r.name}${r.is_system ? '' : '（自定义）'}`,
  }))
  const roleOptions = dynamicOptions.length > 0 ? dynamicOptions : BUILTIN_DEPLOY_ROLE_OPTIONS
  return { roleOptions, canListRoles }
}

/** 审批人/角色下拉选项：调轻量 /v1/users/options 按用户名+邮箱搜索选人、下拉选角色（值仍为用户名/角色名，与后端 JSON 结构兼容）。
 *  接口异常时返回空选项，表单回退为手输 tags。 */
function useApproverOptions() {
  const user = useAuthStore((s) => s.user)
  const { roleOptions, canListRoles } = useDynamicRoleOptions(true)
  const usersQuery = useQuery({
    queryKey: ['user-options', 'approvers'],
    queryFn: () => listUserOptions(),
    enabled: Boolean(user),
    staleTime: 60_000,
    retry: false,
  })
  const canListUsers = Boolean(user) && !usersQuery.isError
  const userOptions = (usersQuery.data ?? []).map((u) => ({
    value: u.username,
    label: `${u.username}${u.email ? `（${u.email}）` : ''}`,
  }))
  return { userOptions, roleOptions, canListUsers, canListRoles }
}

/** 单步审批链编辑行：模式 + 角色/指名审批人（order 由索引生成） */
function ApprovalChainFields() {
  const form = Form.useFormInstance()
  const { userOptions, roleOptions, canListUsers, canListRoles } = useApproverOptions()
  return (
    <Form.Item
      label="审批链"
      style={{ marginBottom: 0 }}
      required
      extra="按顺序逐级审批：any 模式一人通过即进下一步，all 模式全员通过才进下一步；任一步拒绝即整体终止"
    >
      <Form.List
        name="approval_steps_config"
        rules={[
          {
            validator: async (_, steps) => {
              if (form.getFieldValue('approval_mode') !== 'chain') return
              if (!Array.isArray(steps) || steps.length < 1) {
                throw new Error('多级审批链至少需要 1 个审批步骤')
              }
            },
          },
        ]}
      >
        {(fields, { add, remove, move }, { errors }) => (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
            {fields.map((field, index) => (
              <Space.Compact
                key={field.key}
                block
                style={{ display: 'flex', gap: 8, alignItems: 'flex-start' }}
              >
                <Tag color="purple" style={{ marginTop: 5 }}>
                  第 {index + 1} 步
                </Tag>
                <Form.Item
                  name={[field.name, 'mode']}
                  initialValue="any"
                  noStyle
                  rules={[{ required: true, message: '选择模式' }]}
                >
                  <Select
                    style={{ width: 130 }}
                    options={[
                      { value: 'any', label: '任一人通过' },
                      { value: 'all', label: '全员通过' },
                    ]}
                  />
                </Form.Item>
                <Form.Item
                  name={[field.name, 'roles']}
                  noStyle
                  rules={[
                    ({ getFieldValue }) => ({
                      validator: () => {
                        const step = (getFieldValue('approval_steps_config') ?? [])[index]
                        const hasMember =
                          (step?.roles?.length ?? 0) > 0 || (step?.userIds?.length ?? 0) > 0
                        return hasMember
                          ? Promise.resolve()
                          : Promise.reject(new Error('每步至少一个角色或审批人'))
                      },
                    }),
                  ]}
                >
                  <Select
                    mode="tags"
                    style={{ minWidth: 120, flex: 1 }}
                    placeholder={canListRoles ? '选择审批角色' : '审批角色，如 admin / ops'}
                    options={canListRoles ? roleOptions : undefined}
                    open={canListRoles ? undefined : false}
                    showSearch
                    optionFilterProp="label"
                    suffixIcon={canListRoles ? undefined : null}
                    tokenSeparators={[',']}
                  />
                </Form.Item>
                <Form.Item name={[field.name, 'userIds']} noStyle>
                  <Select
                    mode="tags"
                    style={{ minWidth: 120, flex: 1 }}
                    placeholder={canListUsers ? '按用户名/邮箱搜索选人' : '指名审批人（用户名）'}
                    options={canListUsers ? userOptions : undefined}
                    open={canListUsers ? undefined : false}
                    showSearch
                    optionFilterProp="label"
                    suffixIcon={canListUsers ? undefined : null}
                    tokenSeparators={[',']}
                  />
                </Form.Item>
                <Button
                  icon={<DeleteOutlined />}
                  disabled={fields.length <= 1}
                  onClick={() => remove(field.name)}
                />
                <Button disabled={index === 0} onClick={() => move(index, index - 1)}>
                  ↑
                </Button>
              </Space.Compact>
            ))}
            <Form.ErrorList errors={errors} />
            <Button
              type="dashed"
              icon={<PlusOutlined />}
              onClick={() => {
                const steps: ApprovalStepConfig[] =
                  form.getFieldValue('approval_steps_config') ?? []
                add({
                  mode: 'any',
                  roles: [],
                  userIds: [],
                  order: steps.length + 1,
                })
              }}
              style={{ width: '100%' }}
            >
              添加审批步骤
            </Button>
          </div>
        )}
      </Form.List>
    </Form.Item>
  )
}

/** 单级审批人：下拉选用户（含邮箱搜索），保留手输内置角色（admin/developer/ops）的能力 */
function DefaultApproversField() {
  const { userOptions, canListUsers } = useApproverOptions()
  return (
    <Form.Item
      name="default_approvers"
      label="默认审批人（用户名）"
      rules={[{ required: true, message: '开启审批后必须配置审批人' }]}
      extra={
        canListUsers
          ? '下拉按用户名或邮箱搜索选人；也可手输内置角色 admin/developer/ops'
          : '输入用户名后回车，可添加多个；也可填内置角色 admin/developer/ops（须为已存在用户，否则保存被拒绝）'
      }
    >
      <Select
        mode="tags"
        placeholder={canListUsers ? '按用户名或邮箱搜索选人' : '如 zhangsan'}
        options={canListUsers ? userOptions : undefined}
        open={canListUsers ? undefined : false}
        showSearch
        optionFilterProp="label"
        suffixIcon={canListUsers ? undefined : null}
      />
    </Form.Item>
  )
}

function ApprovalFields({ requireApproval }: { requireApproval: boolean }) {
  const form = Form.useFormInstance()
  const approvalMode = Form.useWatch('approval_mode', form) ?? 'single'
  const rollbackRequireApproval = Form.useWatch('rollback_require_approval', form) ?? false
  return (
    <>
      <Form.Item
        name="require_approval"
        label="部署审批"
        valuePropName="checked"
        extra="开启后该环境的部署需先经审批人批准（developer 也可发起申请）"
      >
        <Switch />
      </Form.Item>
      <Form.Item
        name="rollback_require_approval"
        label="回滚审批"
        valuePropName="checked"
        extra="默认关闭以保证故障恢复速度；开启后回滚也需审批（与部署审批独立，共用下方审批人）"
      >
        <Switch aria-label="回滚审批" />
      </Form.Item>
      {(requireApproval || rollbackRequireApproval) && (
        <>
          <Form.Item name="approval_mode" label="审批模式" initialValue="single">
            <Radio.Group
              options={[
                { value: 'single', label: '单级审批' },
                { value: 'chain', label: '多级审批链' },
              ]}
              optionType="button"
              buttonStyle="solid"
            />
          </Form.Item>
          {approvalMode === 'chain' ? (
            <ApprovalChainFields />
          ) : (
            <DefaultApproversField />
          )}
        </>
      )}
    </>
  )
}

const PRODUCTION_SWITCH_EXTRA =
  '生产环境启用二次确认、developer 部署/回滚限制与 Pod 运维管控，以此开关为准（不依赖环境名称）'

function ProductionField() {
  return (
    <Form.Item
      name="is_production"
      label="生产环境"
      valuePropName="checked"
      extra={PRODUCTION_SWITCH_EXTRA}
    >
      <Switch aria-label="生产环境" />
    </Form.Item>
  )
}

/** 全环境通用「借用构建执行集群」选择器（K8s gitops 与 Docker host 环境均支持指定测试集群跑 BuildKit Pod） */
function BuildClusterField({ enabled, currentEnvId }: { enabled: boolean; currentEnvId?: string }) {
  const envsQuery = useQuery({
    queryKey: queryKeys.environments.active,
    queryFn: () => listEnvironments({ is_active: true }),
    enabled,
    staleTime: 60_000,
    retry: false,
  })
  const gitopsEnvOptions = (envsQuery.data ?? [])
    .filter((e) => (e.env_type ?? 'gitops') === 'gitops' && e.id !== currentEnvId)
    .map((e) => ({
      value: e.id,
      label: `${e.name}${e.k8s_cluster_url ? `（${e.k8s_cluster_url}）` : ''}`,
    }))

  return (
    <Form.Item
      name="build_env_id"
      label="借用构建执行集群（可选）"
      extra="指定该环境的 git_clone / buildkit 构建 Pod 落在哪个 K8s 集群执行（如生产环境借用测试集群构建，保持生产集群 0 特权构建 Pod）；留空默认使用本集群或平台内置构建集群"
    >
      <Select
        allowClear
        showSearch
        optionFilterProp="label"
        placeholder="留空默认使用本集群或平台内置构建集群"
        options={gitopsEnvOptions}
      />
    </Form.Item>
  )
}

/** 环境生命周期编排：排序权重（sort_order）与默认晋升来源环境（promote_from_env_id） */
function LifecycleFields({
  enabled,
  isHost,
  currentEnvId,
}: {
  enabled: boolean
  isHost: boolean
  currentEnvId?: string
}) {
  const envsQuery = useQuery({
    queryKey: queryKeys.environments.active,
    queryFn: () => listEnvironments({ is_active: true }),
    enabled,
    staleTime: 60_000,
    retry: false,
  })
  const upstreamOptions = (envsQuery.data ?? [])
    .filter((e) => (e.env_type ?? 'gitops') === (isHost ? 'host' : 'gitops') && e.id !== currentEnvId)
    .map((e) => ({ value: e.id, label: e.name }))

  return (
    <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 12 }}>
      <Form.Item
        name="sort_order"
        label="排序权重（sort_order）"
        extra="环境胶囊严格按升序固定排列（如 dev=10 → test=20 → uat=30 → prod=40）"
      >
        <InputNumber min={0} max={9999} precision={0} style={{ width: '100%' }} placeholder="0" />
      </Form.Item>
      <Form.Item
        name="promote_from_env_id"
        label="前置晋升来源环境（可选）"
        extra="配置后一键晋升与接入环境克隆将自动定位该环境链路"
      >
        <Select
          allowClear
          showSearch
          optionFilterProp="label"
          placeholder="不限定前置环境"
          options={upstreamOptions}
        />
      </Form.Item>
    </div>
  )
}

/** 环境封网控制（is_frozen + freeze_reason） */
function FreezeFields() {
  const form = Form.useFormInstance()
  const isFrozen = Form.useWatch('is_frozen', form) ?? false
  return (
    <>
      <Form.Item
        name="is_frozen"
        label="环境变更封网"
        valuePropName="checked"
        extra="封网期间日志查看与紧急回滚照常可用，常规镜像发布与晋升将醒目展示封网提示并拦截（管理员可紧急放行）"
      >
        <Switch aria-label="环境变更封网" />
      </Form.Item>
      {isFrozen && (
        <Form.Item
          name="freeze_reason"
          label="封网原因说明"
          rules={[{ required: true, whitespace: true, message: '开启封网时请填写封网原因' }]}
        >
          <Input maxLength={200} placeholder="如：双十一大促封网期间暂停常规发布，紧急热修请联系值班管理员" />
        </Form.Item>
      )}
    </>
  )
}

/** Host 型环境配置项：可见主机标签池 */
function HostEnvFields({ enabled }: { enabled: boolean }) {
  const hostOptionsQuery = useQuery({
    queryKey: ['deploy-host-options'],
    queryFn: () => listDeployHostOptions(),
    enabled,
    staleTime: 30_000,
    retry: false,
  })
  const tagSet = new Set<string>()
  for (const h of hostOptionsQuery.data ?? []) {
    for (const t of h.tags ?? []) tagSet.add(t)
  }
  const tagOptions = Array.from(tagSet).sort().map((t) => ({ value: t, label: t }))

  return (
    <Form.Item
      name="host_tags"
      label="可见部署主机标签"
      extra="限定该环境流水线可选择的部署主机安全范围（匹配任一标签即允许）；留空表示允许选择主机池中全部主机"
    >
      <Select
        mode="tags"
        placeholder="输入或选择主机标签，如 prod / test"
        options={tagOptions}
        tokenSeparators={[',', ' ']}
      />
    </Form.Item>
  )
}

/** K8s GitOps 仓库与分支绑定（可选独立配置仓与按环境分支） */
function GitOpsRepoFields({ enabled }: { enabled: boolean }) {
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canViewSettings = hasPerm(user, permissions, PERM.SettingsView)
  const reposQuery = useQuery({
    queryKey: ['gitlab-repos', 'options'],
    queryFn: listGitLabRepos,
    enabled: enabled && canViewSettings,
    staleTime: 60_000,
    retry: false,
  })
  const repoOptions = (reposQuery.data ?? [])
    .filter((r) => r.purpose === 'template')
    .map((r) => ({ value: r.id, label: `${r.name}（${r.url}）` }))

  return (
    <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 12 }}>
      <Form.Item
        name="gitops_repo_id"
        label="专属 GitOps 配置仓库（可选）"
        extra="留空使用全局默认配置仓；生产环境可绑定独立 gitops-prod.git 隔离权限"
      >
        <Select
          allowClear
          showSearch
          optionFilterProp="label"
          placeholder="默认使用全局 GitOps 配置仓"
          options={repoOptions}
        />
      </Form.Item>
      <Form.Item
        name="gitops_branch"
        label="GitOps 配置分支（可选）"
        extra="留空使用配置仓默认分支；支持按环境分分支（目录仍保持 envs/<env>/<app>/）"
      >
        <Input placeholder="如 main 或 env/prod（留空取默认分支）" />
      </Form.Item>
    </div>
  )
}

/** 环境级应用接入默认配置（S16）：配置一次后，研发新建应用选择该环境时自动带入，减少重复填表 */
function EnvironmentDefaultFields({ enabled, isHost }: { enabled: boolean; isHost: boolean }) {
  const form = Form.useFormInstance()
  const credId = Form.useWatch('default_registry_credential_id', form) as string | undefined
  const credsQuery = useQuery({
    queryKey: ['credential-options'],
    queryFn: listCredentialOptions,
    enabled,
    staleTime: 60_000,
    retry: false,
  })
  const selectedCred = (credsQuery.data ?? []).find((c) => c.id === credId)
  const supportsProjects =
    selectedCred?.type === 'harbor' || selectedCred?.type === 'huaweicloud_swr'
  const projectsQuery = useQuery({
    queryKey: ['credential-projects', credId ?? ''],
    queryFn: () => listCredentialProjects(credId!),
    enabled: enabled && !!credId && supportsProjects,
    retry: false,
  })
  const envType: EnvironmentType = isHost ? 'host' : 'gitops'
  const pipelineTemplatesQuery = useQuery({
    queryKey: ['pipeline-template-options', envType],
    queryFn: () => listPipelineTemplateOptions(envType),
    enabled,
    staleTime: 60_000,
    retry: false,
  })

  return (
    <>
      <Form.Item
        name="default_registry_credential_id"
        label="默认镜像凭证（可选）"
        extra="新建应用选中该环境时自动预填该镜像凭证，研发可按需修改"
      >
        <Select
          allowClear
          showSearch
          optionFilterProp="label"
          placeholder="不预设（新建应用时手动选择）"
          loading={credsQuery.isLoading}
          options={(credsQuery.data ?? []).map((c) => ({
            value: c.id,
            label: `${c.name}（${c.type} · ${c.username}）`,
          }))}
          onChange={() => form.setFieldValue('default_registry_project', '')}
        />
      </Form.Item>
      <Form.Item
        name="default_registry_project"
        label="默认镜像项目 / 组织（可选）"
        extra="搭配默认镜像凭证使用，如 Harbor 项目名或 SWR 组织名"
      >
        {supportsProjects && (projectsQuery.data?.length ?? 0) > 0 ? (
          <Select
            allowClear
            showSearch
            placeholder="选择默认项目"
            options={(projectsQuery.data ?? []).map((p) => ({ value: p, label: p }))}
          />
        ) : (
          <Input placeholder="如 team-backend（可留空）" />
        )}
      </Form.Item>
      {!isHost && (
        <Form.Item
          name="default_namespace"
          label="默认 K8s 命名空间（可选）"
          extra="新建 K8s 应用选择该环境时自动预选该命名空间（若集群存在）"
        >
          <Input placeholder="如 default / dev-apps（可留空）" />
        </Form.Item>
      )}
      <Form.Item
        name="default_pipeline_template_id"
        label="默认流水线模板（可选）"
        extra="该环境在 DAG 画布选择模板时将置顶推荐该模板（留空则按环境类型自动推荐内置模板）"
      >
        <Select
          allowClear
          showSearch
          optionFilterProp="label"
          placeholder="不预设（按环境类型自动推荐）"
          loading={pipelineTemplatesQuery.isLoading}
          options={(pipelineTemplatesQuery.data ?? []).map((t) => ({
            value: t.id,
            label: `${t.name}${t.is_builtin ? '（内置）' : ''}`,
          }))}
        />
      </Form.Item>
    </>
  )
}

interface EnvironmentFormValues extends ApprovalFormValues {
  name: string
  env_type: EnvironmentType
  host_tags?: string[]
  build_env_id?: string
  k8s_cluster_url?: string
  kubeconfig?: string
  argocd_url?: string
  argocd_token?: string
  argocd_destination_server?: string
  argocd_project?: string
  gitops_repo_id?: string
  gitops_branch?: string
  is_active: boolean
  is_production: boolean
  sort_order?: number
  promote_from_env_id?: string
  allow_create_namespace?: boolean
  allow_pod_exec?: boolean
  is_frozen?: boolean
  freeze_reason?: string
  allowed_deploy_roles?: string[]
  require_promoted_artifact?: boolean
  kubeconfig_expires_at?: Dayjs | null
  buildkit_mode?: 'job' | 'daemon'
  buildkit_daemon_addr?: string
  default_registry_credential_id?: string
  default_registry_project?: string
  default_namespace?: string
  default_pipeline_template_id?: string
  auto_archive_git_tag?: boolean
  archive_git_tag_prefix?: string
  auto_sleep_enabled?: boolean
  auto_sleep_cron?: string
  auto_wake_cron?: string
}

function EnvironmentFormBody({
  mode,
  isHost,
  active,
  requireApproval,
  currentEnvId,
}: {
  mode: 'create' | 'edit'
  isHost: boolean
  active: boolean
  requireApproval: boolean
  currentEnvId?: string
}) {
  const isCreate = mode === 'create'
  const buildkitMode = Form.useWatch('buildkit_mode') ?? 'job'
  const isProduction = Form.useWatch('is_production') ?? false
  const autoArchiveGitTag = Form.useWatch('auto_archive_git_tag') ?? false
  const autoSleepEnabled = Form.useWatch('auto_sleep_enabled') ?? false
  const { roleOptions: deployRoleOptions } = useDynamicRoleOptions(active)
  return (
    <>
      <Divider plain orientation="left">
        {isCreate ? '基本信息与部署目标' : '基本信息'}
      </Divider>
      {isCreate ? (
        <Form.Item name="env_type" label="环境类型" rules={[{ required: true }]}>
          <Radio.Group
            optionType="button"
            buttonStyle="solid"
            options={[
              { value: 'gitops', label: 'K8s / GitOps 环境' },
              { value: 'host', label: 'Docker 主机环境' },
            ]}
          />
        </Form.Item>
      ) : (
        <Form.Item label="环境类型">
          <Tag color={isHost ? 'purple' : 'blue'}>
            {isHost ? 'Docker 主机环境' : 'K8s / GitOps 环境'}
          </Tag>
        </Form.Item>
      )}
      <Form.Item
        name="name"
        label="环境名称"
        rules={
          isCreate
            ? [
                { required: true, message: '环境名称不能为空' },
                {
                  pattern: /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/,
                  message: '仅支持小写字母、数字与中划线（如 dev/test/staging/prod）',
                },
              ]
            : [{ required: true, message: '环境名称不能为空' }]
        }
      >
        {isCreate ? (
          <Input placeholder={isHost ? 'host-test / host-prod' : 'dev / test / staging / prod'} />
        ) : (
          <Input disabled />
        )}
      </Form.Item>
      <LifecycleFields enabled={active} isHost={isHost} currentEnvId={currentEnvId} />
      <ProductionField />
      <Form.Item name="is_active" label="启用环境" valuePropName="checked">
        <Switch />
      </Form.Item>
      <FreezeFields />
      <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 12 }}>
        <Form.Item
          name="allowed_deploy_roles"
          label="允许发布角色（可选控版门禁）"
          extra="留空表示按默认应用成员权限开放；配置后仅所选角色可在该环境发起部署/晋升（如测试环境锁给 测试 (QA)/运维）"
        >
          <Select
            mode="multiple"
            allowClear
            placeholder="不限制角色（默认开放）"
            options={deployRoleOptions}
          />
        </Form.Item>
        <Form.Item
          name="require_promoted_artifact"
          label="强制要求晋升产物"
          valuePropName="checked"
          extra="开启后仅允许部署从前置环境成功记录晋升的镜像版本，禁止直接选择未验证 Tag"
        >
          <Switch aria-label="强制要求晋升产物" />
        </Form.Item>
      </div>

      {isHost ? (
        <>
          <Divider plain orientation="left">
            主机池与构建集群
          </Divider>
          <HostEnvFields enabled={active && isHost} />
          <BuildClusterField enabled={active} currentEnvId={currentEnvId} />
        </>
      ) : (
        <>
          <Divider plain orientation="left">
            集群连接与构建池
          </Divider>
          <Form.Item
            name="k8s_cluster_url"
            label="K8s 集群地址"
            rules={[
              { required: true, message: 'K8s 集群地址不能为空' },
              { pattern: /^https?:\/\//, message: '必须以 http:// 或 https:// 开头' },
            ]}
          >
            <Input placeholder="https://k8s-dev.example.com:6443" />
          </Form.Item>
          <Form.Item
            name="kubeconfig"
            label={isCreate ? 'kubeconfig（base64 或直接粘贴 YAML）' : 'kubeconfig'}
            rules={isCreate ? [{ required: true, message: 'kubeconfig 不能为空' }] : undefined}
            extra={
              isCreate
                ? '将以 AES-256-GCM 加密存储，不会在任何接口中回显'
                : '留空则不修改，填写新值将覆盖旧值（支持 base64 或直接粘贴 YAML，加密存储）'
            }
          >
            <Input.TextArea
              rows={5}
              placeholder={
                isCreate
                  ? 'base64 编码的 kubeconfig 内容'
                  : '已配置，留空则不修改；填写新值请粘贴 base64 或 YAML'
              }
            />
          </Form.Item>
          <Form.Item
            name="kubeconfig_expires_at"
            label="集群证书到期时间（可选）"
            extra="填写 kubeconfig 证书到期时间后，将在到期前 7 天于仪表盘触发到期预警，便于提前轮换集群证书"
          >
            <DatePicker style={{ width: '100%' }} placeholder="留空表示不提醒" />
          </Form.Item>
          <BuildClusterField enabled={active} currentEnvId={currentEnvId} />
          <Form.Item
            name="buildkit_mode"
            label="BuildKit 构建执行模式（可选）"
            extra="默认按次创建特权 Job Pod；高频构建环境可切换为常驻 buildkitd 服务池以复用热缓存并加快构建速度"
          >
            <Radio.Group
              options={[
                { value: 'job', label: '单次特权 Job Pod (job)' },
                { value: 'daemon', label: '常驻 buildkitd 服务池 (daemon)' },
              ]}
            />
          </Form.Item>
          {buildkitMode === 'daemon' && (
            <Form.Item
              name="buildkit_daemon_addr"
              label="常驻 buildkitd 服务地址"
              rules={[{ required: true, message: '请填写常驻 buildkitd 服务地址' }]}
              extra="填写集群内 buildkitd Service TCP 地址（如 tcp://buildkitd.unideploy-builds.svc:1234）"
            >
              <Input placeholder="tcp://buildkitd.unideploy-builds.svc:1234" />
            </Form.Item>
          )}
          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 12 }}>
            <Form.Item
              name="allow_create_namespace"
              label="允许新建命名空间"
              valuePropName="checked"
              extra="开启后新建应用或接入环境时可直接输入新 Namespace，首次部署自动创建"
            >
              <Switch aria-label="允许新建命名空间" />
            </Form.Item>
            <Form.Item
              name="allow_pod_exec"
              label="允许 Pod 终端 / 网络探测"
              valuePropName="checked"
              extra="控制高危 WebShell 与网络测试（只读日志按 pods:logs 独立放行）"
            >
              <Switch aria-label="允许 Pod 终端 / 网络探测" />
            </Form.Item>
          </div>
          <Divider plain orientation="left">
            ArgoCD 与 GitOps 配置仓
          </Divider>
          <Form.Item
            name="argocd_url"
            label="ArgoCD 地址"
            rules={[
              { required: true, message: 'ArgoCD 地址不能为空' },
              { pattern: /^https?:\/\//, message: '必须以 http:// 或 https:// 开头' },
            ]}
          >
            <Input placeholder="https://argocd-dev.example.com" />
          </Form.Item>
          <Form.Item
            name="argocd_token"
            label="ArgoCD API Token"
            rules={isCreate ? [{ required: true, message: 'ArgoCD Token 不能为空' }] : undefined}
            extra={isCreate ? undefined : '留空则不修改，填写新值将覆盖旧值（加密存储）'}
          >
            <Input.TextArea
              rows={2}
              placeholder={
                isCreate ? 'ArgoCD 项目/账户 Token' : '已配置，留空则不修改；粘贴新 Token 将覆盖旧值'
              }
            />
          </Form.Item>
          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 12 }}>
            <Form.Item
              name="argocd_destination_server"
              label="ArgoCD 目标集群地址"
              extra="同集群保持 https://kubernetes.default.svc；单中心管多集群时填目标集群地址"
            >
              <Input placeholder="https://kubernetes.default.svc" />
            </Form.Item>
            <Form.Item
              name="argocd_project"
              label="ArgoCD Project"
              extra="默认 default 开箱即用；多环境权限隔离时填对应 AppProject"
            >
              <Input placeholder="default" />
            </Form.Item>
          </div>
          <GitOpsRepoFields enabled={active} />
        </>
      )}
      <Divider plain orientation="left">
        应用接入默认配置（可选）
      </Divider>
      <EnvironmentDefaultFields enabled={active} isHost={isHost} />
      <Divider plain orientation="left">
        发布归档与资源治理（FinOps）
      </Divider>
      <Form.Item
        name="auto_archive_git_tag"
        label="上线成功后给源码仓补打归档 Git Tag"
        valuePropName="checked"
        extra="开启后，每次在该环境发布成功且包含有效源码 Commit 时，自动向源码 GitLab 仓库创建可追溯归档 Tag"
      >
        <Switch aria-label="上线成功后给源码仓补打归档 Git Tag" />
      </Form.Item>
      {autoArchiveGitTag && (
        <Form.Item
          name="archive_git_tag_prefix"
          label="归档 Git Tag 前缀"
          extra="自动生成的归档标签格式为 <前缀><环境>-<时间/版本>，默认 release-"
        >
          <Input placeholder="如 release- 或 prod-（留空默认 release-）" />
        </Form.Item>
      )}
      {!isHost && !isProduction && (
        <>
          <Form.Item
            name="auto_sleep_enabled"
            label="非生产定时自动休眠 / 唤醒 (FinOps)"
            valuePropName="checked"
            extra="仅非生产 K8s 环境可用：夜间/周末按 Cron 定时将工作负载缩容至 0 释放算力，工作时段自动按原副本数唤醒"
          >
            <Switch aria-label="非生产定时自动休眠 / 唤醒" />
          </Form.Item>
          {autoSleepEnabled && (
            <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 12 }}>
              <Form.Item
                name="auto_sleep_cron"
                label="定时休眠 Cron（5 位表达式）"
                rules={[{ required: true, message: '请填写定时休眠 Cron 表达式' }]}
                extra="例如 0 22 * * 1-5（工作日每晚 22:00 缩容至 0）"
              >
                <Input placeholder="如 0 22 * * *" />
              </Form.Item>
              <Form.Item
                name="auto_wake_cron"
                label="定时唤醒 Cron（可选）"
                extra="例如 0 8 * * 1-5（工作日早 08:00 自动恢复，留空仅手动唤醒）"
              >
                <Input placeholder="如 0 8 * * 1-5（可选）" />
              </Form.Item>
            </div>
          )}
        </>
      )}
      <Divider plain orientation="left">
        审批策略
      </Divider>
      <ApprovalFields requireApproval={requireApproval} />
    </>
  )
}

export function CreateEnvironmentModal({
  open,
  onClose,
  onSuccess,
}: {
  open: boolean
  onClose: () => void
  onSuccess: () => void | Promise<void>
}) {
  const [form] = Form.useForm<EnvironmentFormValues>()
  const requireApproval = Form.useWatch('require_approval', form) ?? false
  const envType = Form.useWatch('env_type', form) ?? 'gitops'
  const isHost = envType === 'host'

  useEffect(() => {
    form.resetFields()
  }, [open, form])

  const createMutation = useMutation({
    mutationFn: (values: EnvironmentFormValues) =>
      createEnvironment({
        ...values,
        env_type: values.env_type || 'gitops',
        host_tags: values.env_type === 'host' ? (values.host_tags ?? []) : undefined,
        build_env_id: values.build_env_id || undefined,
        argocd_destination_server:
          values.env_type === 'host'
            ? undefined
            : values.argocd_destination_server?.trim() || 'https://kubernetes.default.svc',
        argocd_project:
          values.env_type === 'host' ? undefined : values.argocd_project?.trim() || 'default',
        gitops_repo_id: values.env_type === 'host' ? undefined : values.gitops_repo_id || undefined,
        gitops_branch:
          values.env_type === 'host' ? undefined : values.gitops_branch?.trim() || undefined,
        sort_order: values.sort_order ?? 0,
        promote_from_env_id: values.promote_from_env_id || undefined,
        allow_create_namespace:
          values.env_type === 'host' ? undefined : (values.allow_create_namespace ?? true),
        allow_pod_exec: values.env_type === 'host' ? undefined : (values.allow_pod_exec ?? false),
        is_frozen: values.is_frozen ?? false,
        freeze_reason: values.is_frozen ? values.freeze_reason?.trim() || '' : '',
        allowed_deploy_roles: values.allowed_deploy_roles ?? [],
        require_promoted_artifact: values.require_promoted_artifact ?? false,
        kubeconfig_expires_at:
          values.env_type === 'host'
            ? undefined
            : values.kubeconfig_expires_at
              ? values.kubeconfig_expires_at.toISOString()
              : null,
        buildkit_mode: values.env_type === 'host' ? undefined : (values.buildkit_mode || 'job'),
        buildkit_daemon_addr:
          values.env_type === 'host' || values.buildkit_mode !== 'daemon'
            ? undefined
            : values.buildkit_daemon_addr?.trim() || undefined,
        auto_archive_git_tag: Boolean(values.auto_archive_git_tag),
        ...(values.auto_archive_git_tag && values.archive_git_tag_prefix?.trim()
          ? { archive_git_tag_prefix: values.archive_git_tag_prefix.trim() }
          : {}),
        ...(values.env_type !== 'host' && !values.is_production && values.auto_sleep_enabled
          ? {
              auto_sleep_enabled: true,
              auto_sleep_cron: values.auto_sleep_cron?.trim() || undefined,
              auto_wake_cron: values.auto_wake_cron?.trim() || undefined,
            }
          : { auto_sleep_enabled: false }),
        approval_steps_config: normalizeApprovalChain(values),
      }),
    onSuccess: async () => {
      message.success(isHost ? 'Docker 主机环境创建成功' : '环境创建成功，密钥已加密存储')
      await onSuccess()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  return (
    <Modal
      title="新建环境"
      open={open}
      onCancel={onClose}
      onOk={() => form.submit()}
      confirmLoading={createMutation.isPending}
      okText="创建"
      cancelText="取消"
      destroyOnHidden
      centered
      width="min(640px, 94vw)"
      styles={{ body: { maxHeight: 'calc(100vh - 220px)', overflowY: 'auto', paddingRight: 8 } }}
    >
      <Form
        form={form}
        preserve={false}
        layout="vertical"
        autoComplete="off"
        initialValues={{
          env_type: 'gitops',
          host_tags: [],
          argocd_destination_server: 'https://kubernetes.default.svc',
          argocd_project: 'default',
          sort_order: 0,
          allow_create_namespace: true,
          allow_pod_exec: false,
          is_frozen: false,
          freeze_reason: '',
          allowed_deploy_roles: [],
          require_promoted_artifact: false,
          kubeconfig_expires_at: null,
          buildkit_mode: 'job',
          buildkit_daemon_addr: '',
          auto_archive_git_tag: false,
          archive_git_tag_prefix: 'release-',
          auto_sleep_enabled: false,
          auto_sleep_cron: '',
          auto_wake_cron: '',
          is_active: true,
          is_production: false,
          require_approval: false,
          rollback_require_approval: false,
          default_approvers: [],
          approval_mode: 'single',
          approval_steps_config: [],
        }}
        onFinish={(values) => createMutation.mutate(values)}
        onValuesChange={(changed: Partial<EnvironmentFormValues>) => {
          // 名称含 prod 时预填生产开关；用户手动拨过开关后不再覆盖
          if (changed.name !== undefined && !form.isFieldTouched('is_production')) {
            const nextProd = changed.name.toLowerCase().includes('prod')
            form.setFieldValue('is_production', nextProd)
            if (nextProd) form.setFieldValue('auto_sleep_enabled', false)
          }
          if (changed.is_production === true) {
            form.setFieldValue('auto_sleep_enabled', false)
          }
          // 切换环境类型时清空默认流水线模板，避免 K8s 与 Host 模板错配
          if (changed.env_type !== undefined) {
            form.setFieldValue('default_pipeline_template_id', undefined)
          }
        }}
        onFinishFailed={({ errorFields }) => {
          if (errorFields[0]) form.scrollToField(errorFields[0].name)
        }}
      >
        <EnvironmentFormBody
          mode="create"
          isHost={isHost}
          active={open}
          requireApproval={requireApproval}
        />
      </Form>
    </Modal>
  )
}

function envToFormValues(env: Environment): EnvironmentFormValues {
  return {
    name: env.name,
    env_type: env.env_type ?? 'gitops',
    host_tags: env.host_tags ?? [],
    build_env_id: env.build_env_id ?? undefined,
    k8s_cluster_url: env.k8s_cluster_url,
    kubeconfig: undefined,
    argocd_url: env.argocd_url,
    argocd_token: undefined,
    argocd_destination_server: env.argocd_destination_server || 'https://kubernetes.default.svc',
    argocd_project: env.argocd_project || 'default',
    gitops_repo_id: env.gitops_repo_id || undefined,
    gitops_branch: env.gitops_branch || undefined,
    is_active: env.is_active,
    is_production: env.is_production,
    sort_order: env.sort_order ?? 0,
    promote_from_env_id: env.promote_from_env_id ?? undefined,
    allow_create_namespace: env.allow_create_namespace ?? true,
    allow_pod_exec: env.allow_pod_exec ?? false,
    is_frozen: env.is_frozen ?? false,
    freeze_reason: env.freeze_reason ?? '',
    allowed_deploy_roles: env.allowed_deploy_roles ?? [],
    require_promoted_artifact: env.require_promoted_artifact ?? false,
    kubeconfig_expires_at: env.kubeconfig_expires_at ? dayjs(env.kubeconfig_expires_at) : null,
    buildkit_mode: env.buildkit_mode || 'job',
    buildkit_daemon_addr: env.buildkit_daemon_addr || '',
    default_registry_credential_id: env.default_registry_credential_id || undefined,
    default_registry_project: env.default_registry_project || undefined,
    default_namespace: env.default_namespace || undefined,
    default_pipeline_template_id: env.default_pipeline_template_id || undefined,
    auto_archive_git_tag: env.auto_archive_git_tag ?? false,
    archive_git_tag_prefix: env.archive_git_tag_prefix || 'release-',
    auto_sleep_enabled: env.is_production ? false : (env.auto_sleep_enabled ?? false),
    auto_sleep_cron: env.auto_sleep_cron || '',
    auto_wake_cron: env.auto_wake_cron || '',
    ...approvalFormDefaults(env),
  }
}

export function EditEnvironmentModal({
  env,
  onClose,
  onSuccess,
}: {
  env: Environment | null
  onClose: () => void
  onSuccess: () => void | Promise<void>
}) {
  const [form] = Form.useForm<EnvironmentFormValues>()
  const requireApproval = Form.useWatch('require_approval', form) ?? false
  const isHost = (env?.env_type ?? 'gitops') === 'host'

  useEffect(() => {
    form.resetFields()
    if (env) {
      form.setFieldsValue(envToFormValues(env))
    }
  }, [env, form])

  const updateMutation = useMutation({
    mutationFn: (values: EnvironmentFormValues) =>
      updateEnvironment(env!.id, {
        name: values.name,
        host_tags: isHost ? (values.host_tags ?? []) : undefined,
        build_env_id: values.build_env_id ?? '',
        k8s_cluster_url: isHost ? undefined : values.k8s_cluster_url,
        kubeconfig: !isHost && values.kubeconfig?.trim() ? values.kubeconfig.trim() : undefined,
        argocd_url: isHost ? undefined : values.argocd_url,
        argocd_token: !isHost && values.argocd_token?.trim() ? values.argocd_token.trim() : undefined,
        argocd_destination_server: isHost
          ? undefined
          : values.argocd_destination_server?.trim() || 'https://kubernetes.default.svc',
        argocd_project: isHost ? undefined : values.argocd_project?.trim() || 'default',
        gitops_repo_id: isHost ? undefined : (values.gitops_repo_id ?? ''),
        gitops_branch: isHost ? undefined : (values.gitops_branch?.trim() ?? ''),
        is_active: values.is_active,
        is_production: values.is_production,
        sort_order: values.sort_order ?? 0,
        promote_from_env_id: values.promote_from_env_id ?? '',
        allow_create_namespace: isHost ? undefined : (values.allow_create_namespace ?? true),
        allow_pod_exec: isHost ? undefined : (values.allow_pod_exec ?? false),
        is_frozen: values.is_frozen ?? false,
        freeze_reason: values.is_frozen ? values.freeze_reason?.trim() || '' : '',
        allowed_deploy_roles: values.allowed_deploy_roles ?? [],
        require_promoted_artifact: values.require_promoted_artifact ?? false,
        kubeconfig_expires_at: isHost
          ? undefined
          : values.kubeconfig_expires_at
            ? values.kubeconfig_expires_at.toISOString()
            : null,
        buildkit_mode: isHost ? undefined : (values.buildkit_mode || 'job'),
        buildkit_daemon_addr: isHost
          ? undefined
          : values.buildkit_mode === 'daemon'
            ? values.buildkit_daemon_addr?.trim() || ''
            : '',
        require_approval: values.require_approval,
        rollback_require_approval: values.rollback_require_approval,
        default_approvers: values.default_approvers ?? [],
        approval_steps_config: normalizeApprovalChain(values),
        default_registry_credential_id: values.default_registry_credential_id ?? '',
        default_registry_project: values.default_registry_project ?? '',
        default_namespace: isHost ? '' : (values.default_namespace ?? ''),
        default_pipeline_template_id: values.default_pipeline_template_id ?? '',
        auto_archive_git_tag: Boolean(values.auto_archive_git_tag),
        archive_git_tag_prefix: values.auto_archive_git_tag
          ? (values.archive_git_tag_prefix?.trim() || 'release-')
          : '',
        auto_sleep_enabled: !isHost && !values.is_production ? Boolean(values.auto_sleep_enabled) : false,
        auto_sleep_cron:
          !isHost && !values.is_production && values.auto_sleep_enabled
            ? (values.auto_sleep_cron?.trim() || '')
            : '',
        auto_wake_cron:
          !isHost && !values.is_production && values.auto_sleep_enabled
            ? (values.auto_wake_cron?.trim() || '')
            : '',
      }),
    onSuccess: async () => {
      message.success('环境已更新')
      await onSuccess()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  return (
    <Modal
      title={`编辑环境 - ${env?.name ?? ''}`}
      open={!!env}
      onCancel={onClose}
      onOk={() => form.submit()}
      confirmLoading={updateMutation.isPending}
      okText="保存"
      cancelText="取消"
      destroyOnHidden
      centered
      width="min(640px, 94vw)"
      styles={{ body: { maxHeight: 'calc(100vh - 220px)', overflowY: 'auto', paddingRight: 8 } }}
    >
      <Form
        form={form}
        preserve={false}
        layout="vertical"
        autoComplete="off"
        initialValues={env ? envToFormValues(env) : undefined}
        onValuesChange={(changed: Partial<EnvironmentFormValues>) => {
          if (changed.is_production === true) {
            form.setFieldValue('auto_sleep_enabled', false)
          }
        }}
        onFinish={(values) => updateMutation.mutate(values)}
        onFinishFailed={({ errorFields }) => {
          if (errorFields[0]) form.scrollToField(errorFields[0].name)
        }}
      >
        <EnvironmentFormBody
          mode="edit"
          isHost={isHost}
          active={!!env}
          requireApproval={requireApproval}
          currentEnvId={env?.id}
        />
      </Form>
    </Modal>
  )
}
