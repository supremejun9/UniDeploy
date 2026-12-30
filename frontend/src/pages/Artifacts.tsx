import { useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  DeleteOutlined,
  DownloadOutlined,
  ExportOutlined,
  InboxOutlined,
  PlusOutlined,
  ReloadOutlined,
  SettingOutlined,
} from '@ant-design/icons'
import {
  Button,
  Drawer,
  Form,
  Input,
  Modal,
  Popconfirm,
  Select,
  Space,
  Table,
  Tooltip,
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
import PageHeader from '../components/ui/PageHeader'
import PrimaryButton from '../components/ui/PrimaryButton'
import QueryState from '../components/ui/QueryState'
import { useIsMobile } from '../theme/hooks'
import { ui } from '../theme/tokens'
import type { Artifact, ArtifactRepository } from '../types/artifact'
import { formatSize } from '../utils/format'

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
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const queryClient = useQueryClient()

  const [repoModalOpen, setRepoModalOpen] = useState(false)
  const [manageOpen, setManageOpen] = useState(false)
  const [helpOpen, setHelpOpen] = useState(false)
  const [uploadRepo, setUploadRepo] = useState<ArtifactRepository | null>(null)

  const repoParam = searchParams.get('repo') ?? ''
  const search = searchParams.get('q') ?? ''
  const page = Math.max(1, Number.parseInt(searchParams.get('page') ?? '1', 10) || 1)
  const rawPageSize = Number.parseInt(searchParams.get('page_size') ?? '20', 10)
  const pageSize = [10, 20, 50, 100].includes(rawPageSize) ? rawPageSize : 20

  const [searchInput, setSearchInput] = useState(search)
  useEffect(() => {
    setSearchInput(search)
  }, [search])

  const [repoForm] = Form.useForm<RepoFormValues>()
  const [uploadForm] = Form.useForm<UploadFormValues>()

  const updateUrlParams = (
    patch: Partial<{ repo: string | null; q: string; page: number; pageSize: number }>,
  ) => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        if ('repo' in patch) {
          if (patch.repo) next.set('repo', patch.repo)
          else next.delete('repo')
        }
        if ('q' in patch) {
          const trimmed = (patch.q ?? '').trim()
          if (trimmed) next.set('q', trimmed)
          else next.delete('q')
        }
        if ('page' in patch) {
          if (patch.page && patch.page > 1) next.set('page', String(patch.page))
          else next.delete('page')
        }
        if ('pageSize' in patch) {
          if (patch.pageSize && patch.pageSize !== 20) next.set('page_size', String(patch.pageSize))
          else next.delete('page_size')
        }
        return next
      },
      { replace: true },
    )
  }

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

  const repos = useMemo(() => reposQuery.data ?? [], [reposQuery.data])
  const selectedRepo = useMemo(() => {
    if (!repos.length) return null
    return (
      repos.find((repo) => repo.id === repoParam || repo.name === repoParam) ?? repos[0] ?? null
    )
  }, [repos, repoParam])
  const selectedRepoId = selectedRepo?.id ?? null

  useEffect(() => {
    if (
      repoParam &&
      repos.length > 0 &&
      selectedRepo &&
      selectedRepo.id !== repoParam &&
      selectedRepo.name !== repoParam
    ) {
      updateUrlParams({ repo: selectedRepo.id, page: 1 })
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [repoParam, repos, selectedRepo])

  const artifactsQuery = useQuery({
    queryKey: ['repository-artifacts', selectedRepoId, page, pageSize, search],
    queryFn: () => listArtifacts(selectedRepoId!, { page, page_size: pageSize, search }),
    enabled: !!selectedRepoId,
    placeholderData: (prev) => prev,
  })

  const invalidate = async () => {
    await queryClient.invalidateQueries({ queryKey: ['artifact-repositories'] })
    await queryClient.invalidateQueries({ queryKey: ['repository-artifacts'] })
  }

  const createRepoMutation = useMutation({
    mutationFn: (values: RepoFormValues) =>
      createArtifactRepository({
        name: values.name,
        description: values.description,
        storage_path: values.storage_path,
      }),
    onSuccess: async (repo) => {
      message.success('制品仓库已创建')
      setRepoModalOpen(false)
      updateUrlParams({ repo: repo.id, q: '', page: 1 })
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

  const openCreateRepo = () => {
    repoForm.resetFields()
    setRepoModalOpen(true)
  }

  const openUpload = (repo: ArtifactRepository) => {
    uploadForm.resetFields()
    setUploadRepo(repo)
  }

  const artifactColumns: ColumnsType<Artifact> = [
    {
      title: '文件名',
      dataIndex: 'file_name',
      key: 'file',
      render: (name: string, artifact) => (
        <div className="ud-artifact-identity">
          <div>
            <Typography.Text strong>{name}</Typography.Text>
            {artifact.sha256 ? (
              <div className="ud-artifact-sha">
                <Tooltip title={`SHA-256: ${artifact.sha256}`}>
                  <Typography.Text
                    copyable={{ text: artifact.sha256 }}
                    style={{ fontSize: 12, color: 'var(--ud-text-tertiary)' }}
                  >
                    sha256:{artifact.sha256.slice(0, 10)}
                  </Typography.Text>
                </Tooltip>
              </div>
            ) : null}
          </div>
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
      width: 144,
      ellipsis: true,
      render: (v: string) =>
        v ? (
          <Typography.Text code copyable={{ text: v }} className="ud-mono" title={v}>
            {v}
          </Typography.Text>
        ) : (
          '-'
        ),
    },
    {
      title: '大小',
      dataIndex: 'size',
      width: 112,
      sorter: (a, b) => a.size - b.size,
      render: (v: number) => <span className="ud-mono">{formatSize(v)}</span>,
    },
    {
      title: '关联应用',
      dataIndex: 'application',
      key: 'application',
      width: 168,
      render: (_, r) => {
        const targetAppId = r.application?.id ?? r.application_id
        const appName = r.application?.name
        if (!targetAppId || !appName) return '-'
        return (
          <Typography.Link
            onClick={() => navigate(`/applications/${targetAppId}`)}
            style={{ fontSize: 13 }}
          >
            {appName} <ExportOutlined aria-hidden="true" style={{ fontSize: 11 }} />
          </Typography.Link>
        )
      },
    },
    { title: '上传人', dataIndex: 'uploaded_by', width: 120 },
    {
      title: '上传时间',
      dataIndex: 'created_at',
      width: 165,
      sorter: (a, b) => Date.parse(a.created_at) - Date.parse(b.created_at),
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm'),
    },
    {
      title: '操作',
      key: 'actions',
      width: mobile ? 112 : 148,
      fixed: 'right',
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
          {record.storage_path && (
            <span className="ud-code-chip" title={record.storage_path}>
              {record.storage_path}
            </span>
          )}
        </div>
      ),
    },
    { title: '描述', dataIndex: 'description', ellipsis: true },
    { title: '创建人', dataIndex: 'created_by', width: 120 },
    {
      title: '操作',
      key: 'actions',
      width: 150,
      render: (_, record) => (
        <div className="ud-artifact-actions">
          {canUpload ? (
            <Button size="small" type="primary" onClick={() => openUpload(record)}>
              上传
            </Button>
          ) : (
            <DisabledWithReason reason={uploadReason}>
              <Button size="small" type="primary" disabled>
                上传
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
              <Button danger size="small" icon={<DeleteOutlined />} aria-label="删除仓库" />
            </Popconfirm>
          ) : (
            <DisabledWithReason reason={deleteReason}>
              <Button
                danger
                size="small"
                icon={<DeleteOutlined />}
                aria-label="删除仓库"
                disabled
              />
            </DisabledWithReason>
          )}
        </div>
      ),
    },
  ]

  const artifacts = useMemo(() => artifactsQuery.data?.items ?? [], [artifactsQuery.data?.items])
  const totalArtifacts = artifactsQuery.data?.total ?? artifacts.length
  const pageBytes = useMemo(() => artifacts.reduce((sum, item) => sum + (item.size || 0), 0), [artifacts])
  const linkedAppCount = useMemo(
    () => artifacts.filter((item) => !!(item.application?.id ?? item.application_id)).length,
    [artifacts],
  )
  const lastSync = artifactsQuery.dataUpdatedAt
    ? dayjs(artifactsQuery.dataUpdatedAt).format('HH:mm:ss')
    : '—'

  return (
    <div className="ud-artifacts">
      <PageHeader
        title="制品管理"
        subtitle="构建产物与通用部署包托管（PVC 持久化存储） · 按仓库归档与版本追溯"
        extra={
          <Space wrap>
            <Button icon={<SettingOutlined />} onClick={() => setManageOpen(true)}>
              管理仓库
            </Button>
            {!canUpload ? (
              <DisabledWithReason reason={uploadReason}>
                <PrimaryButton icon={<PlusOutlined />} disabled>
                  上传制品
                </PrimaryButton>
              </DisabledWithReason>
            ) : !selectedRepo ? (
              <DisabledWithReason reason="请先创建一个制品仓库后再上传">
                <PrimaryButton icon={<PlusOutlined />} disabled>
                  上传制品
                </PrimaryButton>
              </DisabledWithReason>
            ) : (
              <PrimaryButton icon={<PlusOutlined />} onClick={() => openUpload(selectedRepo)}>
                上传制品
              </PrimaryButton>
            )}
          </Space>
        }
      />

      {reposQuery.isError && !reposQuery.data ? (
        <GlassCard>
          <QueryState
            isError
            error={reposQuery.error}
            errorTitle="制品仓库加载失败"
            onRetry={() => void reposQuery.refetch()}
            retrying={reposQuery.isFetching}
          />
        </GlassCard>
      ) : !reposQuery.isLoading && repos.length === 0 ? (
        <GlassCard>
          <EmptyState
            description="还没有制品仓库，先创建一个仓库再上传制品包"
            kind="artifact"
            action={canUpload ? { label: '新建第一个仓库', onClick: openCreateRepo } : undefined}
          />
          <div className="ud-artifact-hint">
            上传制品包时选择关联应用，制品会同步出现在应用详情的「制品」页，供主机部署或离线分发按版本号拉取。
          </div>
        </GlassCard>
      ) : (
        <>
          {repos.length > 0 && (
            <div className="ud-statline" style={{ marginBottom: 14 }}>
              <div className="ud-statline-cell">
                <span className="ud-statline-label">制品仓库数</span>
                <span className="ud-statline-val">{repos.length}</span>
              </div>
              <div className="ud-statline-cell">
                <span className="ud-statline-label">当前仓库制品数</span>
                <span className="ud-statline-val" style={{ color: ui.primaryText }}>
                  {totalArtifacts}
                </span>
              </div>
              <div className="ud-statline-cell">
                <span className="ud-statline-label">本页体积合计</span>
                <span className="ud-statline-val">{formatSize(pageBytes)}</span>
              </div>
              <div className="ud-statline-cell">
                <span className="ud-statline-label">本页已关联应用</span>
                <span className="ud-statline-val" style={{ color: ui.successText }}>
                  {linkedAppCount} / {artifacts.length}
                </span>
              </div>
            </div>
          )}

          <GlassCard>
            <div className="ud-artifact-workbench-head">
              <div className="ud-artifact-toolbar-row">
                <Select
                  aria-label="选择制品仓库"
                  className="ud-artifact-repo-select"
                  value={selectedRepoId ?? undefined}
                  loading={reposQuery.isFetching}
                  onChange={(id) => {
                    setSearchInput('')
                    updateUrlParams({ repo: id, q: '', page: 1 })
                  }}
                  options={repos.map((repo) => ({
                    value: repo.id,
                    label:
                      repo.storage_path && repo.storage_path !== repo.name
                        ? `${repo.name} · ${repo.storage_path}`
                        : repo.name,
                  }))}
                />
                <Input.Search
                  aria-label="搜索制品"
                  allowClear
                  placeholder="搜索文件名或版本号"
                  className="ud-artifact-search"
                  value={searchInput}
                  onChange={(event) => {
                    const nextVal = event.target.value
                    setSearchInput(nextVal)
                    if (!nextVal) {
                      updateUrlParams({ q: '', page: 1 })
                    }
                  }}
                  onSearch={(value) => {
                    updateUrlParams({ q: value, page: 1 })
                  }}
                />
                {search ? (
                  <Button
                    onClick={() => {
                      setSearchInput('')
                      updateUrlParams({ q: '', page: 1 })
                    }}
                  >
                    重置筛选
                  </Button>
                ) : null}
                <div className="ud-artifact-toolbar-sp" />
                <span className="ud-artifact-sync">最近同步 {lastSync}</span>
                <Button
                  icon={<ReloadOutlined />}
                  loading={artifactsQuery.isFetching}
                  onClick={() => void artifactsQuery.refetch()}
                >
                  刷新
                </Button>
              </div>
              {selectedRepo && (selectedRepo.description || selectedRepo.storage_path) ? (
                <div className="ud-artifact-repo-meta">
                  <span>{selectedRepo.description || `当前仓库：${selectedRepo.name}`}</span>
                  {selectedRepo.storage_path ? (
                    <Typography.Text
                      code
                      copyable={{ text: selectedRepo.storage_path }}
                      style={{ fontSize: 12 }}
                    >
                      {selectedRepo.storage_path}
                    </Typography.Text>
                  ) : null}
                </div>
              ) : null}
            </div>

            <QueryState
              isError={artifactsQuery.isError && !artifactsQuery.data}
              error={artifactsQuery.error}
              errorTitle="制品列表加载失败"
              onRetry={() => void artifactsQuery.refetch()}
              retrying={artifactsQuery.isFetching}
            >
              <Table<Artifact>
                rowKey="id"
                size="middle"
                columns={
                  mobile
                    ? artifactColumns.filter(
                        ({ key }) => key === 'file' || key === 'application' || key === 'actions',
                      )
                    : artifactColumns
                }
                dataSource={artifacts}
                loading={artifactsQuery.isFetching && !artifactsQuery.data}
                scroll={{ x: 'max-content' }}
                locale={{
                  emptyText: (
                    <EmptyState
                      description={
                        search
                          ? '未找到符合条件的制品'
                          : selectedRepo
                            ? `${selectedRepo.name} 还没有制品`
                            : '该仓库还没有制品'
                      }
                      kind="artifact"
                      action={
                        !search && selectedRepo && canUpload
                          ? { label: '上传第一个制品', onClick: () => openUpload(selectedRepo) }
                          : undefined
                      }
                    >
                      {!search && (
                        <div className="ud-artifact-empty-extra">
                          上传制品包时选择关联应用，制品会出现在应用详情的「制品」页，并在部署时支持按版本号选择。
                          <button
                            type="button"
                            className="ud-artifact-link"
                            onClick={() => setHelpOpen(true)}
                          >
                            查看上传说明
                          </button>
                        </div>
                      )}
                    </EmptyState>
                  ),
                }}
                pagination={{
                  current: page,
                  pageSize,
                  total: artifactsQuery.data?.total ?? 0,
                  hideOnSinglePage: true,
                  showSizeChanger: true,
                  pageSizeOptions: [10, 20, 50, 100],
                  showTotal: (t) => `共 ${t} 件制品`,
                  onChange: (p, ps) => {
                    updateUrlParams({
                      page: ps !== pageSize ? 1 : p,
                      pageSize: ps,
                    })
                  },
                }}
              />
            </QueryState>
          </GlassCard>
          <div className="ud-artifact-hint">
            支持人工上传或由流水线构建节点自动归档推送，关联应用后可在应用详情页统一查阅与下载。
          </div>
        </>
      )}

      <Drawer
        title="管理制品仓库"
        open={manageOpen}
        onClose={() => setManageOpen(false)}
        width="min(640px, 94vw)"
        destroyOnHidden
        extra={
          canUpload ? (
            <Button type="primary" size="small" icon={<PlusOutlined />} onClick={openCreateRepo}>
              新建仓库
            </Button>
          ) : (
            <DisabledWithReason reason={uploadReason}>
              <Button type="primary" size="small" icon={<PlusOutlined />} disabled>
                新建仓库
              </Button>
            </DisabledWithReason>
          )
        }
      >
        <Table<ArtifactRepository>
          rowKey="id"
          size="small"
          columns={repoColumns}
          dataSource={repos}
          loading={reposQuery.isFetching && !reposQuery.data}
          pagination={false}
          scroll={repos.length ? { x: 'max-content' } : undefined}
          locale={{ emptyText: '还没有制品仓库' }}
        />
        <div className="ud-artifact-hint">
          删除仓库会同时删除仓库内的全部制品文件，且不可恢复。
        </div>
      </Drawer>

      <Modal
        title="新建制品仓库"
        open={repoModalOpen}
        onCancel={() => setRepoModalOpen(false)}
        onOk={() => {
          void repoForm
            .validateFields()
            .then((values) => createRepoMutation.mutate(values))
            .catch(() => undefined)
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
        onOk={() => {
          void uploadForm
            .validateFields()
            .then((values) => uploadMutation.mutate(values))
            .catch(() => undefined)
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

      <Modal
        title="上传制品说明"
        open={helpOpen}
        onCancel={() => setHelpOpen(false)}
        footer={<Button onClick={() => setHelpOpen(false)}>知道了</Button>}
      >
        <ol className="ud-artifact-help">
          <li>在仓库下拉框选择目标仓库后点「上传制品」，选择文件并填写版本号。</li>
          <li>选择「关联应用」后，制品会同步出现在对应应用详情的「制品」页。</li>
          <li>部署时可以按版本号选择该制品包；流水线构建节点完成后也可自动归档推送。</li>
        </ol>
      </Modal>
    </div>
  )
}
