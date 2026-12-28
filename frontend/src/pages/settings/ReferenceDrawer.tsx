import { Link } from 'react-router-dom'
import { Alert, Button, Drawer, Space, Table, Tag, Typography } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { extractErrorMessage } from '../../api/client'
import EmptyState from '../../components/EmptyState'
import type { ResourceReferenceItem, ResourceReferencesResult } from '../../types/setting'

interface NormalizedRefRow {
  key: string
  kind: string
  id: string
  name: string
  environment_name?: string
  detail?: string
}

const kindMeta: Record<string, { label: string; color: string }> = {
  application: { label: '应用', color: 'blue' },
  build_config: { label: '构建配置', color: 'cyan' },
  gitops_binding: { label: 'GitOps 绑定', color: 'geekblue' },
  environment: { label: '环境', color: 'geekblue' },
  pipeline: { label: '流水线', color: 'purple' },
}

function normalizeReferences(data?: ResourceReferencesResult): NormalizedRefRow[] {
  if (!data) return []
  const rows: NormalizedRefRow[] = []
  const push = (list: ResourceReferenceItem[] | undefined, fallbackKind: string) => {
    for (const raw of list ?? []) {
      const item = raw as ResourceReferenceItem & {
        resource_type?: string
        resource_id?: string
        resource_name?: string
        application_id?: string
        application_name?: string
      }
      const kind = item.kind || item.type || item.resource_type || fallbackKind
      const id = item.id || item.resource_id || item.application_id || ''
      const name = item.name || item.resource_name || item.application_name || id
      rows.push({
        key: `${kind}:${id}:${item.environment_id ?? ''}:${item.detail ?? ''}`,
        kind,
        id,
        name,
        environment_name: item.environment_name,
        detail: item.detail,
      })
    }
  }
  push(data.applications, 'application')
  push(data.environments, 'environment')
  push(data.pipelines, 'pipeline')
  if (rows.length === 0) {
    push(data.items, 'application')
  }
  return rows
}

interface ReferenceDrawerProps {
  open: boolean
  title: string
  loading: boolean
  error?: unknown
  data?: ResourceReferencesResult
  onClose: () => void
  onRetry?: () => void
}

export default function ReferenceDrawer({
  open,
  title,
  loading,
  error,
  data,
  onClose,
  onRetry,
}: ReferenceDrawerProps) {
  const rows = normalizeReferences(data)
  const total = data?.total ?? rows.length

  const columns: ColumnsType<NormalizedRefRow> = [
    {
      title: '资源类型',
      dataIndex: 'kind',
      width: 96,
      render: (k: string) => {
        const meta = kindMeta[k] ?? { label: k || '关联资源', color: 'default' }
        return <Tag color={meta.color}>{meta.label}</Tag>
      },
    },
    {
      title: '资源名称',
      dataIndex: 'name',
      render: (name: string, record) => {
        if (record.kind === 'application' && record.id) {
          return (
            <Link to={`/applications/${record.id}`} onClick={onClose}>
              {name}
            </Link>
          )
        }
        if (record.kind === 'environment') {
          return (
            <Link to="/environments" onClick={onClose}>
              {name}
            </Link>
          )
        }
        return <Typography.Text strong>{name}</Typography.Text>
      },
    },
    {
      title: '环境 / 说明',
      key: 'meta',
      render: (_, record) => (
        <Space size={6} wrap>
          {record.environment_name ? <Tag>{record.environment_name}</Tag> : null}
          {record.detail ? (
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {record.detail}
            </Typography.Text>
          ) : !record.environment_name ? (
            <Typography.Text type="secondary">-</Typography.Text>
          ) : null}
        </Space>
      ),
    },
  ]

  return (
    <Drawer
      title={title}
      open={open}
      onClose={onClose}
      width="min(600px, 94vw)"
      extra={<Tag color={total > 0 ? 'blue' : 'default'}>共 {total} 处引用</Tag>}
    >
      {error ? (
        <Alert
          type="error"
          showIcon
          message="引用明细加载失败"
          description={extractErrorMessage(error)}
          action={
            onRetry ? (
              <Button size="small" onClick={onRetry}>
                重试
              </Button>
            ) : undefined
          }
          style={{ marginBottom: 12 }}
        />
      ) : null}
      <Table<NormalizedRefRow>
        rowKey="key"
        size="small"
        columns={columns}
        dataSource={rows}
        loading={loading}
        pagination={false}
        locale={{ emptyText: <EmptyState description="当前暂无应用或环境引用此资源" /> }}
      />
    </Drawer>
  )
}
