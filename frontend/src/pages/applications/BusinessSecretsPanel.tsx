import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  CloudSyncOutlined,
  DeleteOutlined,
  EditOutlined,
  KeyOutlined,
  LockOutlined,
  MinusCircleOutlined,
  PlusOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Form,
  Input,
  Modal,
  Popconfirm,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { extractErrorMessage } from '../../api/client'
import { queryKeys } from '../../api/queryKeys'
import {
  createApplicationSecret,
  deleteApplicationSecret,
  listApplicationSecrets,
  syncApplicationSecret,
  updateApplicationSecret,
} from '../../api/secrets'
import { PERM, hasPerm } from '../../auth/permissions'
import DisabledWithReason from '../../components/DisabledWithReason'
import EmptyState from '../../components/EmptyState'
import { useAuthStore } from '../../stores/authStore'
import { fontMono, ui } from '../../theme/tokens'
import type { Application, ApplicationEnvPermissions } from '../../types/application'
import type { ApplicationSecretItem } from '../../types/secret'
import { resolveEnvActionPermission } from '../../utils/envPermissions'

interface BusinessSecretsPanelProps {
  app: Application
  environmentId?: string
  environmentName?: string
  envPermissions?: ApplicationEnvPermissions
}

interface SecretEntryFormItem {
  key: string
  value: string
}

interface SecretFormValues {
  secret_name: string
  description?: string
  attach_env_from: boolean
  sync_now: boolean
  entries: SecretEntryFormItem[]
}

const RESERVED_SECRET_PREFIX = 'unideploy-regcred-'
const SECRET_NAME_PATTERN = /^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$/

