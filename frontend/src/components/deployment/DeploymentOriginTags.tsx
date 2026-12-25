import { BranchesOutlined, PauseCircleOutlined } from '@ant-design/icons'
import { Tag } from 'antd'
import type { DeploymentRecord } from '../../types/deployment'

interface DeploymentOriginTagsProps {
  record: Pick<DeploymentRecord, 'trigger_source' | 'change_type'>
  compact?: boolean
}

export default function DeploymentOriginTags({ record, compact = false }: DeploymentOriginTagsProps) {
  const isExternalGit = record.trigger_source === 'external_git'
  const isScale = record.change_type === 'scale'
  if (!isExternalGit && !isScale) return null

  const style = compact
    ? { marginInlineEnd: 0, fontSize: 11, lineHeight: '18px', paddingInline: 5 }
    : { marginInlineEnd: 0 }

  return (
    <>
      {isExternalGit && (
        <Tag color="purple" icon={<BranchesOutlined />} style={style} data-testid="external-git-tag">
          外部 Git 变更
        </Tag>
      )}
      {isScale && (
        <Tag color="cyan" icon={<PauseCircleOutlined />} style={style} data-testid="scale-change-tag">
          休眠/扩缩容
        </Tag>
      )}
    </>
  )
}
