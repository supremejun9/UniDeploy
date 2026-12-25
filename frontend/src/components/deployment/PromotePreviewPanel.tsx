import { useEffect } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Alert, Skeleton, Space, Tag, Typography } from 'antd'
import { getPromotePreview } from '../../api/deployments'

interface PromotePreviewPanelProps {
  deploymentId?: string
  targetEnvironmentId?: string
  onCrossRegistryDetected?: (needed: boolean) => void
}

export default function PromotePreviewPanel({
  deploymentId,
  targetEnvironmentId,
  onCrossRegistryDetected,
}: PromotePreviewPanelProps) {
  const previewQuery = useQuery({
    queryKey: ['deployment-promote-preview', deploymentId, targetEnvironmentId],
    queryFn: () => getPromotePreview(deploymentId!, targetEnvironmentId!),
    enabled: Boolean(deploymentId && targetEnvironmentId),
    staleTime: 10_000,
    retry: false,
  })

  const crossNeeded = Boolean(previewQuery.data?.cross_registry_sync_needed)
  useEffect(() => {
    onCrossRegistryDetected?.(crossNeeded)
  }, [crossNeeded, onCrossRegistryDetected])

  if (!deploymentId || !targetEnvironmentId) return null
  if (previewQuery.isFetching && !previewQuery.data) {
    return <Skeleton active paragraph={{ rows: 2 }} title={false} />
  }
  const preview = previewQuery.data
  if (!preview) return null

  const missingEnvKeys = preview.missing_env_keys ?? []
  const portDiffs = (preview.port_diffs ?? [])
    .map((item) => (typeof item === 'string' ? item : item.message || item.service_name || ''))
    .filter(Boolean)
  const probeDiffs = (preview.probe_diffs ?? [])
    .map((item) => (typeof item === 'string' ? item : item.message || item.field || ''))
    .filter(Boolean)
  const warnings = preview.warnings ?? []
  const hasConfigDiffs = missingEnvKeys.length > 0 || portDiffs.length > 0 || probeDiffs.length > 0

  if (!hasConfigDiffs && !preview.cross_registry_sync_needed && warnings.length === 0) {
    return null
  }

  return (
    <Space direction="vertical" size={10} style={{ width: '100%' }}>
      {hasConfigDiffs && (
        <Alert
          type="warning"
          showIcon
          data-testid="promote-missing-env-alert"
          message="跨环境配置差异预警"
          description={
            <Space direction="vertical" size={6} style={{ width: '100%' }}>
              {missingEnvKeys.length > 0 && (
                <div>
                  <Typography.Text style={{ fontSize: 12.5, display: 'block', marginBottom: 4 }}>
                    目标环境缺失以下新增环境变量 Key（请确认是否需先补齐配置，防上线启动失败）：
                  </Typography.Text>
                  <Space size={[4, 4]} wrap>
                    {missingEnvKeys.map((k) => (
                      <Tag key={k} color="orange" className="ud-mono" style={{ marginInlineEnd: 0 }}>
                        {k}
                      </Tag>
                    ))}
                  </Space>
                </div>
              )}
              {portDiffs.length > 0 && (
                <div>
                  <Typography.Text strong style={{ fontSize: 12 }}>
                    端口差异：
                  </Typography.Text>
                  <Typography.Text style={{ fontSize: 12 }}>
                    {portDiffs.join('；')}
                  </Typography.Text>
                </div>
              )}
              {probeDiffs.length > 0 && (
                <div>
                  <Typography.Text strong style={{ fontSize: 12 }}>
                    探针差异：
                  </Typography.Text>
                  <Typography.Text style={{ fontSize: 12 }}>
                    {probeDiffs.join('；')}
                  </Typography.Text>
                </div>
              )}
            </Space>
          }
        />
      )}

      {preview.cross_registry_sync_needed && (
        <Alert
          type="info"
          showIcon
          data-testid="promote-cross-registry-alert"
          message="跨镜像仓库自动同步（crane）"
          description={
            <>
              <div>
                跨镜像仓库
                {preview.source_registry && preview.target_registry
                  ? `（${preview.source_registry} → ${preview.target_registry}）`
                  : '（如 Harbor → 华为云 SWR）'}
                ：确认晋升后将自动通过 crane 无特权流式同步并校验 sha256 Digest。
              </div>
            </>
          }
        />
      )}

      {warnings.length > 0 && (
        <Alert
          type="warning"
          showIcon
          message={warnings.join('；')}
        />
      )}
    </Space>
  )
}
