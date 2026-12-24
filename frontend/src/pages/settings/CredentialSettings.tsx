import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { DeleteOutlined, KeyOutlined, PlusOutlined, ReloadOutlined } from '@ant-design/icons'
import {
  Button,
  Form,
  Input,
  Modal,
  Popconfirm,
  Select,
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
  createCredential,
  deleteCredential,
  listCredentials,
  testCredential,
  updateCredential,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import { invalidateCredentials } from '../../api/queryKeys'
import EmptyState from '../../components/EmptyState'
import QueryState from '../../components/ui/QueryState'
import type { CredentialType, RegistryCredential } from '../../types/setting'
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
  region?: string
  project_id?: string
}

export default function CredentialSettingsPage() {
  const queryClient = useQueryClient()
  const [modalOpen, setModalOpen] = useState(false)
  const [editing, setEditing] = useState<RegistryCredential | null>(null)
  const [form] = Form.useForm<CredentialFormValues>()
  const credType = Form.useWatch('type', form)
  const [testResults, setTestResults] = useState<Record<string, { ok: boolean; msg: string }>>({})

  const listQuery = useQuery({
    queryKey: ['credentials'],
    queryFn: listCredentials,
  })

  useEffect(() => {
    if (editing) {
      form.setFieldsValue({
        name: editing.name,
        type: editing.type,
        username: editing.username,
        secret: undefined,
        registry_url: editing.registry_url,
        region: editing.region,
        project_id: editing.project_id,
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
        region: values.region?.trim() || undefined,
        project_id: values.project_id?.trim() || undefined,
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
    mutationFn: (id: string) => deleteCredential(id),
    onSuccess: () => {
      message.success('凭证已删除')
      void invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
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

  const columns: ColumnsType<RegistryCredential> = [
    {
      title: '名称',
      dataIndex: 'name',
      width: 132,
      ellipsis: true,
      render: (v: string) => <Typography.Text strong>{v}</Typography.Text>,
    },
    {
      title: '类型',
      dataIndex: 'type',
      width: 102,
      render: (t: CredentialType) => <Tag color="geekblue">{typeLabels[t] ?? t}</Tag>,
    },
    {
      title: '用户名 / AK',
      dataIndex: 'username',
      width: 120,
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
        )
      },
    },
    {
      title: '验证状态',
      key: 'status',
      width: 96,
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
      width: 148,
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
          <Popconfirm
            title="确认删除该凭证？"
            description="已被应用关联的凭证无法删除"
            onConfirm={() => deleteMutation.mutate(record.id)}
            okText="删除"
            cancelText="取消"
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
        <Form form={form} layout="vertical" autoComplete="off" initialValues={{ type: 'harbor' }}>
          <Form.Item name="name" label="名称" rules={[{ required: true, message: '名称不能为空' }]}>
            <Input placeholder="如 harbor-main" />
          </Form.Item>
          <Form.Item name="type" label="类型" rules={[{ required: true, message: '请选择类型' }]}>
            <Select options={typeOptions} />
          </Form.Item>
          {credType === 'harbor' && (
            <Form.Item
              name="registry_url"
              label="Harbor 地址"
              rules={[{ required: true, message: 'Harbor 凭证必须填写仓库地址' }]}
            >
              <Input placeholder="https://harbor.example.com" />
            </Form.Item>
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
        </Form>
      </Modal>
    </SettingsSection>
  )
}
