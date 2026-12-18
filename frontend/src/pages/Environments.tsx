import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ApiOutlined,
  AuditOutlined,
  CheckCircleOutlined,
  CloseCircleOutlined,
  CopyOutlined,
  DeleteOutlined,
  EditOutlined,
  PlusOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Divider,
  Form,
  Input,
  Modal,
  Popconfirm,
  Radio,
  Select,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import {
  createEnvironment,
  deleteEnvironment,
  listEnvironments,
  testEnvironmentConnection,
  updateEnvironment,
} from '../api/environments'
import { listRoles } from '../api/settings'
import { listUsers } from '../api/users'
import { extractErrorMessage } from '../api/client'
import { getDashboardEnvironments } from '../api/dashboard'
import { PERM, hasPerm } from '../auth/permissions'
import { useAuthStore } from '../stores/authStore'
import DisabledWithReason from '../components/DisabledWithReason'
import EmptyState from '../components/EmptyState'
import PrimaryButton from '../components/ui/PrimaryButton'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import RelativeTime from '../components/ui/RelativeTime'
import StatusPill from '../components/ui/StatusPill'
import type { ApprovalStepConfig, ConnectionTestResult, Environment } from '../types/environment'

type ConnState = { status: 'ok' | 'failed'; result: ConnectionTestResult }

