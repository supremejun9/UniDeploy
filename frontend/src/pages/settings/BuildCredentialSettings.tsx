import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { LinkOutlined, PlusOutlined, ReloadOutlined, SafetyCertificateOutlined } from '@ant-design/icons'
import {
  Button,
  DatePicker,
  Form,
  Input,
  Modal,
  Popconfirm,
  Select,
  Space,
  Table,
  Tag,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs, { type Dayjs } from 'dayjs'
import {
  createBuildCredential,
  deleteBuildCredential,
  getBuildCredentialReferences,
  listBuildCredentials,
  updateBuildCredential,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import { invalidateBuildCredentials } from '../../api/queryKeys'
import EmptyState from '../../components/EmptyState'
import QueryState from '../../components/ui/QueryState'
import type { BuildCredential, BuildCredentialType } from '../../types/setting'
import ExpiryStatusTag from './ExpiryStatusTag'
import ReferenceDrawer from './ReferenceDrawer'
import SettingsSection from './SettingsSection'

const typeLabels: Record<BuildCredentialType, string> = {
  maven_settings: 'Maven Settings',
  npmrc: 'NPMRC',
  git_token: 'Git Token',
}

const typeTagColors: Record<BuildCredentialType, string> = {
  maven_settings: 'purple',
  npmrc: 'geekblue',
  git_token: 'cyan',
}

const typeOptions = (Object.keys(typeLabels) as BuildCredentialType[]).map((value) => ({
  value,
  label: typeLabels[value],
}))

const placeholderByType: Record<BuildCredentialType, string> = {
  maven_settings: '<?xml version="1.0"?>\n<settings>…</settings>（粘贴 settings.xml 全文）',
  npmrc: 'registry=…\n//npm.company.com/:_authToken=…（粘贴 .npmrc 全文）',
  git_token: 'Git 私仓访问令牌（如 glpat-xxx）',
}

interface BuildCredentialFormValues {
  name: string
  type: BuildCredentialType
  secret?: string
  host?: string
  remarks?: string
  expires_at?: Dayjs | null
}

export default function BuildCredentialSettingsPage() {
  const queryClient = useQueryClient()
  const [modalOpen, setModalOpen] = useState(false)
  const [editing, setEditing] = useState<BuildCredential | null>(null)
  const [form] = Form.useForm<BuildCredentialFormValues>()
  const credType = Form.useWatch('type', form)
  const [refTarget, setRefTarget] = useState<BuildCredential | null>(null)
  const [deletingId, setDeletingId] = useState<string | null>(null)

  const listQuery = useQuery({
    queryKey: ['build-credentials'],
    queryFn: listBuildCredentials,
  })

  const refsQuery = useQuery({
    queryKey: ['build-credential-references', refTarget?.id],
    queryFn: () => getBuildCredentialReferences(refTarget!.id),
    enabled: Boolean(refTarget),
    retry: false,
  })

  useEffect(() => {
    if (editing) {
      form.setFieldsValue({
        name: editing.name,
        type: editing.type,
        secret: undefined,
        host: editing.host,
        remarks: editing.remarks,
        expires_at: editing.expires_at ? dayjs(editing.expires_at) : null,
      })
    } else {
      form.resetFields()
    }
  }, [editing, form, modalOpen])

  const invalidate = () => invalidateBuildCredentials(queryClient)

  const saveMutation = useMutation({
    mutationKey: ['settings-save'],
    mutationFn: async (values: BuildCredentialFormValues) => {
      const payload = {
        name: values.name.trim(),
        type: values.type,
        secret: values.secret ?? '',
        host: values.type === 'git_token' ? values.host?.trim() || undefined : undefined,
        remarks: values.remarks?.trim() || undefined,
        ...(values.expires_at
          ? { expires_at: values.expires_at.toISOString() }
          : editing?.expires_at
            ? { expires_at: null }
            : {}),
      }
      if (editing) {
        return updateBuildCredential(editing.id, payload)
      }
      return createBuildCredential(payload)
    },
    onSuccess: () => {
      message.success(editing ? '构建凭证已更新' : '构建凭证已创建')
      setModalOpen(false)
      setEditing(null)
      void invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: string) => {
      setDeletingId(id)
      return deleteBuildCredential(id)
    },
    onSuccess: () => {
      message.success('构建凭证已删除')
      void invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
    onSettled: () => setDeletingId(null),
  })

  const columns: ColumnsType<BuildCredential> = [
    {
      title: '名称',
      dataIndex: 'name',
      width: 164,
      ellipsis: true,
      render: (v: string) => <Typography.Text strong>{v}</Typography.Text>,
    },
    {
      title: '类型',
      dataIndex: 'type',
      width: 128,
      render: (t: BuildCredentialType) => (
        <Tag color={typeTagColors[t] ?? 'default'} style={{ margin: 0 }}>
          {typeLabels[t] ?? t}
        </Tag>
      ),
    },
    {
      title: 'Host',
      dataIndex: 'host',
      width: 148,
      ellipsis: true,
      render: (v: string | undefined, r) => (r.type === 'git_token' ? v || '-' : '-'),
    },
    {
      title: '备注',
      dataIndex: 'remarks',
      ellipsis: { showTitle: false },
      render: (v: string | undefined) =>
        v ? (
          <Typography.Text ellipsis={{ tooltip: true }} style={{ display: 'block' }}>
            {v}
          </Typography.Text>
        ) : (
          <Typography.Text type="secondary">-</Typography.Text>
        ),
    },
    {
      title: '到期状态',
      dataIndex: 'expires_at',
      width: 112,
      render: (v?: string | null) => <ExpiryStatusTag expiresAt={v} />,
    },
    {
      title: '存储方式',
      key: 'storage',
      width: 92,
      render: () => (
        <Tag color="default" style={{ margin: 0 }}>
          加密存储
        </Tag>
      ),
    },
    {
      title: '更新时间',
      dataIndex: 'updated_at',
      width: 148,
      responsive: ['xxl'],
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm'),
    },
    {
      title: '操作',
      key: 'actions',
      width: 214,
      fixed: 'right',
      render: (_, record) => (
        <Space size={6}>
          <Button
            size="small"
            icon={<LinkOutlined />}
            onClick={() => setRefTarget(record)}
          >
            关联引用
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
            title="确认删除该构建凭证？"
            description="已被流水线绑定的凭证无法删除"
            onConfirm={() => deleteMutation.mutate(record.id)}
            okText="删除"
            cancelText="取消"
          >
            <Button size="small" danger loading={deletingId === record.id}>
              删除
            </Button>
          </Popconfirm>
        </Space>
      ),
    },
  ]

  return (
    <SettingsSection
      icon={<SafetyCertificateOutlined />}
      title="构建凭证"
      description="统一加密管理 Maven / NPM / Git 私有构建凭证，在构建节点直接绑定（Git Token 同时用于源码拉取与分支/Tag 下拉）。"
      extra={
        <Space>
          <Button
            icon={<ReloadOutlined />}
            aria-label="刷新构建凭证"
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
        errorTitle="构建凭证加载失败"
        onRetry={() => void listQuery.refetch()}
        retrying={listQuery.isFetching}
      >
        <Table<BuildCredential>
          rowKey="id"
          size="middle"
          scroll={{ x: 'max-content' }}
          columns={columns}
          dataSource={listQuery.data ?? []}
          loading={listQuery.isLoading}
          pagination={false}
          locale={{ emptyText: <EmptyState description="还没有构建凭证" /> }}
        />
      </QueryState>

      <Modal
        title={editing ? '编辑构建凭证' : '新增构建凭证'}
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
        width={640}
      >
        <Form
          form={form}
          layout="vertical"
          autoComplete="off"
          initialValues={{ type: 'maven_settings' }}
        >
          <Form.Item name="name" label="名称" rules={[{ required: true, message: '名称不能为空' }]}>
            <Input placeholder="如 nexus-maven" />
          </Form.Item>
          <Form.Item name="type" label="类型" rules={[{ required: true, message: '请选择类型' }]}>
            <Select options={typeOptions} />
          </Form.Item>
          {credType === 'git_token' && (
            <Form.Item
              name="host"
              label="私仓 Host"
              rules={[{ required: true, message: 'Git 令牌必须填写私仓 Host' }]}
              extra="例如 gitlab.company.com；将统一用于该 Host 的源码克隆、分支/Tag 下拉以及构建期私有 Git 依赖拉取"
            >
              <Input placeholder="gitlab.company.com" />
            </Form.Item>
          )}
          <Form.Item
            name="secret"
            label="凭证内容"
            rules={editing ? [] : [{ required: true, message: '凭证内容不能为空' }]}
            extra={
              editing
                ? '留空表示沿用已保存内容；内容将加密存储，保存后不可见'
                : '内容将加密存储，保存后不可见'
            }
          >
            <Input.TextArea
              rows={10}
              placeholder={placeholderByType[credType ?? 'maven_settings']}
            />
          </Form.Item>
          <Form.Item name="remarks" label="备注（可选）">
            <Input placeholder="用途说明，如公司 Nexus 私服账号" />
          </Form.Item>
          <Form.Item
            name="expires_at"
            label="凭证到期时间（可选）"
            extra="填写后将在到期前 7 天于仪表盘与凭证列表触发预警"
          >
            <DatePicker style={{ width: '100%' }} placeholder="留空表示永不过期" />
          </Form.Item>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            Maven 凭证请粘贴 settings.xml 全文；NPM 凭证请粘贴 .npmrc 全文；Git 令牌配合 Host 在构建期自动重写仓库地址
          </Typography.Text>
        </Form>
      </Modal>

      <ReferenceDrawer
        open={Boolean(refTarget)}
        title={`构建凭证关联引用 · ${refTarget?.name ?? ''}`}
        loading={refsQuery.isLoading}
        error={refsQuery.isError ? refsQuery.error : undefined}
        data={refsQuery.data}
        onClose={() => setRefTarget(null)}
        onRetry={() => void refsQuery.refetch()}
      />
    </SettingsSection>
  )
}
