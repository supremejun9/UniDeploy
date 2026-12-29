import { useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ApiOutlined,
  DeleteOutlined,
  EditOutlined,
  LinkOutlined,
  MoreOutlined,
  PlusOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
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
  createGitLabRepo,
  deleteGitLabRepo,
  getGitLabRepoReferences,
  listGitLabRepos,
  testGitLabRepo,
  updateGitLabRepo,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import EmptyState from '../../components/EmptyState'
import QueryState from '../../components/ui/QueryState'
import type { GitLabRepo } from '../../types/setting'
import ExpiryStatusTag from './ExpiryStatusTag'
import ReferenceDrawer from './ReferenceDrawer'
import SettingsSection from './SettingsSection'

const purposeLabels: Record<string, string> = {
  template: 'GitOps 配置仓',
  clone: '代码克隆凭证（历史兼容）',
}

const createPurposeOptions = [{ value: 'template', label: purposeLabels.template }]

const editPurposeOptions = (Object.keys(purposeLabels) as string[]).map((value) => ({
  value,
  label: purposeLabels[value],
}))

interface GitLabRepoFormValues {
  name: string
  url: string
  token?: string
  default_branch?: string
  purpose: string
  expires_at?: Dayjs | null
}

export default function GitLabRepoSettingsPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [modalOpen, setModalOpen] = useState(false)
  const [editing, setEditing] = useState<GitLabRepo | null>(null)
  const [form] = Form.useForm<GitLabRepoFormValues>()
  const purpose = Form.useWatch('purpose', form)
  const [testResults, setTestResults] = useState<Record<string, { ok: boolean; msg: string }>>({})
  const [refTarget, setRefTarget] = useState<GitLabRepo | null>(null)
  const [deletingId, setDeletingId] = useState<string | null>(null)

  const listQuery = useQuery({
    queryKey: ['gitlab-repos'],
    queryFn: listGitLabRepos,
  })

  const refsQuery = useQuery({
    queryKey: ['gitlab-repo-references', refTarget?.id],
    queryFn: () => getGitLabRepoReferences(refTarget!.id),
    enabled: Boolean(refTarget),
    retry: false,
  })

  useEffect(() => {
    if (editing) {
      form.setFieldsValue({
        name: editing.name,
        url: editing.url,
        token: undefined,
        default_branch: editing.default_branch,
        purpose: editing.purpose,
        expires_at: editing.expires_at ? dayjs(editing.expires_at) : null,
      })
    } else {
      form.resetFields()
    }
  }, [editing, form, modalOpen])

  const invalidate = () => queryClient.invalidateQueries({ queryKey: ['gitlab-repos'] })

  const saveMutation = useMutation({
    mutationKey: ['settings-save'],
    mutationFn: async (values: GitLabRepoFormValues) => {
      const payload = {
        name: values.name.trim(),
        url: values.url.trim(),
        token: values.token ?? '',
        default_branch: values.default_branch?.trim() || 'main',
        purpose: values.purpose,
        ...(values.expires_at
          ? { expires_at: values.expires_at.toISOString() }
          : editing?.expires_at
            ? { expires_at: null }
            : {}),
      }
      if (editing) {
        return updateGitLabRepo(editing.id, payload)
      }
      return createGitLabRepo(payload)
    },
    onSuccess: () => {
      message.success(editing ? '仓库已更新' : '仓库已创建')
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
      return deleteGitLabRepo(id)
    },
    onSuccess: () => {
      message.success('仓库已删除')
      void invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
    onSettled: () => setDeletingId(null),
  })

  const [testingId, setTestingId] = useState<string | null>(null)

  const handleTest = async (record: GitLabRepo) => {
    setTestingId(record.id)
    try {
      const result = await testGitLabRepo(record.id)
      const okMsg = result.message || '连接成功'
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

  const confirmDeleteRepo = (record: GitLabRepo) => {
    Modal.confirm({
      title: '确认删除该仓库？',
      content:
        record.purpose === 'clone'
          ? '删除后流水线构建将无法克隆该 GitLab 实例的项目代码'
          : '删除后存量接管功能将无法访问该仓库',
      okText: '删除',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: () => deleteMutation.mutateAsync(record.id),
    })
  }

  const columns: ColumnsType<GitLabRepo> = [
    {
      title: '名称',
      dataIndex: 'name',
      width: 116,
      ellipsis: true,
      render: (v: string) => <Typography.Text strong>{v}</Typography.Text>,
    },
    {
      title: '地址',
      dataIndex: 'url',
      ellipsis: { showTitle: false },
      render: (v: string) => (
        <Typography.Text code ellipsis={{ tooltip: true }} style={{ maxWidth: '100%' }}>
          {v}
        </Typography.Text>
      ),
    },
    { title: '分支', dataIndex: 'default_branch', width: 96, responsive: ['xxl'] },
    {
      title: '用途',
      dataIndex: 'purpose',
      width: 132,
      responsive: ['xl'],
      render: (p: string) => (
        <Tag color="purple" style={{ marginInlineEnd: 0 }}>
          {purposeLabels[p] ?? p}
        </Tag>
      ),
    },
    {
      title: '到期状态',
      dataIndex: 'expires_at',
      width: 100,
      render: (v?: string | null) => <ExpiryStatusTag expiresAt={v} />,
    },
    {
      title: '连通状态',
      key: 'status',
      width: 88,
      render: (_, record) => {
        const res = testResults[record.id]
        if (!res) return <Tag color="default">未测试</Tag>
        if (res.ok) return <Tag color="success">连接正常</Tag>
        return (
          <Tooltip title={res.msg}>
            <Tag color="error">连接失败</Tag>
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
      width: 196,
      fixed: 'right',
      render: (_, record) => (
        <Space size={6}>
          <Button
            size="small"
            loading={testingId === record.id}
            onClick={() => void handleTest(record)}
          >
            测试连接
          </Button>
          <Button
            size="small"
            icon={<EditOutlined />}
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
                { type: 'divider' as const },
                {
                  key: 'delete',
                  danger: true,
                  icon: <DeleteOutlined />,
                  label: '删除仓库',
                  disabled: deletingId === record.id,
                  onClick: () => confirmDeleteRepo(record),
                },
              ],
            }}
          >
            <Button
              size="small"
              icon={<MoreOutlined />}
              aria-label={`更多操作-${record.name}`}
              loading={deletingId === record.id}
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
      icon={<ApiOutlined />}
      title="GitOps 配置仓库"
      description="配置应用 GitOps 配置仓库（purpose=template）：新建应用与存量导入统一按环境强隔离写入 envs/<环境>/<应用>/（原生 deployment.yaml + kustomization.yaml）。"
      extra={
        <Space>
          <Button
            icon={<ReloadOutlined />}
            aria-label="刷新配置仓库"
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
            新增仓库
          </Button>
        </Space>
      }
    >
      <Alert
        type="info"
        showIcon
        message="代码克隆与分支/Tag 拉取凭证已统一收敛至「构建凭证 → Git Token」（存量代码克隆凭证仍兼容生效，可择机迁移后删除）"
        action={
          <Button
            size="small"
            type="link"
            onClick={() => navigate('/settings?tab=build-credentials')}
          >
            前往构建凭证 → Git Token
          </Button>
        }
      />

      <QueryState
        isError={listQuery.isError && !listQuery.data}
        error={listQuery.error}
        errorTitle="GitOps 配置仓库加载失败"
        onRetry={() => void listQuery.refetch()}
        retrying={listQuery.isFetching}
      >
        <Table<GitLabRepo>
          rowKey="id"
          size="middle"
          scroll={{ x: 'max-content' }}
          columns={columns}
          dataSource={listQuery.data ?? []}
          loading={listQuery.isLoading}
          pagination={false}
          locale={{ emptyText: <EmptyState description="还没有配置 GitOps 配置仓库" /> }}
        />
      </QueryState>

      <Modal
        title={editing ? '编辑仓库' : '新增仓库'}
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
        width={560}
      >
        <Form
          form={form}
          layout="vertical"
          autoComplete="off"
          initialValues={{ purpose: 'template', default_branch: 'main' }}
        >
          <Form.Item name="name" label="名称" rules={[{ required: true, message: '名称不能为空' }]}>
            <Input placeholder="如 deploy-templates" />
          </Form.Item>
          <Form.Item
            name="url"
            label="仓库地址"
            rules={[{ required: true, message: '仓库地址不能为空' }]}
            extra="含项目路径，如 https://gitlab.example.com/devops/deploy-templates.git"
          >
            <Input placeholder="https://gitlab.example.com/team/repo.git" />
          </Form.Item>
          <Form.Item
            name="token"
            label="访问 Token"
            rules={editing ? [] : [{ required: true, message: 'Token 不能为空' }]}
            extra={
              editing
                ? '留空表示沿用已保存的 Token'
                : purpose === 'clone'
                  ? '只读权限即可，仅用于构建时拉取项目源码'
                  : '需要该仓库的 Developer 及以上权限'
            }
          >
            <Input.Password
              placeholder={editing ? '••••••••（留空沿用已保存 Token）' : 'glpat-xxx'}
              autoComplete="new-password"
            />
          </Form.Item>
          <Form.Item name="default_branch" label="默认分支">
            <Input placeholder="main" />
          </Form.Item>
          <Form.Item
            name="purpose"
            label="用途"
            rules={[{ required: true, message: '请选择用途' }]}
            extra={
              editing?.purpose === 'clone'
                ? '代码克隆凭证已收敛至「构建凭证 → Git Token」，建议迁移后删除本条历史记录'
                : undefined
            }
          >
            <Select
              options={editing?.purpose === 'clone' ? editPurposeOptions : createPurposeOptions}
              disabled={!editing || editing.purpose === 'clone'}
            />
          </Form.Item>
          <Form.Item
            name="expires_at"
            label="Token 到期时间（可选）"
            extra="填写后将在到期前 7 天于仪表盘与仓库列表触发预警"
          >
            <DatePicker style={{ width: '100%' }} placeholder="留空表示永不过期" />
          </Form.Item>
        </Form>
      </Modal>

      <ReferenceDrawer
        open={Boolean(refTarget)}
        title={`GitOps 仓库关联引用 · ${refTarget?.name ?? ''}`}
        loading={refsQuery.isLoading}
        error={refsQuery.isError ? refsQuery.error : undefined}
        data={refsQuery.data}
        onClose={() => setRefTarget(null)}
        onRetry={() => void refsQuery.refetch()}
      />
    </SettingsSection>
  )
}