export default function BusinessSecretsPanel({
  app,
  environmentId,
  environmentName,
  envPermissions,
}: BusinessSecretsPanelProps) {
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canEditBase = hasPerm(user, permissions, PERM.ApplicationsEdit)
  const editPerm = resolveEnvActionPermission(
    envPermissions,
    'edit_secrets',
    canEditBase,
    '当前账号无管理业务加密 Secret 权限（applications:edit），请联系管理员',
  )

  const [modalOpen, setModalOpen] = useState(false)
  const [editingSecret, setEditingSecret] = useState<ApplicationSecretItem | null>(null)
  const [syncingId, setSyncingId] = useState<string | null>(null)
  const [deletingId, setDeletingId] = useState<string | null>(null)
  const [form] = Form.useForm<SecretFormValues>()

  const listQuery = useQuery({
    queryKey: environmentId
      ? queryKeys.businessSecrets.byAppEnv(app.id, environmentId)
      : ['application-business-secrets-empty', app.id],
    queryFn: () => listApplicationSecrets(app.id, environmentId!),
    enabled: !!environmentId,
  })

  const invalidateList = () => {
    if (environmentId) {
      return queryClient.invalidateQueries({
        queryKey: queryKeys.businessSecrets.byAppEnv(app.id, environmentId),
      })
    }
    return Promise.resolve()
  }

  const saveMutation = useMutation({
    mutationFn: async (values: SecretFormValues) => {
      const data: Record<string, string> = {}
      const seen = new Set<string>()
      for (const entry of values.entries ?? []) {
        const k = (entry?.key ?? '').trim()
        const v = entry?.value ?? ''
        if (!k && !v) continue
        if (!k) throw new Error('密钥 Key 不能为空')
        if (seen.has(k)) throw new Error(`存在重复的密钥键名：${k}`)
        seen.add(k)
        data[k] = v
      }

      if (!editingSecret) {
        if (Object.keys(data).length === 0) {
          throw new Error('请至少添加一组密钥键值对')
        }
        return createApplicationSecret(app.id, {
          environment_id: environmentId!,
          secret_name: values.secret_name.trim(),
          description: values.description?.trim() || undefined,
          data,
          attach_env_from: values.attach_env_from,
          sync_now: values.sync_now,
        })
      }

      return updateApplicationSecret(app.id, editingSecret.id, {
        environment_id: environmentId!,
        secret_name: editingSecret.secret_name,
        description: values.description?.trim() || '',
        attach_env_from: values.attach_env_from,
        sync_now: values.sync_now,
        ...(Object.keys(data).length > 0 ? { data } : {}),
      })
    },
    onSuccess: () => {
      message.success(editingSecret ? '加密 Secret 已更新' : '加密 Secret 已创建')
      setModalOpen(false)
      setEditingSecret(null)
      form.resetFields()
      void invalidateList()
    },
    onError: (err) => {
      message.error(err instanceof Error && !('isAxiosError' in err) ? err.message : extractErrorMessage(err))
    },
  })

  const deleteMutation = useMutation({
    mutationFn: (secretId: string) => {
      setDeletingId(secretId)
      return deleteApplicationSecret(app.id, secretId)
    },
    onSuccess: () => {
      message.success('加密 Secret 已删除')
      void invalidateList()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
    onSettled: () => setDeletingId(null),
  })

  const syncMutation = useMutation({
    mutationFn: (secretId: string) => {
      setSyncingId(secretId)
      return syncApplicationSecret(app.id, secretId)
    },
    onSuccess: (updated) => {
      if (updated.last_sync_error) {
        message.warning(`同步完成但存在告警：${updated.last_sync_error}`)
      } else {
        message.success(`Secret「${updated.secret_name}」已通过窄权限 SSA 同步到集群`)
      }
      void invalidateList()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
    onSettled: () => setSyncingId(null),
  })

  const openCreateModal = () => {
    setEditingSecret(null)
    form.resetFields()
    form.setFieldsValue({
      secret_name: '',
      description: '',
      attach_env_from: true,
      sync_now: true,
      entries: [{ key: '', value: '' }],
    })
    setModalOpen(true)
  }

  const openEditModal = (item: ApplicationSecretItem) => {
    setEditingSecret(item)
    form.resetFields()
    // 绝不回显旧明文：更新弹窗的键值对列表默认置空
    form.setFieldsValue({
      secret_name: item.secret_name,
      description: item.description || '',
      attach_env_from: item.attach_env_from,
      sync_now: true,
      entries: [],
    })
    setModalOpen(true)
  }

  if (!environmentId) {
    return (
      <Alert
        type="info"
        showIcon
        message="请先在顶部选择或接入一个 GitOps 部署环境，即可管理该环境的业务加密 Secret。"
      />
    )
  }

  const items = listQuery.data?.items ?? []

  const columns: ColumnsType<ApplicationSecretItem> = [
    {
      title: 'Secret 名称',
      dataIndex: 'secret_name',
      width: 210,
      render: (name: string, row) => (
        <div>
          <Space size={6}>
            <KeyOutlined style={{ color: ui.primaryText }} />
            <Typography.Text strong className="ud-mono">
              {name}
            </Typography.Text>
          </Space>
          {row.description && (
            <div>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                {row.description}
              </Typography.Text>
            </div>
          )}
        </div>
      ),
    },
    {
      title: '密钥键名（只写不回显）',
      dataIndex: 'keys',
      width: 220,
      render: (keys: string[]) =>
        keys && keys.length > 0 ? (
          <Space size={[4, 4]} wrap>
            {keys.map((k) => (
              <Tag key={k} style={{ marginInlineEnd: 0, fontFamily: fontMono }}>
                {k}
              </Tag>
            ))}
          </Space>
        ) : (
          <Typography.Text type="secondary">-</Typography.Text>
        ),
    },
    {
      title: '注入方式',
      dataIndex: 'attach_env_from',
      width: 110,
      render: (attach: boolean) =>
        attach ? (
          <Tag color="blue" style={{ marginInlineEnd: 0 }}>
            envFrom
          </Tag>
        ) : (
          <Tag style={{ marginInlineEnd: 0 }}>手工引用</Tag>
        ),
    },
    {
      title: '集群同步状态',
      key: 'sync_status',
      width: 200,
      render: (_, row) => {
        if (row.last_sync_error) {
          return (
            <Tooltip title={row.last_sync_error}>
              <Space direction="vertical" size={2}>
                <Tag color="error" style={{ marginInlineEnd: 0 }}>
                  同步失败
                </Tag>
                <Typography.Text type="danger" style={{ fontSize: 12 }} ellipsis>
                  {row.last_sync_error}
                </Typography.Text>
              </Space>
            </Tooltip>
          )
        }
        if (row.last_synced_at) {
          return (
            <Space direction="vertical" size={2}>
              <Tag color="success" style={{ marginInlineEnd: 0 }}>
                已同步
              </Tag>
              <Typography.Text type="secondary" style={{ fontSize: 12, fontFamily: fontMono }}>
                {dayjs(row.last_synced_at).format('MM-DD HH:mm:ss')}
              </Typography.Text>
            </Space>
          )
        }
        return (
          <Tag color="default" style={{ marginInlineEnd: 0 }}>
            未同步
          </Tag>
        )
      },
    },
    {
      title: '操作',
      key: 'actions',
      width: 280,
      align: 'right',
      render: (_, row) => (
        <Space size={6} wrap>
          {editPerm.allowed ? (
            <Button
              size="small"
              icon={<CloudSyncOutlined />}
              loading={syncingId === row.id}
              onClick={() => syncMutation.mutate(row.id)}
            >
              立即同步到集群
            </Button>
          ) : (
            <DisabledWithReason reason={editPerm.reason}>
              <Button size="small" icon={<CloudSyncOutlined />} disabled>
                立即同步到集群
              </Button>
            </DisabledWithReason>
          )}
          {editPerm.allowed ? (
            <Button size="small" icon={<EditOutlined />} onClick={() => openEditModal(row)}>
              更新密钥
            </Button>
          ) : (
            <DisabledWithReason reason={editPerm.reason}>
              <Button size="small" icon={<EditOutlined />} disabled>
                更新密钥
              </Button>
            </DisabledWithReason>
          )}
          {editPerm.allowed ? (
            <Popconfirm
              title={`确定删除加密 Secret「${row.secret_name}」？`}
              description="删除后平台将移除加密密文记录（请确认工作负载不再依赖该 Secret）。"
              okText="删除"
              okButtonProps={{ danger: true }}
              cancelText="取消"
              onConfirm={() => deleteMutation.mutate(row.id)}
            >
              <Button
                size="small"
                danger
                icon={<DeleteOutlined />}
                loading={deletingId === row.id}
              >
                删除
              </Button>
            </Popconfirm>
          ) : (
            <DisabledWithReason reason={editPerm.reason}>
              <Button size="small" danger icon={<DeleteOutlined />} disabled>
                删除
              </Button>
            </DisabledWithReason>
          )}
        </Space>
      ),
    },
  ]

  return (
    <Space direction="vertical" size={14} style={{ width: '100%' }}>
      <Alert
        type="info"
        showIcon
        icon={<LockOutlined />}
        data-testid="secrets-security-banner"
        message="加密 Secret 安全托管声明"
        description="所有密钥仅在平台 PostgreSQL 中 AES-256-GCM 加密存储并只写不回显，绝不进入 GitLab 仓库，仅通过集群窄权限 SSA 下发"
      />

      {listQuery.isError && (
        <Alert
          type="error"
          showIcon
          message={`加密 Secret 加载失败：${extractErrorMessage(listQuery.error)}`}
          action={
            <Button size="small" onClick={() => void listQuery.refetch()}>
              重试
            </Button>
          }
        />
      )}

      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          flexWrap: 'wrap',
          gap: 8,
        }}
      >
        <Typography.Text strong>
          {environmentName ? `${environmentName} 环境业务加密 Secret` : '业务加密 Secret'}
        </Typography.Text>
        <Space size={8}>
          <Button
            icon={<ReloadOutlined />}
            loading={listQuery.isFetching}
            onClick={() => void listQuery.refetch()}
          >
            刷新
          </Button>
          {editPerm.allowed ? (
            <Button type="primary" icon={<PlusOutlined />} onClick={openCreateModal}>
              新建加密 Secret
            </Button>
          ) : (
            <DisabledWithReason reason={editPerm.reason}>
              <Button type="primary" icon={<PlusOutlined />} disabled>
                新建加密 Secret
              </Button>
            </DisabledWithReason>
          )}
        </Space>
      </div>

      <Table<ApplicationSecretItem>
        rowKey="id"
        size="middle"
        loading={listQuery.isLoading}
        dataSource={items}
        columns={columns}
        scroll={{ x: 'max-content' }}
        pagination={false}
        locale={{
          emptyText: (
            <EmptyState
              kind="detail"
              description="当前环境尚未创建业务加密 Secret，可安全托管数据库密码、API Key 等敏感配置"
            />
          ),
        }}
      />

      <Modal
        title={editingSecret ? `更新加密 Secret · ${editingSecret.secret_name}` : '新建加密 Secret'}
        open={modalOpen}
        width="min(660px, 94vw)"
        okText={editingSecret ? '保存更新' : '创建并加密存储'}
        cancelText="取消"
        confirmLoading={saveMutation.isPending}
        onCancel={() => {
          if (!saveMutation.isPending) setModalOpen(false)
        }}
        onOk={() => form.submit()}
        destroyOnHidden
      >
        <Form
          form={form}
          layout="vertical"
          autoComplete="off"
          onFinish={(values) => saveMutation.mutate(values)}
        >
          {editingSecret && (
            <Alert
              type="warning"
              showIcon
              style={{ marginBottom: 14 }}
              message="只写不回显策略"
              description={
                <div>
                  <div>出于安全规范，历史密钥明文不会回显。留空下方键值对列表仅更新说明与注入配置；填写新键值对将覆盖更新对应密文。</div>
                  {editingSecret.keys.length > 0 && (
                    <Space size={[4, 4]} wrap style={{ marginTop: 6 }}>
                      <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                        当前已存键名：
                      </Typography.Text>
                      {editingSecret.keys.map((k) => (
                        <Tag key={k} style={{ marginInlineEnd: 0, fontFamily: fontMono }}>
                          {k}
                        </Tag>
                      ))}
                    </Space>
                  )}
                </div>
              }
            />
          )}

          <Form.Item
            name="secret_name"
            label="Secret 名称"
            rules={[
              { required: true, message: '请输入 Secret 名称' },
              {
                validator: async (_, val: string | undefined) => {
                  const trimmed = (val ?? '').trim()
                  if (!trimmed) return
                  if (trimmed.startsWith(RESERVED_SECRET_PREFIX)) {
                    throw new Error(`禁止使用平台保留前缀 ${RESERVED_SECRET_PREFIX}`)
                  }
                  if (!SECRET_NAME_PATTERN.test(trimmed)) {
                    throw new Error('仅允许小写字母、数字、中划线和点，且以字母或数字开头结尾')
                  }
                },
              },
            ]}
          >
            <Input
              disabled={!!editingSecret}
              placeholder="例如 app-db-credentials"
              style={{ fontFamily: fontMono }}
            />
          </Form.Item>

          <Form.Item name="description" label="用途说明（可选）">
            <Input maxLength={200} placeholder="如：生产数据库连接与 Redis 鉴权密码" />
          </Form.Item>

          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 12 }}>
            <Form.Item
              name="attach_env_from"
              label="通过 envFrom 注入环境变量"
              valuePropName="checked"
            >
              <Switch aria-label="通过 envFrom 注入环境变量" />
            </Form.Item>
            <Form.Item
              name="sync_now"
              label="保存后立即同步到集群"
              valuePropName="checked"
            >
              <Switch aria-label="保存后立即同步到集群" />
            </Form.Item>
          </div>

          <Typography.Text strong style={{ display: 'block', marginBottom: 8 }}>
            密钥键值对（密码框输入，提交后 AES-256-GCM 加密）
          </Typography.Text>
          <Form.List name="entries">
            {(fields, { add, remove }) => (
              <Space direction="vertical" size={8} style={{ width: '100%' }}>
                {fields.map(({ key, name, ...restField }) => (
                  <div
                    key={key}
                    style={{
                      display: 'grid',
                      gridTemplateColumns: '1fr 1.3fr auto',
                      gap: 8,
                      alignItems: 'start',
                    }}
                  >
                    <Form.Item
                      {...restField}
                      name={[name, 'key']}
                      style={{ marginBottom: 0 }}
                      rules={[{ required: true, message: '请输入 Key' }]}
                    >
                      <Input
                        placeholder="键名，如 DB_PASSWORD"
                        style={{ fontFamily: fontMono }}
                      />
                    </Form.Item>
                    <Form.Item
                      {...restField}
                      name={[name, 'value']}
                      style={{ marginBottom: 0 }}
                      rules={[{ required: true, message: '请输入密钥值' }]}
                    >
                      <Input.Password
                        placeholder="输入敏感值（提交后不回显）"
                        autoComplete="new-password"
                      />
                    </Form.Item>
                    <Button
                      type="text"
                      danger
                      aria-label="移除键值"
                      icon={<MinusCircleOutlined />}
                      onClick={() => remove(name)}
                    />
                  </div>
                ))}
                <Button
                  type="dashed"
                  block
                  icon={<PlusOutlined />}
                  onClick={() => add({ key: '', value: '' })}
                >
                  添加密钥键值
                </Button>
              </Space>
            )}
          </Form.List>
        </Form>
      </Modal>
    </Space>
  )
}
