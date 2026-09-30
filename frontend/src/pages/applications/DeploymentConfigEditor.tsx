import { Space, Tag, Tooltip, Typography } from 'antd'
import type { Application } from '../../types/application'

export function ReplicaValue({ app }: { app: Application }) {
  return app.deployment_config ? (
    app.deployment_config.replicas
  ) : (
    <Tooltip title={app.deployment_config_error || '请重新加载部署配置'}>
      <Typography.Text type="danger">读取失败</Typography.Text>
    </Tooltip>
  )
}

export function ResourceLimits({ app }: { app: Application }) {
  const config = app.deployment_config
  if (!config)
    return (
      <Tooltip title={app.deployment_config_error || '请重新加载部署配置'}>
        <Tag color="error">读取失败</Tag>
      </Tooltip>
    )
  return (
    <Space direction="vertical" size={2}>
      {config.containers.map((c) => (
        <Tag key={c.name} color="blue">
          {config.containers.length > 1 ? `${c.name}: ` : ''}
          {c.cpu_limit || '未限制'} / {c.memory_limit || '未限制'}
        </Tag>
      ))}
    </Space>
  )
}
