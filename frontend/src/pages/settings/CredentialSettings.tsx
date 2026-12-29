import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  CloudSyncOutlined,
  DeleteOutlined,
  KeyOutlined,
  LinkOutlined,
  MoreOutlined,
  PlusOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Checkbox,
  DatePicker,
  Dropdown,
  Form,
  Input,
  Modal,
  Select,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs, { type Dayjs } from 'dayjs'
import {
  createCredential,
  deleteCredential,
  getCredentialReferences,
  listCredentials,
  repushCredentialPullSecrets,
  testCredential,
  updateCredential,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import { invalidateCredentials } from '../../api/queryKeys'
import EmptyState from '../../components/EmptyState'
import QueryState from '../../components/ui/QueryState'
import type {
  CredentialType,
  PullSecretRepushItem,
  PullSecretRepushResult,
  RegistryCredential,
} from '../../types/setting'
import ExpiryStatusTag from './ExpiryStatusTag'
import ReferenceDrawer from './ReferenceDrawer'
import SettingsSection from './SettingsSection'

const typeLabels: Record<CredentialType, string> = {
  harbor: 'Harbor',
  dockerhub: 'Docker Hub',
  huaweicloud_swr: '华为云 SWR',
}

const typeOptions = (Object.keys(typeLabels) as CredentialType[]).map((value) => ({
  value,
  label: typeLabels[value],
}))

interface CredentialFormValues {
  name: string
  type: CredentialType
  username: string
  secret?: string
  registry_url?: string
  insecure_skip_tls_verify?: boolean
  region?: string
  project_id?: string
  expires_at?: Dayjs | null
}

export default function CredentialSettingsPage() {
  const queryClient = useQueryClient()
  const [modalOpen, setModalOpen] = useState(false)
  const [editing, setEditing] = useState<RegistryCredential | null>(null)
  const [form] = Form.useForm<CredentialFormValues>()
  const credType = Form.useWatch('type', form)
  const [testResults, setTestResults] = useState<Record<string, { ok: boolean; msg: string }>>({})
  const [refTarget, setRefTarget] = useState<RegistryCredential | null>(null)
  const [repushingId, setRepushingId] = useState<string | null>(null)
  const [deletingId, setDeletingId] = useState<string | null>(null)
  const [repushReceipt, setRepushReceipt] = useState<{
    credName: string
    result: PullSecretRepushResult
  } | null>(null)

  const listQuery = useQuery({
    queryKey: ['credentials'],
    queryFn: listCredentials,
  })

  const refsQuery = useQuery({
    queryKey: ['credential-references', refTarget?.id],
    queryFn: () => getCredentialReferences(refTarget!.id),
    enabled: Boolean(refTarget),
    retry: false,
  })

  useEffect(() => {
    if (editing) {
      form.setFieldsValue({
        name: editing.name,
        type: editing.type,
        username: editing.username,
        secret: undefined,
        registry_url: editing.registry_url,
        insecure_skip_tls_verify: editing.insecure_skip_tls_verify ?? false,
        region: editing.region,
        project_id: editing.project_id,
        expires_at: editing.expires_at ? dayjs(editing.expires_at) : null,
      })
    } else {
      form.resetFields()
    }
  }, [editing, form, modalOpen])

  const invalidate = () => invalidateCredentials(queryClient)

  const saveMutation = useMutation({
    mutationKey: ['settings-save'],
    mutationFn: async (values: CredentialFormValues) => {
      const payload = {
        name: values.name.trim(),
        type: values.type,
        username: values.username.trim(),
        secret: values.secret ?? '',
        registry_url: values.registry_url?.trim() || undefined,
        ...(values.type === 'harbor' &&
        (values.insecure_skip_tls_verify || editing?.insecure_skip_tls_verify)
          ? { insecure_skip_tls_verify: Boolean(values.insecure_skip_tls_verify) }
          : {}),
        region: values.region?.trim() || undefined,
        project_id: values.project_id?.trim() || undefined,
        ...(values.expires_at
          ? { expires_at: values.expires_at.toISOString() }
          : editing?.expires_at
            ? { expires_at: null }
            : {}),
      }
      if (editing) {
        return updateCredential(editing.id, payload)
      }
      return createCredential(payload)
    },
    onSuccess: () => {
      message.success(editing ? '凭证已更新' : '凭证已创建')
      if (editing) {
        setTestResults((prev) => {
          const next = { ...prev }
          delete next[editing.id]
          return next
        })
      }
      setModalOpen(false)
      setEditing(null)
      void invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: string) => {
      setDeletingId(id)
      return deleteCredential(id)
    },
    onSuccess: () => {
      message.success('凭证已删除')
      void invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
    onSettled: () => setDeletingId(null),
  })

  const [testingId, setTestingId] = useState<string | null>(null)
  const handleTest = async (record: RegistryCredential) => {
    setTestingId(record.id)
    try {
      const result = await testCredential(record.id)
      const okMsg = result.message || '凭证验证通过'
      setTestResults((prev) => ({ ...prev, [record.id]: { ok: true, msg: okMsg } }))
      message.success(okMsg)
    } catch (error) {
      const errMsg = extractErrorMessage(error)
      setTestResults((prev) => ({ ...prev, [record.id]: { ok: false, msg: errMsg } }))
      message.error(errMsg)
    } finally {
      setTestingId(null)
    }
  }

  const handleRepushPullSecrets = async (record: RegistryCredential) => {
    setRepushingId(record.id)
    try {
      const result = await repushCredentialPullSecrets(record.id)
      setRepushReceipt({ credName: record.name, result })
    } catch (error) {
      message.error(extractErrorMessage(error))
    } finally {
      setRepushingId(null)
    }
  }

  const columns: ColumnsType<RegistryCredential> = [
    {
      title: '名称',
      dataIndex: 'name',
      width: 116,
      ellipsis: true,
      render: (v: string) => <Typography.Text strong>{v}</Typography.Text>,
    },
    {
      title: '类型',
      dataIndex: 'type',
      width: 92,
      render: (t: CredentialType) => <Tag color="geekblue">{typeLabels[t] ?? t}</Tag>,
    },
    {
      title: '用户名 / AK',
      dataIndex: 'username',
      width: 100,
      ellipsis: true,
      render: (v: string) => <Typography.Text code>{v}</Typography.Text>,
    },
    {
      title: '地址 / 区域',
      key: 'target',
      render: (_, r) => {
        const val =
          r.type === 'huaweicloud_swr'
            ? r.region || '-'
            : r.type === 'harbor'
              ? r.registry_url || '-'
              : '-'
        if (val === '-') return <Typography.Text type="secondary">-</Typography.Text>
        return (
          <Space size={6} wrap>
            <Typography.Text
              copyable
              style={{
                fontFamily: 'var(--ud-font-mono)',
                fontSize: 12.5,
                lineHeight: 1.5,
                wordBreak: 'break-all',
                whiteSpace: 'normal',
              }}
            >
              {val}
            </Typography.Text>
            {r.insecure_skip_tls_verify && (
              <Tag color="warning" style={{ marginInlineEnd: 0 }}>
                跳过 TLS
              </Tag>
            )}
          </Space>
        )
      },
    },
    {
      title: '到期状态',
      dataIndex: 'expires_at',
      width: 100,
      render: (v?: string | null) => <ExpiryStatusTag expiresAt={v} />,
    },
    {
      title: '验证状态',
      key: 'status',
      width: 88,
      render: (_, record) => {
        const res = testResults[record.id]
        if (!res) return <Tag color="default">未测试</Tag>
        if (res.ok) return <Tag color="success">验证通过</Tag>
        return (
          <Tooltip title={res.msg}>
            <Tag color="error">验证失败</Tag>
          </Tooltip>
        )
      },
    },
    {
      title: '更新时间',
      dataIndex: 'updated_at',
      width: 160,
      responsive: ['xxl'],
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm:ss'),
    },
    {
      title: '操作',
      key: 'actions',
      width: 176,
      fixed: 'right',
      render: (_, record) => (
        <Space size={6}>
          <Button
            size="small"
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
          <Dropdown
            trigger={['click']}
            menu={{
              items: [
                {
                  key: 'refs',
                  icon: <LinkOutlined />,
                  label: '关联引用',
                  onClick: () => setRefTarget(record),
                },
                {
                  key: 'repush',
                  icon: <CloudSyncOutlined />,
                  label: '重推 PullSecret',
                  disabled: repushingId === record.id,
                  onClick: () => void handleRepushPullSecrets(record),
                },
                { type: 'divider' as const },
                {
                  key: 'delete',
                  danger: true,
                  icon: <DeleteOutlined />,
                  label: '删除凭证',
                  disabled: deletingId === record.id,
                  onClick: () =>
                    Modal.confirm({
                      title: '确认删除该凭证？',
                      content: '已被应用关联的凭证无法删除',
                      okText: '删除',
                      okButtonProps: { danger: true },
                      cancelText: '取消',
                      onOk: () => deleteMutation.mutateAsync(record.id),
                    }),
                },
              ],
            }}
          >
            <Button
              size="small"
              icon={<MoreOutlined />}
              aria-label={`更多操作-${record.name}`}
              loading={repushingId === record.id || deletingId === record.id}
            >
              更多
            </Button>
          </Dropdown>
        </Space>
      ),
    },
  ]

  return (
    <SettingsSection
      icon={<KeyOutlined />}
      title="镜像凭证"
      description="管理 Harbor / Docker Hub / 华为云 SWR 的拉取凭证，密码与 SecretKey 加密存储；应用可在创建/编辑时关联凭证。"
      extra={
        <Space>
          <Button
            icon={<ReloadOutlined />}
            aria-label="刷新镜像凭证"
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
            新增凭证
          </Button>
        </Space>
      }
    >
      <QueryState
        isError={listQuery.isError && !listQuery.data}
        error={listQuery.error}
        errorTitle="镜像凭证加载失败"
        onRetry={() => void listQuery.refetch()}
        retrying={listQuery.isFetching}
      >
        <Table<RegistryCredential>
          rowKey="id"
          size="middle"
          scroll={{ x: 'max-content' }}
          columns={columns}
          dataSource={listQuery.data ?? []}
          loading={listQuery.isLoading}
          pagination={false}
          locale={{ emptyText: <EmptyState description="还没有镜像仓库凭证" /> }}
        />
      </QueryState>

      <Modal
        title={editing ? '编辑凭证' : '新增凭证'}
        open={modalOpen}
        onCancel={() => {
          setModalOpen(false)
          setEditing(null)
        }}
        onOk={async () => {
          try {
            const values = await form.validateFields()
            saveMutation.mutate(values)
          } catch (error) {
            if (error && typeof error === 'object' && 'errorFields' in error) return
          }
        }}
        confirmLoading={saveMutation.isPending}
        okText={editing ? '保存' : '创建'}
        cancelText="取消"
        destroyOnHidden
        width={520}
      >
        <Form
          form={form}
          layout="vertical"
          autoComplete="off"
          initialValues={{ type: 'harbor', insecure_skip_tls_verify: false }}
        >
          <Form.Item name="name" label="名称" rules={[{ required: true, message: '名称不能为空' }]}>
            <Input placeholder="如 harbor-main" />
          </Form.Item>
          <Form.Item name="type" label="类型" rules={[{ required: true, message: '请选择类型' }]}>
            <Select options={typeOptions} />
          </Form.Item>
          {credType === 'harbor' && (
            <>
              <Form.Item
                name="registry_url"
                label="Harbor 地址"
                rules={[{ required: true, message: 'Harbor 凭证必须填写仓库地址' }]}
              >
                <Input placeholder="https://harbor.example.com" />
              </Form.Item>
              <Form.Item
                name="insecure_skip_tls_verify"
                valuePropName="checked"
                extra="仅用于内网自签证书或无公网 CA 的私有 Harbor 仓库，公网镜像仓请保持关闭"
              >
                <Checkbox>跳过 TLS 证书校验（内网自签 Harbor）</Checkbox>
              </Form.Item>
            </>
          )}
          <Form.Item
            name="username"
            label={credType === 'huaweicloud_swr' ? 'Access Key（AK）' : '用户名'}
            rules={[{ required: true, message: '不能为空' }]}
          >
            <Input
              placeholder={credType === 'huaweicloud_swr' ? '华为云 IAM Access Key' : 'robot@team'}
              autoComplete="off"
            />
          </Form.Item>
          <Form.Item
            name="secret"
            label={credType === 'huaweicloud_swr' ? 'Secret Key（SK）' : '密码 / Token'}
            rules={editing ? [] : [{ required: true, message: '不能为空' }]}
            extra={editing ? '留空表示沿用已保存的密钥' : undefined}
          >
            <Input.Password
              placeholder={editing ? '••••••••（留空沿用已保存密钥）' : '密钥'}
              autoComplete="new-password"
            />
          </Form.Item>
          {credType === 'huaweicloud_swr' && (
            <>
              <Form.Item
                name="region"
                label="区域"
                rules={[{ required: true, message: '华为云 SWR 凭证必须填写区域' }]}
              >
                <Input placeholder="cn-north-4" />
              </Form.Item>
              <Form.Item name="project_id" label="项目 ID（可选，用于拉取 Tag）">
                <Input placeholder="IAM 项目 ID" />
              </Form.Item>
            </>
          )}
          <Form.Item
            name="expires_at"
            label="凭证到期时间（可选）"
            extra="填写后将在到期前 7 天于仪表盘与凭证列表触发预警"
          >
            <DatePicker style={{ width: '100%' }} placeholder="留空表示永不过期" />
          </Form.Item>
        </Form>
      </Modal>

      <ReferenceDrawer
        open={Boolean(refTarget)}
        title={`镜像凭证关联引用 · ${refTarget?.name ?? ''}`}
        loading={refsQuery.isLoading}
        error={refsQuery.isError ? refsQuery.error : undefined}
        data={refsQuery.data}
        onClose={() => setRefTarget(null)}
        onRetry={() => void refsQuery.refetch()}
      />

      <Modal
        title={`PullSecret 批量重推回执 · ${repushReceipt?.credName ?? ''}`}
        open={Boolean(repushReceipt)}
        onCancel={() => setRepushReceipt(null)}
        footer={
          <Button type="primary" onClick={() => setRepushReceipt(null)}>
            知道了
          </Button>
        }
        width="min(680px, 94vw)"
      >
        {repushReceipt && (() => {
          const items: PullSecretRepushItem[] =
            repushReceipt.result.results ?? repushReceipt.result.items ?? []
          const okCount =
            repushReceipt.result.succeeded ??
            items.filter((i) => i.ok ?? i.success ?? i.status === 'success').length
          const failCount =
            repushReceipt.result.failed ??
            items.filter((i) => !(i.ok ?? i.success ?? i.status === 'success')).length
          const total = repushReceipt.result.total ?? items.length
          return (
            <Space direction="vertical" size={12} style={{ width: '100%' }}>
              <Alert
                type={failCount > 0 ? 'warning' : 'success'}
                showIcon
                message={`共推送 ${total} 个集群/命名空间：成功 ${okCount}，失败 ${failCount}`}
              />
              <Table<PullSecretRepushItem>
                rowKey={(r, idx) => `${r.environment_name}:${r.namespace}:${r.secret_name ?? idx}`}
                size="small"
                pagination={false}
                dataSource={items}
                columns={[
                  { title: '环境', dataIndex: 'environment_name', width: 120 },
                  {
                    title: '命名空间',
                    dataIndex: 'namespace',
                    width: 130,
                    render: (v: string) => <Typography.Text code>{v}</Typography.Text>,
                  },
                  {
                    title: '状态',
                    key: 'status',
                    width: 84,
                    render: (_, r) => {
                      const ok = r.ok ?? r.success ?? r.status === 'success'
                      return ok ? <Tag color="success">成功</Tag> : <Tag color="error">失败</Tag>
                    },
                  },
                  {
                    title: '明细',
                    key: 'msg',
                    render: (_, r) => (
                      <Typography.Text type={r.error ? 'danger' : 'secondary'} style={{ fontSize: 12 }}>
                        {r.error || r.message || (r.secret_name ? `Secret: ${r.secret_name}` : '已同步')}
                      </Typography.Text>
                    ),
                  },
                ]}
                locale={{ emptyText: <EmptyState description="当前凭证暂无关联的 K8s 命名空间需要同步" /> }}
              />
            </Space>
          )
        })()}
      </Modal>
    </SettingsSection>
  )
}
