import { useQuery } from '@tanstack/react-query'
import { Table, Tag, Tooltip, Typography } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { getApplicationRuntimeConfig } from '../../api/applications'
import type { ApplicationRuntimeConfig } from '../../types/application'
import GlassCard from '../../components/ui/GlassCard'
import { colors } from '../../theme/tokens'

// 实际运行配置(集群只读视角):与 GitOps 期望配置并排展示、互不替代
export default function RuntimeConfigCard({ appId }: { appId: string }) {
  const { data, isLoading } = useQuery({
    queryKey: ['application-runtime-config', appId],
    queryFn: () => getApplicationRuntimeConfig(appId),
  })
  const columns: ColumnsType<ApplicationRuntimeConfig> = [
    { title: '环境', dataIndex: 'environment_name', width: 120 },
    { title: '命名空间', dataIndex: 'namespace', width: 140 },
    {
      title: '实际副本',
      width: 110,
      align: 'center',
      render: (_, r) =>
        r.not_found ? (
          <span style={{ color: colors.textTertiary }}>未部署</span>
        ) : r.error ? (
          <Tooltip title={r.error}>
            <Tag color="error">读取失败</Tag>
          </Tooltip>
        ) : (
          <span>
            {r.ready_replicas}/{r.desired_replicas}
            <Typography.Text type="secondary" style={{ marginLeft: 4, fontSize: 12 }}>
              ready/desired
            </Typography.Text>
          </span>
        ),
    },
    {
      title: '容器资源限制',
      render: (_, r) =>
        r.containers.length === 0 ? (
          <span style={{ color: colors.textTertiary }}>-</span>
        ) : (
          <Typography.Text code style={{ fontSize: 12 }}>
            {r.containers
              .map(
                (c) =>
                  (r.containers.length > 1 ? `${c.name}: ` : '') +
                  `${c.cpu_limit || '未限制'} / ${c.memory_limit || '未限制'}`,
              )
              .join('；')}
          </Typography.Text>
        ),
    },
  ]
  return (
    <GlassCard
      title="实际运行配置"
      extra={
        <Typography.Text type="secondary">
          读取自集群 Deployment，与 GitOps 期望配置互为对照
        </Typography.Text>
      }
    >
      <Table<ApplicationRuntimeConfig>
        rowKey={(r) => `${r.environment_id}-${r.namespace}`}
        size="small"
        loading={isLoading}
        pagination={false}
        columns={columns}
        dataSource={data ?? []}
        locale={{ emptyText: '尚未部署到任何环境' }}
      />
    </GlassCard>
  )
}
