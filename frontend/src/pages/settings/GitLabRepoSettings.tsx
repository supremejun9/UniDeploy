import { useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ApiOutlined,
  CloudUploadOutlined,
  DeleteOutlined,
  EditOutlined,
  MoreOutlined,
  PlusOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Dropdown,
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
  createGitLabRepo,
  deleteGitLabRepo,
  listGitLabRepos,
  syncGitLabRepoTemplates,
  testGitLabRepo,
  updateGitLabRepo,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import EmptyState from '../../components/EmptyState'
import QueryState from '../../components/ui/QueryState'
import type { GitLabRepo } from '../../types/setting'
import SettingsSection from './SettingsSection'

const purposeLabels: Record<string, string> = {
  template: '应用模板仓',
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
}

export default function GitLabRepoSettingsPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [modalOpen, setModalOpen] = useState(false)
  const [editing, setEditing] = useState<GitLabRepo | null>(null)
  const [form] = Form.useForm<GitLabRepoFormValues>()
  const purpose = Form.useWatch('purpose', form)
  const [testResults, setTestResults] = useState<Record<string, { ok: boolean; msg: string }>>({})

  const listQuery = useQuery({
    queryKey: ['gitlab-repos'],
    queryFn: listGitLabRepos,
  })

  useEffect(() => {
    if (editing) {
      form.setFieldsValue({
        name: editing.name,
        url: editing.url,
        token: undefined,
        default_branch: editing.default_branch,
        purpose: editing.purpose,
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
    mutationFn: (id: string) => deleteGitLabRepo(id),
    onSuccess: () => {
      message.success('仓库已删除')
      void invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const [testingId, setTestingId] = useState<string | null>(null)
  const [syncingId, setSyncingId] = useState<string | null>(null)

  const handleSyncTemplates = async (record: GitLabRepo) => {
    setSyncingId(record.id)
    try {
      const res = await syncGitLabRepoTemplates(record.id)
      if (res.up_to_date) {
        message.success(`内置 4 套通用 Helm 模板已是最新（${res.branch}），已刷新本地缓存`)
      } else {
        const shortSha = res.commit_id ? res.commit_id.slice(0, 8) : ''
        message.success(
          `同步完成${shortSha ? ` (${shortSha})` : ''}：新建 ${res.files_created} / 更新 ${res.files_updated} 个模板文件，已刷新本地缓存`,
        )
      }
    } catch (error) {
      message.error(extractErrorMessage(error))
    } finally {
      setSyncingId(null)
    }
  }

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
      width: 136,
      ellipsis: true,
      render: (v: string) => <Typography.Text strong>{v}</Typography.Text>,
    },
    {
      title: '地址',
      dataIndex: 'url',
      ellipsis: { showTitle: false },
      render: (v: string) => (
        <Tooltip title={v}>
          <Typography.Text code ellipsis style={{ maxWidth: '100%' }}>
            {v}
          </Typography.Text>
        </Tooltip>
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
      title: '连通状态',
      key: 'status',
      width: 102,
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
          {record.purpose === 'template' ? (
            <Popconfirm
              title="同步内置 Helm 模板到该仓库？"
              description="将平台内置的 4 套通用 Chart（java-springboot / go-generic / node-generic / generic）原子提交到 templates/ 并立即刷新本地渲染缓存。"
              onConfirm={() => void handleSyncTemplates(record)}
              okText="立即同步"
              cancelText="取消"
            >
              <Button
                size="small"
                type="primary"
                ghost
                icon={<CloudUploadOutlined />}
                loading={syncingId === record.id}
              >
                同步模板
              </Button>
            </Popconfirm>
          ) : (
            <Button
              size="small"
              onClick={() => {
                setEditing(record)
                setModalOpen(true)
              }}
            >
              编辑
            </Button>
          )}
          <Button
            size="small"
            loading={testingId === record.id}
            onClick={() => void handleTest(record)}
          >
            测试连接
          </Button>
          <Dropdown
            trigger={['click']}
            menu={{
              items: [
                ...(record.purpose === 'template'
                  ? [
                      {
                        key: 'edit',
                        icon: <EditOutlined />,
                        label: '编辑仓库',
                        onClick: () => {
                          setEditing(record)
                          setModalOpen(true)
                        },
                      },
                    ]
                  : []),
                {
                  key: 'delete',
                  icon: <DeleteOutlined />,
                  danger: true,
                  label: '删除仓库',
                  onClick: () => confirmDeleteRepo(record),
                },
              ],
            }}
          >
            <Button size="small" icon={<MoreOutlined />} aria-label="更多操作" />
          </Dropdown>
        </Space>
      ),
    },
  ]

  return (
    <SettingsSection
      icon={<ApiOutlined />}
      title="GitOps 模板仓库"
      description="配置应用模板仓库（purpose=template）：存量纳管与新建应用统一从此处读取 templates/ 通用模板并写入 apps/<环境>/<应用>/ 配置。"
      extra={
        <Space>
          <Button
            icon={<ReloadOutlined />}
            aria-label="刷新模板仓库"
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
        errorTitle="GitOps 模板仓库加载失败"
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
          locale={{ emptyText: <EmptyState description="还没有配置 GitOps 模板仓库" /> }}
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
        </Form>
      </Modal>
    </SettingsSection>
  )
}
