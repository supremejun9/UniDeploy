import { Space, Tag, Tooltip, Typography } from 'antd'
import dayjs from 'dayjs'
import type { Application } from '../../types/application'

function syncedTip(app: Application): string {
  return app.deployment_config_synced_at
    ? `GitOps 配置同步于 ${dayjs(app.deployment_config_synced_at).format('YYYY-MM-DD HH:mm')}`
    : 'GitOps 配置待后台同步'
}

export function ReplicaValue({ app }: { app: Application }) {
  if (!app.deployment_config) {
    return (
      <Tooltip title={app.deployment_config_error || '部署配置尚未同步'}>
        <Typography.Text type={app.deployment_config_error ? 'danger' : 'secondary'}>
          {app.deployment_config_error ? '读取失败' : '未同步'}
        </Typography.Text>
      </Tooltip>
    )
  }
  return <Tooltip title={syncedTip(app)}>{app.deployment_config.replicas}</Tooltip>
}

export function ResourceLimits({ app }: { app: Application }) {
  const config = app.deployment_config
  if (!config)
    return (
      <Tooltip title={app.deployment_config_error || '部署配置尚未同步'}>
        <Tag color={app.deployment_config_error ? 'error' : 'default'}>
          {app.deployment_config_error ? '读取失败' : '未同步'}
        </Tag>
      </Tooltip>
    )
  return (
    <Tooltip title={syncedTip(app)}>
      <Space direction="vertical" size={2}>
        {config.containers.map((c) => (
          <Tag key={c.name} color="blue" style={{ marginInlineEnd: 0 }}>
            {config.containers.length > 1 ? `${c.name}: ` : ''}
            {c.cpu_limit || '未限制'} / {c.memory_limit || '未限制'}
          </Tag>
        ))}
      </Space>
    </Tooltip>
  )
}