/** 环境地址只展示主机名，完整值在复制/Tooltip 中保留，避免长串截断无法辨识 */function hostOf(value?: string) {
  if (!value) return '-'
  try {
    return new URL(value).host
  } catch {
    return value.replace(/^https?:\/\//, '').split('/')[0]
  }
}

/** 删除确认描述：counts 显示有关联时前置提示关联明细，与后端删除 409 文案呼应 */
function deleteDescription(env: Environment): string {
  const c = env.counts
  if (c && (c.applications > 0 || c.deployments > 0 || c.registered_takeovers > 0)) {
    return `该环境存在 ${c.applications} 个应用 / ${c.deployments} 条部署 / ${c.registered_takeovers} 个接管绑定,删除后需先处理关联`
  }
  return '软删除，历史部署记录将保留'
}

export default function EnvironmentsPage() {
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const storedPermissions = useAuthStore((s) => s.permissions)
  const [activeFilter, setActiveFilter] = useState<boolean | undefined>(undefined)
  const [createOpen, setCreateOpen] = useState(false)
  const [editingEnv, setEditingEnv] = useState<Environment | null>(null)
  const [connStates, setConnStates] = useState<Record<string, ConnState>>({})
  const [testingId, setTestingId] = useState<string | null>(null)
  const canManage = hasPerm(user, storedPermissions, PERM.EnvironmentsManage)

  const { data, isFetching, isError, error, refetch } = useQuery({
    queryKey: ['environments', activeFilter],
    queryFn: () =>
      listEnvironments(activeFilter === undefined ? undefined : { is_active: activeFilter }),
  })

  // 连通状态主动检测：复用仪表盘环境健康的 cluster_status（后端探活结果），
  // 120s 轮询兜底；手动「测试连通」的细粒度结果优先展示
  const healthQuery = useQuery({
    queryKey: ['dashboard-environments'],
    queryFn: getDashboardEnvironments,
    staleTime: 60_000,
    refetchInterval: 120_000,
  })
  const healthByName = new Map((healthQuery.data ?? []).map((h) => [h.environment, h]))

  const deleteMutation = useMutation({
    mutationFn: deleteEnvironment,
    onSuccess: async () => {
      message.success('环境已删除（软删除，历史数据保留）')
      await queryClient.invalidateQueries({ queryKey: ['environments'] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const handleTest = async (env: Environment) => {
    setTestingId(env.id)
    try {
      const result = await testEnvironmentConnection(env.id)
      setConnStates((prev) => ({
        ...prev,
        [env.id]: { status: result.k8s.ok && result.argocd.ok ? 'ok' : 'failed', result },
      }))
      // 失败信息（如 kubeconfig 报错）是长英文串，Tag 不换行会撑破弹窗，改块级红字
      const errMsg = (msg: string) => (
        <div
          style={{ display: 'inline', color: 'var(--ud-error)', wordBreak: 'break-word' }}
          role="alert"
        >
          <CloseCircleOutlined style={{ marginRight: 6 }} />
          {msg}
        </div>
      )
      Modal.info({
        title: `连通性测试 - ${env.name}`,
        width: 520,
        content: (
          <div style={{ lineHeight: 2 }}>
            <div>
              K8s 集群：
              {result.k8s.ok ? (
                <Tag icon={<CheckCircleOutlined />} color="success">
                  正常（{result.k8s.version}）
                </Tag>
              ) : (
                errMsg(result.k8s.message)
              )}
            </div>
            <div>
              ArgoCD：
              {result.argocd.ok ? (
                <Tag icon={<CheckCircleOutlined />} color="success">
                  正常（{result.argocd.version}）
                </Tag>
              ) : (
                errMsg(result.argocd.message)
              )}
            </div>
          </div>
        ),
      })
    } catch (error) {
      message.error(extractErrorMessage(error))
    } finally {
      setTestingId(null)
    }
  }

  const copyHost = async (value: string) => {
    try {
      await navigator.clipboard.writeText(hostOf(value))
      message.success('已复制环境地址')
    } catch {
      message.error('复制失败，请手动选择地址')
    }
  }

  const columns: ColumnsType<Environment> = [
    {
      title: '环境',
      dataIndex: 'name',
      width: 210,
      render: (name: string, record) => (
        <div>
          <Space size={4} wrap>
            <Tag color="geekblue">{name}</Tag>
            {!record.is_active && <Tag>停用</Tag>}
            {record.counts?.active_deployments ? (
              <StatusPill tone="warning">{record.counts.active_deployments} 在途</StatusPill>
            ) : null}
          </Space>
          {record.k8s_cluster_url && (
            <div className="ud-env-host">
              <span className="ud-mono" title={record.k8s_cluster_url}>
                {hostOf(record.k8s_cluster_url)}
              </span>
              <Tooltip title="复制地址">
                <Button
                  size="small"
                  type="text"
                  icon={<CopyOutlined />}
                  aria-label="复制集群地址"
                  onClick={() => void copyHost(record.k8s_cluster_url!)}
                />
              </Tooltip>
            </div>
          )}
        </div>
      ),
    },
    {
      title: '类型',
      dataIndex: 'is_production',
      width: 96,
      render: (isProduction: boolean) =>
        isProduction ? <Tag color="red">生产</Tag> : <Tag>非生产</Tag>,
    },
    {
      title: '连接',
      key: 'conn',
      width: 104,
      render: (_, record) => {
        const conn = connStates[record.id]
        if (conn) {
          if (conn.status === 'ok') return <StatusPill tone="success">正常</StatusPill>
          return (
            <Tooltip title={`${conn.result.k8s.message} / ${conn.result.argocd.message}`}>
              <StatusPill tone="error">异常</StatusPill>
            </Tooltip>
          )
        }
        const health = healthByName.get(record.name)
        if (health?.cluster_status === 'healthy')
          return <StatusPill tone="success">正常</StatusPill>
        if (health?.cluster_status === 'unhealthy')
          return <StatusPill tone="error">异常</StatusPill>
        return <StatusPill tone="neutral">未测试</StatusPill>
      },
    },
    {
      title: '应用 / 部署',
      dataIndex: 'counts',
      width: 150,
      render: (_, record) => {
        const c = record.counts
        if (!c) return '-'
        return <span className="ud-mono">{`${c.applications} 应用 · ${c.deployments} 部署`}</span>
      },
    },
    {
      title: '审批',
      dataIndex: 'require_approval',
      width: 120,
      render: (requireApproval: boolean, record) => {
        if (!requireApproval) return <Tag>无需审批</Tag>
        const chain = record.approval_steps_config ?? []
        if (chain.length > 0) {
          const chainText = chain
            .map(
              (s, i) =>
                `第${i + 1}步: ${(s.userIds ?? []).concat(s.roles ?? []).join('、') || '未配置'}（${s.mode === 'all' ? '全员' : '任一'}）`,
            )
            .join('\n')
          return (
            <Tooltip title={`审批链:\n${chainText}`}>
              <Tag color="purple" icon={<AuditOutlined />}>
                {chain.length} 级审批链
              </Tag>
            </Tooltip>
          )
        }
        return (
          <Tooltip title={`审批人: ${(record.default_approvers ?? []).join('、') || '未配置'}`}>
            <Tag color="purple" icon={<AuditOutlined />}>
              {(record.default_approvers ?? []).length} 人审批
            </Tag>
          </Tooltip>
        )
      },
    },
    {
      title: '最近检测',
      dataIndex: 'last_connection_at',
      width: 110,
      render: (value: string | null) =>
        value ? <RelativeTime value={value} /> : <span style={{ color: 'var(--ud-text-tertiary)' }}>—</span>,
    },
    {
      title: '操作',
      key: 'action',
      width: 190,
      // 平板宽度下操作列常驻右侧，避免删除按钮落在横向可视区外（设计项 8）
      fixed: 'right' as const,
      render: (_, record) => (
        <Space size={4}>
          {canManage ? (
            <Button
              size="small"
              icon={<ApiOutlined />}
              loading={testingId === record.id}
              onClick={() => handleTest(record)}
            >
              测试连通
            </Button>
          ) : (
            <DisabledWithReason reason="需要 environments:manage 权限">
              <Button size="small" icon={<ApiOutlined />} disabled>
                测试连通
              </Button>
            </DisabledWithReason>
          )}
          {canManage ? (
            <Tooltip title="编辑">
              <Button
                size="small"
                icon={<EditOutlined />}
                aria-label="编辑"
                onClick={() => setEditingEnv(record)}
              />
            </Tooltip>
          ) : (
            <DisabledWithReason reason="需要 environments:manage 权限">
              <Button size="small" icon={<EditOutlined />} disabled aria-label="编辑" />
            </DisabledWithReason>
          )}
          {canManage ? (
            <Popconfirm
              title="确认删除该环境？"
              description={deleteDescription(record)}
              okText="删除"
              okButtonProps={{ danger: true, loading: deleteMutation.isPending }}
              onConfirm={() => deleteMutation.mutateAsync(record.id).catch(() => undefined)}
            >
              <Tooltip title="删除">
                <Button
                  danger
                  size="small"
                  icon={<DeleteOutlined />}
                  aria-label="删除"
                  loading={deleteMutation.isPending}
                />
              </Tooltip>
            </Popconfirm>
          ) : (
            <DisabledWithReason reason="需要 environments:manage 权限">
              <Button danger size="small" icon={<DeleteOutlined />} disabled aria-label="删除" />
            </DisabledWithReason>
          )}
        </Space>
      ),
    },
  ]

  return (
    <div>
      <PageHeader
        title="环境管理"
        subtitle="集群接入、审批策略与连通性"
        extra={
          <Space>
            <Select
              style={{ width: 120 }}
              aria-label="按启用状态筛选"
              value={activeFilter === undefined ? 'all' : activeFilter}
              onChange={(v) => setActiveFilter(v === 'all' ? undefined : (v as boolean))}
              options={[
                { label: '全部环境', value: 'all' },
                { label: '仅启用', value: true },
                { label: '仅停用', value: false },
              ]}
            />
            <Button icon={<ReloadOutlined />} aria-label="刷新环境列表" onClick={() => refetch()} />
            {canManage ? (
              <PrimaryButton icon={<PlusOutlined />} onClick={() => setCreateOpen(true)}>
                新建环境
              </PrimaryButton>
            ) : (
              <DisabledWithReason reason="需要 environments:manage 权限">
                <PrimaryButton icon={<PlusOutlined />} disabled>
                  新建环境
                </PrimaryButton>
              </DisabledWithReason>
            )}
          </Space>
        }
      />
      {isError && (
        <Alert
          type="error"
          showIcon
          style={{ marginBottom: 12 }}
          message="环境列表加载失败"
          description={extractErrorMessage(error)}
          action={
            <Button size="small" onClick={() => void refetch()}>
              重试
            </Button>
          }
        />
      )}
      <GlassCard>
        <Table<Environment>
          rowKey="id"
          columns={columns}
          dataSource={data ?? []}
          loading={isFetching}
          pagination={false}
          scroll={{ x: 960 }}
          locale={{
            emptyText: isError ? (
              <EmptyState description="环境列表加载失败，请稍后重试" />
            ) : (
              <EmptyState
                description="还没有环境，先接入一个 K8s 集群才能部署"
                action={
                  canManage ? { label: '新建环境', onClick: () => setCreateOpen(true) } : undefined
                }
              />
            ),
          }}
        />
      </GlassCard>
      <CreateEnvironmentModal
        open={createOpen}
        onClose={() => setCreateOpen(false)}
        onSuccess={async () => {
          setCreateOpen(false)
          await queryClient.invalidateQueries({ queryKey: ['environments'] })
        }}
      />
      <EditEnvironmentModal
        env={editingEnv}
        onClose={() => setEditingEnv(null)}
        onSuccess={async () => {
          setEditingEnv(null)
          await queryClient.invalidateQueries({ queryKey: ['environments'] })
        }}
      />
    </div>
  )
}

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

/** 审批人/角色下拉选项：按用户名+邮箱搜索选人、下拉选角色（值仍为用户名/角色名，与后端 JSON 结构兼容）。
 *  users:view / settings:view 权限缺失时返回空选项，表单回退为手输 tags。 */
function useApproverOptions() {
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canListUsers = hasPerm(user, permissions, PERM.UsersView)
  const canListRoles = hasPerm(user, permissions, PERM.SettingsView)
  const usersQuery = useQuery({
    queryKey: ['users'],
    queryFn: () => listUsers(),
    enabled: canListUsers,
    retry: false,
  })
  const rolesQuery = useQuery({
    queryKey: ['roles'],
    queryFn: listRoles,
    enabled: canListRoles,
    retry: false,
  })
  const userOptions = (usersQuery.data ?? []).map((u) => ({
    value: u.username,
    label: `${u.username}${u.email ? `（${u.email}）` : ''}`,
  }))
  const roleOptions = (rolesQuery.data ?? []).map((r) => ({
    value: r.name,
    label: `${r.name}${r.is_system ? '' : '（自定义）'}`,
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
      <Form.List name="approval_steps_config">
        {(fields, { add, remove, move }) => (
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

interface CreateEnvironmentFormValues extends ApprovalFormValues {
  name: string
  k8s_cluster_url: string
  kubeconfig: string
  argocd_url: string
  argocd_token: string
  is_active: boolean
  is_production: boolean
}

function CreateEnvironmentModal({
  open,
  onClose,
  onSuccess,
}: {
  open: boolean
  onClose: () => void
  onSuccess: () => void | Promise<void>
}) {
  const [form] = Form.useForm<CreateEnvironmentFormValues>()
  const requireApproval = Form.useWatch('require_approval', form) ?? false

  const createMutation = useMutation({
    mutationFn: (values: CreateEnvironmentFormValues) =>
      createEnvironment({
        ...values,
        approval_steps_config: normalizeApprovalChain(values),
      }),
    onSuccess: async () => {
      message.success('环境创建成功，密钥已加密存储')
      await onSuccess()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  return (
    <Modal
      title="新建环境"
      open={open}
      onCancel={onClose}
      onOk={async () => {
        const values = await form.validateFields()
        createMutation.mutate(values)
      }}
      confirmLoading={createMutation.isPending}
      okText="创建"
      cancelText="取消"
      destroyOnHidden
      width={640}
    >
      <Form
        form={form}
        layout="vertical"
        autoComplete="off"
        initialValues={{
          is_active: true,
          is_production: false,
          require_approval: false,
          rollback_require_approval: false,
          default_approvers: [],
        }}
        onValuesChange={(changed: Partial<CreateEnvironmentFormValues>) => {
          // 名称含 prod 时预填生产开关；用户手动拨过开关后不再覆盖
          if (changed.name !== undefined && !form.isFieldTouched('is_production')) {
            form.setFieldValue('is_production', changed.name.toLowerCase().includes('prod'))
          }
        }}
        onFinishFailed={({ errorFields }) => form.scrollToField(errorFields[0].name)}
      >
        <Divider plain orientation="left">
          集群连接
        </Divider>
        <Form.Item
          name="name"
          label="环境名称"
          rules={[
            { required: true, message: '环境名称不能为空' },
            {
              pattern: /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/,
              message: '仅支持小写字母、数字与中划线（如 dev/test/staging/prod）',
            },
          ]}
        >
          <Input placeholder="dev / test / staging / prod" />
        </Form.Item>
        <ProductionField />
        <Form.Item
          name="k8s_cluster_url"
          label="K8s 集群地址"
          rules={[
            { required: true, message: 'K8s 集群地址不能为空' },
            {
              pattern: /^https?:\/\//,
              message: '必须以 http:// 或 https:// 开头',
            },
          ]}
        >
          <Input placeholder="https://k8s-dev.example.com:6443" />
        </Form.Item>
        <Form.Item
          name="kubeconfig"
          label="kubeconfig（base64 或直接粘贴 YAML）"
          rules={[{ required: true, message: 'kubeconfig 不能为空' }]}
          extra="将以 AES-256-GCM 加密存储，不会在任何接口中回显"
        >
          <Input.TextArea rows={5} placeholder="base64 编码的 kubeconfig 内容" />
        </Form.Item>
        <Form.Item name="is_active" label="启用环境" valuePropName="checked">
          <Switch />
        </Form.Item>
        <Divider plain orientation="left">
          ArgoCD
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
          rules={[{ required: true, message: 'ArgoCD Token 不能为空' }]}
        >
          <Input.TextArea rows={2} placeholder="ArgoCD 项目/账户 Token" />
        </Form.Item>
        <Divider plain orientation="left">
          审批策略
        </Divider>
        <ApprovalFields requireApproval={requireApproval} />
      </Form>
    </Modal>
  )
}

interface EditEnvironmentFormValues extends ApprovalFormValues {
  name: string
  k8s_cluster_url: string
  kubeconfig?: string
  argocd_url: string
  argocd_token?: string
  is_active: boolean
  is_production: boolean
}

function EditEnvironmentModal({
  env,
  onClose,
  onSuccess,
}: {
  env: Environment | null
  onClose: () => void
  onSuccess: () => void | Promise<void>
}) {
  const [form] = Form.useForm<EditEnvironmentFormValues>()
  const requireApproval = Form.useWatch('require_approval', form) ?? false

  const updateMutation = useMutation({
    mutationFn: (values: EditEnvironmentFormValues) =>
      updateEnvironment(env!.id, {
        name: values.name,
        k8s_cluster_url: values.k8s_cluster_url,
        kubeconfig: values.kubeconfig?.trim() ? values.kubeconfig.trim() : undefined,
        argocd_url: values.argocd_url,
        argocd_token: values.argocd_token?.trim() ? values.argocd_token.trim() : undefined,
        is_active: values.is_active,
        is_production: values.is_production,
        require_approval: values.require_approval,
        rollback_require_approval: values.rollback_require_approval,
        default_approvers: values.default_approvers ?? [],
        approval_steps_config: normalizeApprovalChain(values),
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
      onOk={async () => {
        const values = await form.validateFields()
        updateMutation.mutate(values)
      }}
      confirmLoading={updateMutation.isPending}
      okText="保存"
      cancelText="取消"
      destroyOnHidden
      width={640}
    >
      <Form
        form={form}
        layout="vertical"
        autoComplete="off"
        initialValues={
          env
            ? {
                name: env.name,
                k8s_cluster_url: env.k8s_cluster_url,
                argocd_url: env.argocd_url,
                is_active: env.is_active,
                is_production: env.is_production,
                ...approvalFormDefaults(env),
              }
            : undefined
        }
        onFinishFailed={({ errorFields }) => form.scrollToField(errorFields[0].name)}
      >
        <Divider plain orientation="left">
          集群连接
        </Divider>
        <Form.Item
          name="name"
          label="环境名称"
          rules={[{ required: true, message: '环境名称不能为空' }]}
        >
          <Input disabled />
        </Form.Item>
        <ProductionField />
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
          label="kubeconfig"
          extra="留空则不修改，填写新值将覆盖旧值（支持 base64 或直接粘贴 YAML，加密存储）"
        >
          <Input.TextArea
            rows={5}
            placeholder="已配置，留空则不修改；填写新值请粘贴 base64 或 YAML"
          />
        </Form.Item>
        <Form.Item name="is_active" label="启用环境" valuePropName="checked">
          <Switch />
        </Form.Item>
        <Divider plain orientation="left">
          ArgoCD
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
          extra="留空则不修改，填写新值将覆盖旧值（加密存储）"
        >
          <Input.TextArea rows={2} placeholder="已配置，留空则不修改；粘贴新 Token 将覆盖旧值" />
        </Form.Item>
        <Divider plain orientation="left">
          审批策略
        </Divider>
        <ApprovalFields requireApproval={requireApproval} />
      </Form>
    </Modal>
  )
}
