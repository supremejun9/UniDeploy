import { useMutation, useQuery } from '@tanstack/react-query'
import { DownloadOutlined } from '@ant-design/icons'
import { Button, Space, Table, Typography, message } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { downloadArtifact, listArtifactRepositories, listArtifacts } from '../../api/artifacts'
import { extractErrorMessage } from '../../api/client'
import type { Artifact } from '../../types/artifact'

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
      // 接口已分页（R14）：逐仓库按 100 条/页遍历拉全，再按应用过滤；
      // 关联制品通常仅少量页面，超出 total 或空页即停
      const perRepo = await Promise.all(
        repos.map(async (repo) => {
          const out: Artifact[] = []
          for (let page = 1; ; page++) {
            const res = await listArtifacts(repo.id, { page, page_size: 100 })
            out.push(...res.items)
            if (out.length >= res.total || res.items.length === 0) break
          }
          return out
        }),
      )
      const merged = perRepo.flat().filter((a) => a.application_id === applicationId)
      return merged.sort((a, b) => (a.created_at < b.created_at ? 1 : -1))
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

  return (
    <Table<Artifact>
      rowKey="id"
      size="middle"
      columns={columns}
      dataSource={artifactsQueries.data ?? []}
      loading={reposQuery.isFetching || (artifactsQueries.isFetching && !artifactsQueries.data)}
      pagination={{ pageSize: 10, hideOnSinglePage: true, showTotal: (t) => `共 ${t} 个制品` }}
      locale={{ emptyText: '该应用暂无关联制品，可在「制品管理」上传时关联本应用' }}
    />
  )
}
