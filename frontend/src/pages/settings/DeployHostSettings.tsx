import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ApiOutlined,
  DeleteOutlined,
  PlusOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import {
  Button,
  Form,
  Input,
  InputNumber,
  Modal,
  Popconfirm,
  Radio,
  Select,
  Skeleton,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import {
  createDeployHost,
  deleteDeployHost,
  listDeployHosts,
  testDeployHost,
  updateDeployHost,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import EmptyState from '../../components/EmptyState'
import QueryState from '../../components/ui/QueryState'
import StatusPill from '../../components/ui/StatusPill'
import type { DeployHost, SSHAuthType } from '../../types/setting'
import SettingsSection from './SettingsSection'

interface HostFormValues {
  name: string
  host: string
  port: number
  username: string
  auth_type: SSHAuthType
  password?: string
  private_key?: string
  known_hosts?: string
  tags?: string[]
  remarks?: string
}

export default function DeployHostSettingsPage() {
  const queryClient = useQueryClient()
  const [modalOpen, setModalOpen] = useState(false)
  const [editing, setEditing] = useState<DeployHost | null>(null)
  const [tagFilter, setTagFilter] = useState<string | undefined>(undefined)
  const [testingId, setTestingId] = useState<string | null>(null)
  const [form] = Form.useForm<HostFormValues>()
  const authType = Form.useWatch('auth_type', form) ?? 'password'

  const listQuery = useQuery({
    queryKey: ['deploy-hosts'],
    queryFn: listDeployHosts,
  })

  useEffect(() => {
    if (!modalOpen) return
    if (editing) {
      form.setFieldsValue({
        name: editing.name,
        host: editing.host,
        port: editing.port,
        username: editing.username,
        auth_type: editing.auth_type,
        password: '',
        private_key: '',
        known_hosts: editing.known_hosts ?? '',
        tags: editing.tags ?? [],
        remarks: editing.remarks ?? '',
      })
    } else {
      form.resetFields()
      form.setFieldsValue({ port: 22, username: 'root', auth_type: 'password', tags: [] })
    }
  }, [editing, form, modalOpen])

  const allTags = useMemo(() => {
    const set = new Set<string>()
    for (const h of listQuery.data ?? []) {
      for (const t of h.tags ?? []) set.add(t)
    }
    return Array.from(set).sort()
  }, [listQuery.data])

  const filteredHosts = useMemo(() => {
    const rows = listQuery.data ?? []
    if (!tagFilter) return rows
    return rows.filter((h) => (h.tags ?? []).includes(tagFilter))
  }, [listQuery.data, tagFilter])

  const invalidate = () => {
    void queryClient.invalidateQueries({ queryKey: ['deploy-hosts'] })
    void queryClient.invalidateQueries({ queryKey: ['deploy-host-options'] })
  }

  const saveMutation = useMutation({
    mutationKey: ['settings-save'],
    mutationFn: async (values: HostFormValues) => {
      const payload = {
        name: values.name.trim(),
        host: values.host.trim(),
        port: values.port || 22,
        username: values.username.trim(),
        auth_type: values.auth_type,
        password: values.password?.trim() ? values.password : undefined,
        private_key: values.private_key?.trim() ? values.private_key : undefined,
        known_hosts: values.known_hosts?.trim() ?? '',
        tags: values.tags ?? [],
        remarks: values.remarks?.trim() ?? '',
      }
      if (editing) return updateDeployHost(editing.id, payload)
      return createDeployHost(payload)
    },
    onSuccess: () => {
      message.success(editing ? '部署主机已更新' : '部署主机已添加')
      setModalOpen(false)
      setEditing(null)
      invalidate()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: string) => deleteDeployHost(id),
    onSuccess: () => {
      message.success('部署主机已删除')
      invalidate()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const handleTest = async (record: DeployHost) => {
    setTestingId(record.id)
    try {
      const res = await testDeployHost(record.id)
      invalidate()
      if (res.ok) {
        message.success(`${record.name}：${res.message}`)
        if (!record.known_hosts?.trim() && res.host_key_line) {
          const capturedLine = res.host_key_line
          const fp = res.host_key_fingerprint || capturedLine
          Modal.confirm({
            title: '是否固化该主机的 SSH 指纹（known_hosts）？',
            content: (
              <div>
                <p style={{ marginBottom: 8 }}>
                  已探测到主机 <strong>{record.name}</strong>（{record.host}:{record.port}）的公钥指纹，固化后可防止中间人攻击（生产环境主机强制要求配置）：
                </p>
                <Typography.Paragraph
                  code
                  copyable
                  style={{ marginBottom: 0, wordBreak: 'break-all', fontSize: 12 }}
                >
                  {fp}
                </Typography.Paragraph>
              </div>
            ),
            okText: '确认并保存指纹',
            cancelText: '暂不保存',
            onOk: async () => {
              await updateDeployHost(record.id, { known_hosts: capturedLine })
              message.success('已保存主机 SSH 指纹（known_hosts）')
              invalidate()
            },
          })
        }
      } else {
        message.error(`${record.name} 连接失败：${res.message}`)
      }
    } catch (err) {
      message.error(extractErrorMessage(err))
    } finally {
      setTestingId(null)
    }
  }

  const columns: ColumnsType<DeployHost> = [
    {
      title: '主机名称',
      dataIndex: 'name',
      width: 176,
      render: (name: string, record) => (
        <div>
          <Typography.Text strong>{name}</Typography.Text>
          {record.remarks ? (
            <div style={{ fontSize: 12, color: 'var(--ud-text-secondary)' }}>{record.remarks}</div>
          ) : null}
        </div>
      ),
    },
    {
      title: '连接地址',
      key: 'addr',
      width: 180,
      render: (_, r) => (
        <span className="ud-mono">
          {r.username}@{r.host}:{r.port}
        </span>
      ),
    },
    {
      title: '认证',
      dataIndex: 'auth_type',
      width: 72,
      render: (t: SSHAuthType) => (t === 'private_key' ? <Tag color="purple">私钥</Tag> : <Tag>密码</Tag>),
    },
    {
      title: '标签分组',
      dataIndex: 'tags',
      render: (tags: string[]) =>
        tags?.length ? (
          <Space size={4} wrap>
            {tags.map((t) => (
              <Tag key={t} color="geekblue">
                {t}
              </Tag>
            ))}
          </Space>
        ) : (
          <Typography.Text type="secondary">-</Typography.Text>
        ),
    },
    {
      title: '连通状态',
      dataIndex: 'last_connection_status',
      width: 86,
      render: (status: DeployHost['last_connection_status']) => {
        if (status === 'healthy') return <StatusPill tone="success">正常</StatusPill>
        if (status === 'unhealthy') return <StatusPill tone="error">异常</StatusPill>
        return <StatusPill tone="neutral">未测试</StatusPill>
      },
    },
    {
      title: '更新时间',
      dataIndex: 'updated_at',
      width: 165,
      responsive: ['xxl'],
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm:ss'),
    },
    {
      title: '操作',
      key: 'actions',
      width: 152,
      fixed: 'right',
      render: (_, record) => (
        <Space size={6}>
          <Button
            size="small"
            icon={<ApiOutlined />}
            loading={testingId === record.id}
            onClick={() => void handleTest(record)}
          >
            测试
          </Button>
          <Button
            size="small"
            onClick={() => {
              setEditing(record)
              setModalOpen(true)
            }}
          >
            编辑
          </Button>
          <Popconfirm
            title={`删除主机「${record.name}」？`}
            description="若仍被流水线 SSH 节点引用将拒绝删除"
            onConfirm={() => deleteMutation.mutate(record.id)}
          >
            <Tooltip title="删除">
              <Button
                size="small"
                danger
                icon={<DeleteOutlined />}
                aria-label="删除"
                loading={deleteMutation.isPending}
              />
            </Tooltip>
          </Popconfirm>
        </Space>
      ),
    },
  ]

  return (
    <SettingsSection
      icon={<ApiOutlined />}
      title="全局 Docker 部署主机池"
      description="集中维护非 K8s 目标主机的 SSH 连接与标签分组（凭证采用 AES-256-GCM 加密落库，永不回显明文）。在「环境管理」创建 Docker 主机环境时通过标签划定安全范围。"
      extra={
        <Space wrap data-settings-filter="true">
          <Select
            allowClear
            style={{ width: 180 }}
            placeholder="按标签筛选主机"
            data-settings-filter="true"
            value={tagFilter}
            onChange={(v) => setTagFilter(v)}
            options={allTags.map((t) => ({ value: t, label: t }))}
          />
          <Button
            icon={<ReloadOutlined />}
            aria-label="刷新主机列表"
            onClick={() => void listQuery.refetch()}
            loading={listQuery.isFetching}
          />
          <Button
            type="primary"
            icon={<PlusOutlined />}
            onClick={() => {
              setEditing(null)
              setModalOpen(true)
            }}
          >
            新增部署主机
          </Button>
        </Space>
      }
    >
      {listQuery.isLoading ? (
        <Skeleton active paragraph={{ rows: 5 }} />
      ) : listQuery.isError ? (
        <QueryState
          isError
          error={listQuery.error}
          errorTitle="部署主机列表加载失败"
          onRetry={() => void listQuery.refetch()}
          retrying={listQuery.isFetching}
        />
      ) : filteredHosts.length === 0 ? (
        <EmptyState
          description="暂无部署主机。新增目标 Linux/Docker 主机后，即可在 Docker 主机环境与 DAG 流水线中引用。"
          action={{
            label: '新增部署主机',
            onClick: () => {
              setEditing(null)
              setModalOpen(true)
            },
          }}
        />
      ) : (
        <Table
          rowKey="id"
          columns={columns}
          dataSource={filteredHosts}
          pagination={{ pageSize: 10, showSizeChanger: false }}
          scroll={{ x: 'max-content' }}
        />
      )}

      <Modal
        title={editing ? `编辑部署主机：${editing.name}` : '新增部署主机'}
        open={modalOpen}
        destroyOnHidden
        width="min(580px, 94vw)"
        onCancel={() => {
          setModalOpen(false)
          setEditing(null)
        }}
        onOk={() => form.submit()}
        confirmLoading={saveMutation.isPending}
      >
        <Form form={form} layout="vertical" onFinish={(v) => saveMutation.mutate(v)}>
          <Form.Item name="name" label="主机名称" rules={[{ required: true, message: '请输入主机名称' }]}>
            <Input placeholder="例如：prod-docker-01" maxLength={128} />
          </Form.Item>
          <Space style={{ display: 'flex', width: '100%' }} align="start">
            <Form.Item
              name="host"
              label="主机地址（IP 或域名）"
              style={{ flex: 1 }}
              rules={[{ required: true, message: '请输入 IP 或域名' }]}
            >
              <Input placeholder="10.0.10.21 或 node1.internal" />
            </Form.Item>
            <Form.Item name="port" label="SSH 端口" style={{ width: 120 }} rules={[{ required: true }]}>
              <InputNumber min={1} max={65535} style={{ width: '100%' }} />
            </Form.Item>
            <Form.Item
              name="username"
              label="SSH 用户名"
              style={{ width: 140 }}
              rules={[{ required: true, message: '请输入用户名' }]}
            >
              <Input placeholder="root" />
            </Form.Item>
          </Space>
          <Form.Item name="auth_type" label="认证方式" rules={[{ required: true }]}>
            <Radio.Group
              options={[
                { value: 'password', label: '密码认证' },
                { value: 'private_key', label: 'SSH 私钥' },
              ]}
            />
          </Form.Item>
          {authType === 'password' ? (
            <Form.Item
              name="password"
              label="SSH 密码"
              rules={editing?.has_password ? [] : [{ required: true, message: '请输入 SSH 密码' }]}
              extra={editing?.has_password ? '留空表示保持已加密保存的密码不变' : undefined}
            >
              <Input.Password placeholder={editing?.has_password ? '已设置（留空保持不变）' : '输入密码'} />
            </Form.Item>
          ) : (
            <Form.Item
              name="private_key"
              label="SSH 私钥（PEM / OpenSSH 格式）"
              rules={editing?.has_private_key ? [] : [{ required: true, message: '请粘贴 SSH 私钥' }]}
              extra={editing?.has_private_key ? '留空表示保持已加密保存的私钥不变' : undefined}
            >
              <Input.TextArea
                rows={4}
                placeholder={
                  editing?.has_private_key
                    ? '已设置（留空保持不变）'
                    : '-----BEGIN OPENSSH PRIVATE KEY-----\n...'
                }
              />
            </Form.Item>
          )}
          <Form.Item
            name="tags"
            label="标签分组"
            extra="用于在「环境管理」中划定某环境可见的主机范围（如 prod、staging、edge-bj）"
          >
            <Select
              mode="tags"
              placeholder="输入标签后回车，如 prod / test"
              options={allTags.map((t) => ({ value: t, label: t }))}
              tokenSeparators={[',', ' ']}
            />
          </Form.Item>
          <Form.Item
            name="known_hosts"
            label="known_hosts 主机指纹（可选）"
            extra="非空时启用严格主机指纹校验（防中间人攻击）"
          >
            <Input.TextArea rows={2} placeholder="10.0.10.21 ssh-ed25519 AAAA..." />
          </Form.Item>
          <Form.Item name="remarks" label="备注">
            <Input placeholder="机房位置、用途说明等" maxLength={500} />
          </Form.Item>
        </Form>
      </Modal>
    </SettingsSection>
  )
}
