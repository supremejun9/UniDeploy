import { useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  DeleteOutlined,
  DownloadOutlined,
  DownOutlined,
  InboxOutlined,
  PlusOutlined,
  ReloadOutlined,
  RightOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Form,
  Input,
  Modal,
  Popconfirm,
  Select,
  Space,
  Table,
  Tag,
  Typography,
  Upload,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import type { UploadFile } from 'antd/es/upload/interface'
import dayjs from 'dayjs'
import {
  createArtifactRepository,
  deleteArtifact,
  deleteArtifactRepository,
  downloadArtifact,
  listArtifactRepositories,
  listArtifacts,
  uploadArtifact,
} from '../api/artifacts'
import { listApplicationOptions } from '../api/applications'
import { extractErrorMessage } from '../api/client'
import { PERM, hasPerm } from '../auth/permissions'
import { useAuthStore } from '../stores/authStore'
import DisabledWithReason from '../components/DisabledWithReason'
import EmptyState from '../components/EmptyState'
import GlassCard from '../components/ui/GlassCard'
import PrimaryButton from '../components/ui/PrimaryButton'
import PageHeader from '../components/ui/PageHeader'
import { useIsMobile } from '../theme/hooks'
import type { Artifact, ArtifactRepository } from '../types/artifact'

function formatSize(bytes: number): string {
  if (bytes <= 0) return '-'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let value = bytes
  let i = 0
  while (value >= 1024 && i < units.length - 1) {
    value /= 1024
    i++
  }
  return `${value.toFixed(value >= 100 || i === 0 ? 0 : 1)} ${units[i]}`
}

interface RepoFormValues {
  name: string
  description: string
  storage_path?: string
}

interface UploadFormValues {
  version?: string
  application_id?: string
  file?: UploadFile[]
}

export default function ArtifactsPage() {
  const mobile = useIsMobile()
  const queryClient = useQueryClient()
  const [repoModalOpen, setRepoModalOpen] = useState(false)
  const [uploadRepo, setUploadRepo] = useState<ArtifactRepository | null>(null)
  const [repoForm] = Form.useForm<RepoFormValues>()
  const [uploadForm] = Form.useForm<UploadFormValues>()

  // 写操作按钮级权限：无权限时删除/上传/新建按钮禁用并悬浮提示
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canDelete = hasPerm(user, permissions, PERM.ArtifactsDelete)
  const canUpload = hasPerm(user, permissions, PERM.ArtifactsUpload)
  const deleteReason = '当前账号无删除权限（artifacts:delete），请联系管理员'
  const uploadReason = '当前账号无上传权限（artifacts:upload），请联系管理员'

  const reposQuery = useQuery({
    queryKey: ['artifact-repositories'],
    queryFn: listArtifactRepositories,
  })
  const appsQuery = useQuery({
    queryKey: ['applications-options'],
    queryFn: listApplicationOptions,
    enabled: !!uploadRepo,
  })

  const invalidate = async () => {
    await queryClient.invalidateQueries({ queryKey: ['artifact-repositories'] })
    await queryClient.invalidateQueries({ queryKey: ['repository-artifacts'] })
    await queryClient.invalidateQueries({ queryKey: ['application-artifacts'] })
  }

  const createRepoMutation = useMutation({
    mutationFn: (values: RepoFormValues) =>
      createArtifactRepository({
        name: values.name,
        description: values.description,
        storage_path: values.storage_path,
      }),
    onSuccess: async () => {
      message.success('制品仓库已创建')
      setRepoModalOpen(false)
      await invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const deleteRepoMutation = useMutation({
    mutationFn: (id: string) => deleteArtifactRepository(id),
    onSuccess: async () => {
      message.success('仓库及其制品已删除')
      await invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const uploadMutation = useMutation({
    mutationFn: (values: UploadFormValues) => {
      const rawFile = values.file?.[0]?.originFileObj
      if (!uploadRepo || !rawFile) {
        return Promise.reject(new Error('请选择要上传的制品文件'))
      }
      return uploadArtifact(uploadRepo.id, {
        file: rawFile,
        version: values.version,
        application_id: values.application_id,
      })
    },
    onSuccess: async () => {
      message.success('制品上传成功')
      setUploadRepo(null)
      uploadForm.resetFields()
      await invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const deleteArtifactMutation = useMutation({
    mutationFn: (id: string) => deleteArtifact(id),
    onSuccess: async () => {
      message.success('制品已删除')
      await invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const downloadMutation = useMutation({
    mutationFn: (artifact: Artifact) => downloadArtifact(artifact),
    onSuccess: () => message.success('制品已开始下载'),
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const artifactColumns: ColumnsType<Artifact> = [
    {
      title: '文件名',
      dataIndex: 'file_name',
      key: 'file',
      render: (name: string, artifact) => (
        <div className="ud-artifact-identity">
          <Typography.Text strong>{name}</Typography.Text>
          {mobile && artifact.version && (
            <span className="ud-code-chip" title={artifact.version}>
              {artifact.version}
            </span>
          )}
        </div>
      ),
    },
    {
      title: '版本',
      dataIndex: 'version',
      width: 140,
      ellipsis: true,
      render: (v: string) =>
        v ? (
          <Typography.Text code className="ud-mono" title={v}>
            {v}
          </Typography.Text>
        ) : (
          '-'
        ),
    },
    {
      title: '大小',
      dataIndex: 'size',
      width: 110,
      render: (v: number) => <span className="ud-mono">{formatSize(v)}</span>,
    },
    {
      title: '关联应用',
      dataIndex: 'application',
      width: 160,
      render: (_, r) => r.application?.name ?? '-',
    },
    { title: '上传人', dataIndex: 'uploaded_by', width: 120 },
    {
      title: '上传时间',
      dataIndex: 'created_at',
      width: 165,
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm'),
    },
    {
      title: '操作',
      key: 'actions',
      width: mobile ? 112 : 164,
      render: (_, record) => (
        <div className="ud-artifact-actions">
          <Button
            size="small"
            icon={<DownloadOutlined />}
            aria-label="下载制品"
            title="下载制品"
            loading={downloadMutation.isPending && downloadMutation.variables?.id === record.id}
            onClick={() => downloadMutation.mutate(record)}
          >
            {!mobile && '下载'}
          </Button>
          {canDelete ? (
            <Popconfirm
              title="确认删除该制品？"
              description="删除后物理文件不可恢复"
              okText="删除"
              okButtonProps={{ danger: true, loading: deleteArtifactMutation.isPending }}
              onConfirm={() => deleteArtifactMutation.mutate(record.id)}
            >
              <Button danger size="small" icon={<DeleteOutlined />} aria-label="删除制品" />
            </Popconfirm>
          ) : (
            <DisabledWithReason reason={deleteReason}>
              <Button
                danger
                size="small"
                icon={<DeleteOutlined />}
                aria-label="删除制品"
                disabled
              />
            </DisabledWithReason>
          )}
        </div>
      ),
    },
  ]

  const repoColumns: ColumnsType<ArtifactRepository> = [
    {
      title: '仓库名称',
      dataIndex: 'name',
      key: 'repository',
      render: (name: string, record) => (
        <div className="ud-artifact-identity">
          <Typography.Text strong>{name}</Typography.Text>
          {mobile
            ? record.description && (
                <Typography.Text type="secondary">{record.description}</Typography.Text>
              )
            : record.storage_path && <Tag title={record.storage_path}>{record.storage_path}</Tag>}
        </div>
      ),
    },
    { title: '描述', dataIndex: 'description', ellipsis: true },
    { title: '创建人', dataIndex: 'created_by', width: 130 },
    {
      title: '创建时间',
      dataIndex: 'created_at',
      width: 165,
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm'),
    },
    {
      title: '操作',
      key: 'actions',
      width: mobile ? 116 : 206,
      render: (_, record) => (
        <div className="ud-artifact-actions">
          {canUpload ? (
            <Button
              size="small"
              type="primary"
              icon={mobile ? undefined : <PlusOutlined />}
              aria-label="上传制品"
              onClick={() => {
                uploadForm.resetFields()
                setUploadRepo(record)
              }}
            >
              {mobile ? '上传' : '上传制品'}
            </Button>
          ) : (
            <DisabledWithReason reason={uploadReason}>
              <Button
                size="small"
                type="primary"
                icon={mobile ? undefined : <PlusOutlined />}
                aria-label="上传制品"
                disabled
              >
                {mobile ? '上传' : '上传制品'}
              </Button>
            </DisabledWithReason>
          )}
          {canDelete ? (
            <Popconfirm
              title="确认删除该仓库？"
              description="仓库内全部制品（含物理文件）将被删除，不可恢复"
              okText="删除"
              okButtonProps={{ danger: true, loading: deleteRepoMutation.isPending }}
              onConfirm={() => deleteRepoMutation.mutate(record.id)}
            >
              <Button danger size="small" icon={<DeleteOutlined />} aria-label="删除仓库">
                {!mobile && '删除'}
              </Button>
            </Popconfirm>
          ) : (
            <DisabledWithReason reason={deleteReason}>
              <Button danger size="small" icon={<DeleteOutlined />} aria-label="删除仓库" disabled>
                {!mobile && '删除'}
              </Button>
            </DisabledWithReason>
          )}
        </div>
      ),
    },
  ]

  const repos = useMemo(() => reposQuery.data ?? [], [reposQuery.data])
  const visibleRepoColumns = mobile
    ? repoColumns.filter(({ key }) => key === 'repository' || key === 'actions')
    : repoColumns
  const visibleArtifactColumns = mobile
    ? artifactColumns.filter(({ key }) => key === 'file' || key === 'actions')
    : artifactColumns
  const openCreateRepo = () => {
    repoForm.resetFields()
    setRepoModalOpen(true)
  }

  return (
    <div className="ud-artifacts">
      <PageHeader
        title="制品管理"
        subtitle="制品仓库与版本化交付物"
        extra={
          <Space wrap>
            <Button
              icon={<ReloadOutlined />}
              aria-label="刷新制品仓库"
              onClick={() => reposQuery.refetch()}
              loading={reposQuery.isFetching}
            />
            {canUpload ? (
              <PrimaryButton icon={<PlusOutlined />} onClick={openCreateRepo}>
                新建仓库
              </PrimaryButton>
            ) : (
              <DisabledWithReason reason={uploadReason}>
                <PrimaryButton icon={<PlusOutlined />} disabled>
                  新建仓库
                </PrimaryButton>
              </DisabledWithReason>
            )}
          </Space>
        }
      />
      <GlassCard className="ud-artifact-surface">
        {reposQuery.isError && !reposQuery.data ? (
          <Alert
            type="error"
            showIcon
            message="制品仓库加载失败"
            description={extractErrorMessage(reposQuery.error)}
            action={
              <Button size="small" onClick={() => void reposQuery.refetch()}>
                重试
              </Button>
            }
          />
        ) : reposQuery.isSuccess && !repos.length ? (
          <EmptyState description="还没有制品仓库，先创建一个仓库再上传制品" kind="artifact" />
        ) : (
          <Table<ArtifactRepository>
            rowKey="id"
            size="small"
            tableLayout="fixed"
            columns={visibleRepoColumns}
            dataSource={repos}
            loading={reposQuery.isFetching && !reposQuery.data}
            pagination={false}
            scroll={!mobile && repos.length ? { x: 700 } : undefined}
            expandable={{
              columnWidth: mobile ? 52 : 44,
              expandedRowRender: (repo) => (
                <ArtifactList
                  repositoryId={repo.id}
                  columns={visibleArtifactColumns}
                  mobile={mobile}
                />
              ),
              expandIcon: ({ expanded, onExpand, record }) => (
                <Button
                  type="text"
                  size="small"
                  icon={expanded ? <DownOutlined /> : <RightOutlined />}
                  aria-label={`${expanded ? '收起' : '展开'} ${record.name} 的制品`}
                  aria-expanded={expanded}
                  onClick={(event) => onExpand(record, event)}
                />
              ),
            }}
          />
        )}
      </GlassCard>

      <Modal
        title="新建制品仓库"
        open={repoModalOpen}
        onCancel={() => setRepoModalOpen(false)}
        onOk={async () => {
          const values = await repoForm.validateFields()
          createRepoMutation.mutate(values)
        }}
        confirmLoading={createRepoMutation.isPending}
        okText="创建"
        cancelText="取消"
        destroyOnHidden
      >
        <Form form={repoForm} layout="vertical">
          <Form.Item
            name="name"
            label="仓库名称"
            rules={[{ required: true, message: '仓库名称不能为空' }]}
          >
            <Input placeholder="如 release-packages" />
          </Form.Item>
          <Form.Item name="description" label="描述">
            <Input placeholder="仓库用途说明（可选）" />
          </Form.Item>
          <Form.Item name="storage_path" label="存储路径" tooltip="默认与仓库名称一致">
            <Input placeholder="留空自动生成" />
          </Form.Item>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            本地文件系统存储（K8s 部署时挂载 PVC；OSS 对象存储为预留扩展）
          </Typography.Text>
        </Form>
      </Modal>

      <Modal
        title={uploadRepo ? `上传制品：${uploadRepo.name}` : '上传制品'}
        open={!!uploadRepo}
        onCancel={() => setUploadRepo(null)}
        onOk={async () => {
          const values = await uploadForm.validateFields()
          uploadMutation.mutate(values)
        }}
        confirmLoading={uploadMutation.isPending}
        okText="上传"
        cancelText="取消"
        destroyOnHidden
      >
        <Form form={uploadForm} layout="vertical">
          <Form.Item
            name="file"
            label="制品文件"
            valuePropName="fileList"
            getValueFromEvent={(e) => (Array.isArray(e) ? e : e?.fileList)}
            rules={[{ required: true, message: '请选择要上传的制品文件' }]}
          >
            <Upload.Dragger beforeUpload={() => false} maxCount={1}>
              <p className="ant-upload-drag-icon">
                <InboxOutlined />
              </p>
              <p className="ant-upload-text">点击或拖拽文件到此处上传</p>
            </Upload.Dragger>
          </Form.Item>
          <Form.Item name="version" label="版本号">
            <Input placeholder="如 v1.2.0" />
          </Form.Item>
          <Form.Item name="application_id" label="关联应用">
            <Select
              allowClear
              showSearch
              optionFilterProp="label"
              placeholder="选择应用（可选）"
              loading={appsQuery.isLoading}
              options={(appsQuery.data ?? []).map((a) => ({
                label: a.name,
                value: a.id,
              }))}
            />
          </Form.Item>
        </Form>
      </Modal>
    </div>
  )
}

function ArtifactList({
  repositoryId,
  columns,
  mobile,
}: {
  repositoryId: string
  columns: ColumnsType<Artifact>
  mobile: boolean
}) {
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(10)
  const [search, setSearch] = useState('')
  const [searchInput, setSearchInput] = useState('')
  const { data, isFetching, isError, error, refetch } = useQuery({
    queryKey: ['repository-artifacts', repositoryId, page, pageSize, search],
    queryFn: () => listArtifacts(repositoryId, { page, page_size: pageSize, search }),
    placeholderData: (prev) => prev,
  })
  return (
    <div className="ud-artifact-versions">
      <Input.Search
        aria-label="搜索制品"
        allowClear
        placeholder="搜索文件名或版本"
        enterButton={<Button>搜索</Button>}
        value={searchInput}
        onChange={(e) => setSearchInput(e.target.value)}
        onSearch={(v) => {
          setPage(1)
          setSearch(v.trim())
        }}
      />
      {isError && !data ? (
        <Alert
          type="error"
          showIcon
          message="制品版本加载失败"
          description={extractErrorMessage(error)}
          action={
            <Button size="small" onClick={() => void refetch()}>
              重试
            </Button>
          }
        />
      ) : (
        <Table<Artifact>
          rowKey="id"
          size="small"
          tableLayout="fixed"
          columns={columns}
          dataSource={data?.items ?? []}
          loading={isFetching && !data}
          scroll={!mobile && data?.items.length ? { x: 980 } : undefined}
          locale={{
            emptyText: (
              <EmptyState description={search ? '未找到符合条件的制品' : '该仓库还没有制品'} kind="artifact" />
            ),
          }}
          pagination={{
            current: page,
            pageSize,
            total: data?.total ?? 0,
            size: 'small',
            hideOnSinglePage: true,
            showSizeChanger: true,
            onChange: (p, ps) => {
              setPage(p)
              setPageSize(ps)
            },
          }}
        />
      )}
    </div>
  )
}
