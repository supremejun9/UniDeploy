import { CodeOutlined } from '@ant-design/icons'
import { Tag, Typography } from 'antd'
import GlassCard from '../../components/ui/GlassCard'
import { CardTitle, CodeValue, InfoRow, TextValue, TimeValue } from './fields'
import type { Application } from '../../types/application'
import { colors } from '../../theme/tokens'

// 镜像仓库类型 → 展示徽标文案
const registryLabels: Record<string, string> = {
  harbor: 'Harbor',
  dockerhub: 'Docker Hub',
  swr: 'SWR',
}

/** 左卡「构建配置」：Git 仓库 / Dockerfile / 镜像仓库 / 创建人 / 创建时间 / 最近更新；
 * 标题旁标注管理方式（接管 / 平台管理）。 */
export default function BuildConfigCard({ app }: { app: Application }) {
  const manageText = app.takeover
    ? app.takeover.status === 'rolled_back'
      ? '接管已回滚（保留登记记录）'
      : '已登记（接管）'
    : '平台管理'
  const registryLabel = registryLabels[app.registry_type] ?? app.registry_type
  const registryAddress = [app.registry_url, app.registry_project].filter(Boolean).join('/')
  // registry_url 可能已带协议（https://host 或历史脏数据 https//host 缺冒号），仅缺协议时补 https:// 前缀
  const registryHref =
    registryAddress && !/^(https?):?\/\//i.test(registryAddress)
      ? `https://${registryAddress}`
      : registryAddress || undefined

  return (
    <GlassCard
      title={<CardTitle icon={<CodeOutlined style={{ color: colors.primary }} />} text="构建配置" />}
      extra={
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          管理方式：{manageText}
        </Typography.Text>
      }
    >
      <div style={{ display: 'flex', flexDirection: 'column', gap: 2, marginTop: 4 }}>
        <InfoRow label="Git 仓库">
          <CodeValue value={app.git_repo} href={app.git_repo} />
        </InfoRow>
        <InfoRow label="Dockerfile">
          <CodeValue value={app.dockerfile_path} />
        </InfoRow>
        <InfoRow label="镜像仓库">
          {registryLabel || registryAddress ? (
            <>
              {registryLabel ? <Tag style={{ marginInlineEnd: 0 }}>{registryLabel}</Tag> : null}
              <CodeValue value={registryAddress || null} href={registryHref} />
            </>
          ) : (
            <Typography.Text type="secondary">-</Typography.Text>
          )}
        </InfoRow>
        <InfoRow label="创建人">
          <TextValue value={app.created_by} />
        </InfoRow>
        <InfoRow label="创建时间">
          <TimeValue value={app.created_at} />
        </InfoRow>
        <InfoRow label="最近更新">
          <TimeValue value={app.updated_at} />
        </InfoRow>
      </div>
    </GlassCard>
  )
}
