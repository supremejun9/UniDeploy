import { useQuery } from '@tanstack/react-query'
import { Alert, Radio, Skeleton, Space, Tag, Typography } from 'antd'
import { getRollbackPreview } from '../../api/deployments'
import type { RollbackMode } from '../../types/deployment'
import DiffView from '../takeover/DiffView'

interface RollbackPreviewPanelProps {
  deploymentId?: string
  mode: RollbackMode
  onModeChange: (mode: RollbackMode) => void
  gitCommitSha?: string
}

export default function RollbackPreviewPanel({
  deploymentId,
  mode,
  onModeChange,
  gitCommitSha,
}: RollbackPreviewPanelProps) {
  const previewQuery = useQuery({
    queryKey: ['deployment-rollback-preview', deploymentId, mode],
    queryFn: () => getRollbackPreview(deploymentId!, mode),
    enabled: Boolean(deploymentId),
    staleTime: 10_000,
    retry: false,
  })

  const preview = previewQuery.data
  const affectedFiles = preview?.affected_files?.length
    ? preview.affected_files
    : (preview?.changed_files ?? []).map((f) =>
        typeof f === 'string' ? f : f.action ? `${f.action}: ${f.path}` : f.path,
      )
  const warnings = preview?.warnings?.length
    ? preview.warnings
    : preview?.warning
      ? [preview.warning]
      : []

  return (
    <Space direction="vertical" size={10} style={{ width: '100%' }}>
      <div>
        <Typography.Text strong style={{ fontSize: 12.5, display: 'block', marginBottom: 6 }}>
          回滚模式
        </Typography.Text>
        <Radio.Group
          aria-label="回滚模式"
          value={mode}
          onChange={(e) => onModeChange(e.target.value as RollbackMode)}
          style={{ width: '100%' }}
        >
          <Space direction="vertical" size={6} style={{ width: '100%' }}>
            <Radio value="image_only">
              <Typography.Text strong>仅回滚镜像（推荐）</Typography.Text>
              <Typography.Text type="secondary" style={{ fontSize: 12, marginLeft: 6 }}>
                仅回退镜像 Tag，保留后续配置与扩缩容改动
              </Typography.Text>
            </Radio>
            <Radio value="full_directory">
              <Typography.Text strong>整目录配置与镜像完整还原</Typography.Text>
              <Typography.Text type="secondary" style={{ fontSize: 12, marginLeft: 6 }}>
                还原该次发布提交的完整 GitOps 配置快照
                {gitCommitSha ? (
                  <>
                    （<Typography.Text code>{gitCommitSha.slice(0, 8)}</Typography.Text>）
                  </>
                ) : null}
              </Typography.Text>
            </Radio>
          </Space>
        </Radio.Group>
      </div>

      {previewQuery.isFetching && !preview ? (
        <Skeleton active paragraph={{ rows: 3 }} title={false} />
      ) : preview ? (
        <div
          data-testid="rollback-diff-preview"
          style={{
            border: '1px solid var(--ud-border)',
            borderRadius: 8,
            padding: '10px 12px',
            background: 'var(--ud-bg-faint)',
          }}
        >
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 6, flexWrap: 'wrap', gap: 6 }}>
            <Typography.Text strong style={{ fontSize: 12.5 }}>
              渲染态 YAML 变更预览（Diff）
            </Typography.Text>
            {affectedFiles.length > 0 && (
              <Space size={[4, 4]} wrap>
                <Typography.Text type="secondary" style={{ fontSize: 11.5 }}>
                  受影响文件：
                </Typography.Text>
                {affectedFiles.map((file) => (
                  <Tag key={file} className="ud-mono" style={{ marginInlineEnd: 0, fontSize: 11 }}>
                    {file}
                  </Tag>
                ))}
              </Space>
            )}
          </div>
          {warnings.length > 0 && (
            <Alert type="warning" showIcon style={{ marginBottom: 8 }} message={warnings.join('；')} />
          )}
          {preview.rendered_diff ? (
            <DiffView diff={preview.rendered_diff} details={[]} />
          ) : (
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              回滚前后最终渲染态 YAML 无可见差异
            </Typography.Text>
          )}
        </div>
      ) : null}
    </Space>
  )
}
