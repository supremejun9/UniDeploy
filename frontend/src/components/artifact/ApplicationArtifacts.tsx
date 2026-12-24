import { useMutation, useQuery } from '@tanstack/react-query'
import { DownloadOutlined } from '@ant-design/icons'
import { Alert, Button, Space, Table, Typography, message } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { downloadArtifact, listArtifactRepositories, listArtifacts } from '../../api/artifacts'
import { extractErrorMessage } from '../../api/client'
import type { Artifact } from '../../types/artifact'
import EmptyState from '../EmptyState'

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

export default function ApplicationArtifacts({ applicationId }: { applicationId: string }) {
  const reposQuery = useQuery({
    queryKey: ['artifact-repositories'],
    queryFn: listArtifactRepositories,
  })

  const artifactsQueries = useQuery({
    queryKey: ['application-artifacts', applicationId, reposQuery.data?.length ?? 0],
    queryFn: async () => {
      const repos = reposQuery.data ?? []
      // 批次 3.9：服务端按应用过滤，每仓库单页拉取（100 条保护上限），
      // 不再全仓库分页遍历后前端 filter
      const perRepo = await Promise.all(
        repos.map(async (repo) => {
          const res = await listArtifacts(repo.id, {
            page: 1,
            page_size: 100,
            application_id: applicationId,
          })
          return { name: repo.name, items: res.items, total: res.total }
        }),
      )
      // 单页 100 条保护上限：仅在返回结构中记录被截断仓库名，改为页面内联 Alert 呈现，避免后台自动重拉反复弹出 message.warning
      const truncated = new Set<string>()
      for (const repo of perRepo) {
        if (repo.items.length < repo.total) truncated.add(repo.name)
      }
      const items = perRepo
        .flatMap((repo) => repo.items)
        .sort((a, b) => (a.created_at < b.created_at ? 1 : -1))
      return { items, truncatedRepos: [...truncated] }
    },
    enabled: !!reposQuery.data,
  })

  const downloadMutation = useMutation({
    mutationFn: (artifact: Artifact) => downloadArtifact(artifact),
    onSuccess: () => message.success('制品已开始下载'),
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const columns: ColumnsType<Artifact> = [
    {
      title: '文件名',
      dataIndex: 'file_name',
      render: (v: string) => <Typography.Text strong>{v}</Typography.Text>,
    },
    {
      title: '版本',
      dataIndex: 'version',
      width: 140,
      render: (v: string) => (v ? <Typography.Text code>{v}</Typography.Text> : '-'),
    },
    {
      title: '大小',
      dataIndex: 'size',
      width: 110,
      render: (v: number) => formatSize(v),
    },
    {
      title: '所在仓库',
      dataIndex: 'repository_id',
      width: 180,
      render: (repoId: string) =>
        reposQuery.data?.find((r) => r.id === repoId)?.name ?? repoId,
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
      width: 120,
      render: (_, record) => (
        <Space>
          <Button
            size="small"
            icon={<DownloadOutlined />}
            loading={
              downloadMutation.isPending && downloadMutation.variables?.id === record.id
            }
            onClick={() => downloadMutation.mutate(record)}
          >
            下载
          </Button>
        </Space>
      ),
    },
  ]

  if (reposQuery.isError) {
    return (
      <Alert
        type="error"
        showIcon
        message="制品仓库加载失败"
        description={extractErrorMessage(reposQuery.error)}
        action={
          <Button size="small" loading={reposQuery.isFetching} onClick={() => void reposQuery.refetch()}>
            重试
          </Button>
        }
      />
    )
  }

  if (artifactsQueries.isError) {
    return (
      <Alert
        type="error"
        showIcon
        message="制品列表加载失败"
        description={extractErrorMessage(artifactsQueries.error)}
        action={
          <Button size="small" loading={artifactsQueries.isFetching} onClick={() => void artifactsQueries.refetch()}>
            重试
          </Button>
        }
      />
    )
  }

  const artifacts = artifactsQueries.data?.items ?? []
  const truncatedRepos = artifactsQueries.data?.truncatedRepos ?? []

  if (!artifactsQueries.isLoading && artifacts.length === 0) {
    return <EmptyState description="该应用暂无关联制品——上传制品时选择关联应用即可在此查看" kind="artifact" />
  }

  return (
    <div>
      {truncatedRepos.length > 0 && (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 12 }}
          message={`仓库 ${truncatedRepos.join('、')} 关联制品超过 100 条，当前仅展示最新 100 条`}
        />
      )}
      <Table<Artifact>
        rowKey="id"
        size="middle"
        scroll={{ x: 'max-content' }}
        columns={columns}
        dataSource={artifacts}
        loading={reposQuery.isFetching || (artifactsQueries.isFetching && !artifactsQueries.data)}
        pagination={{ pageSize: 10, hideOnSinglePage: true, showTotal: (t) => `共 ${t} 个制品` }}
        locale={{ emptyText: '该应用暂无关联制品，可在「制品管理」上传时关联本应用' }}
      />
    </div>
  )
}
