import { useEffect, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import {
  BulbOutlined,
  CheckCircleOutlined,
  ExclamationCircleOutlined,
  ReloadOutlined,
  SyncOutlined,
} from '@ant-design/icons'
import { Alert, Button, Collapse, Space, Tag, Tooltip, Typography, message } from 'antd'
import dayjs from 'dayjs'
import { extractErrorMessage } from '../../api/client'
import { getDeploymentDiagnosis } from '../../api/deployments'
import { fontMono, ui } from '../../theme/tokens'
import type { DeploymentDiagnosis, DeploymentRecord } from '../../types/deployment'

const DIAGNOSIS_CATEGORY_META: Record<string, { label: string; color: string }> = {
  oom: { label: 'OOM 内存溢出', color: 'red' },
  crash: { label: '进程崩溃', color: 'volcano' },
  image_pull: { label: '镜像拉取失败', color: 'magenta' },
  scheduling: { label: '节点调度失败', color: 'orange' },
  probe: { label: '就绪探针失败', color: 'gold' },
  timeout: { label: '超时', color: 'purple' },
  unknown: { label: '未知异常', color: 'default' },
}

function getDiagnosisCategoryMeta(category?: string): { label: string; color: string } {
  if (!category) return DIAGNOSIS_CATEGORY_META.unknown
  return DIAGNOSIS_CATEGORY_META[category] ?? { label: category, color: 'default' }
}

interface PostWatchStatusTagProps {
  status?: DeploymentRecord['post_watch_status']
  until?: string | null
  message?: string
  compact?: boolean
}

export function PostWatchStatusTag({
  status,
  until,
  message: watchMessage,
  compact = false,
}: PostWatchStatusTagProps) {
  if (!status) return null
  const style = compact
    ? { marginInlineEnd: 0, fontSize: 11, lineHeight: '18px', paddingInline: 5 }
    : { marginInlineEnd: 0 }

  if (status === 'watching') {
    const tip = until
      ? `上线后 5 分钟稳定观察中，预计观察至 ${dayjs(until).format('HH:mm:ss')}`
      : '上线后 5 分钟稳定观察中'
    return (
      <Tooltip title={tip}>
        <Tag color="processing" icon={<SyncOutlined spin />} style={style} data-testid="post-watch-badge">
          观察中
        </Tag>
      </Tooltip>
    )
  }

  if (status === 'healthy') {
    return (
      <Tooltip title="上线后 5 分钟持续健康无重启与异常告警">
        <Tag color="success" icon={<CheckCircleOutlined />} style={style} data-testid="post-watch-badge">
          5 分钟稳定
        </Tag>
      </Tooltip>
    )
  }

  if (status === 'alerted') {
    return (
      <Tooltip title={watchMessage || '上线后 5 分钟观察期内检测到异常告警'}>
        <Tag color="error" icon={<ExclamationCircleOutlined />} style={style} data-testid="post-watch-badge">
          观察期异常告警
        </Tag>
      </Tooltip>
    )
  }

  return null
}

interface DeploymentDiagnosisAlertProps {
  deploymentId: string
  diagnosis?: DeploymentDiagnosis | null
  onDiagnosed?: (diagnosis: DeploymentDiagnosis) => void
  style?: React.CSSProperties
}

export default function DeploymentDiagnosisAlert({
  deploymentId,
  diagnosis: initialDiagnosis,
  onDiagnosed,
  style,
}: DeploymentDiagnosisAlertProps) {
  const [fetchedDiagnosis, setFetchedDiagnosis] = useState<DeploymentDiagnosis | null>(null)
  useEffect(() => {
    setFetchedDiagnosis(null)
  }, [deploymentId])
  const activeDiagnosis = fetchedDiagnosis ?? initialDiagnosis ?? null

  const refreshMutation = useMutation({
    mutationFn: () => getDeploymentDiagnosis(deploymentId),
    onSuccess: (res) => {
      setFetchedDiagnosis(res)
      onDiagnosed?.(res)
      message.success('已完成根因诊断分析')
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  if (!activeDiagnosis) {
    return (
      <Alert
        type="warning"
        showIcon
        icon={<BulbOutlined />}
        data-testid="deployment-diagnosis-empty"
        style={style}
        message="一句话根因诊断"
        description="尚未生成结构化根因诊断，可点击右侧按钮实时分析本次失败的 Pod 状态、事件与容器日志。"
        action={
          <Button
            size="small"
            icon={<ReloadOutlined />}
            loading={refreshMutation.isPending}
            onClick={() => refreshMutation.mutate()}
          >
            刷新根因诊断
          </Button>
        }
      />
    )
  }

  const meta = getDiagnosisCategoryMeta(activeDiagnosis.category)

  return (
    <Alert
      type="error"
      showIcon
      icon={<BulbOutlined />}
      data-testid="deployment-diagnosis-alert"
      style={style}
      message={
        <Space wrap size={8}>
          <span>一句话根因诊断</span>
          <Tag color={meta.color} style={{ marginInlineEnd: 0 }} data-testid="diagnosis-category-tag">
            {meta.label}
          </Tag>
          {activeDiagnosis.diagnosed_at && (
            <Typography.Text type="secondary" style={{ fontSize: 12, fontWeight: 400 }}>
              {dayjs(activeDiagnosis.diagnosed_at).format('MM-DD HH:mm:ss')}
            </Typography.Text>
          )}
        </Space>
      }
      action={
        <Button
          size="small"
          icon={<ReloadOutlined />}
          loading={refreshMutation.isPending}
          onClick={() => refreshMutation.mutate()}
        >
          重新诊断
        </Button>
      }
      description={
        <Space direction="vertical" size={8} style={{ width: '100%' }}>
          <Typography.Text strong style={{ fontSize: 13.5 }}>
            {activeDiagnosis.summary}
          </Typography.Text>
          {activeDiagnosis.suggestion && (
            <Typography.Text type="secondary">
              排查建议：{activeDiagnosis.suggestion}
            </Typography.Text>
          )}
          {activeDiagnosis.evidence && (
            <Collapse
              size="small"
              ghost
              items={[
                {
                  key: 'evidence',
                  label: (
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      查看诊断依据（原始证据）
                    </Typography.Text>
                  ),
                  children: (
                    <pre
                      style={{
                        margin: 0,
                        padding: 10,
                        borderRadius: 6,
                        background: ui.faintBg,
                        border: ui.border,
                        fontFamily: fontMono,
                        fontSize: 12,
                        maxHeight: 220,
                        overflow: 'auto',
                        whiteSpace: 'pre-wrap',
                        wordBreak: 'break-word',
                      }}
                    >
                      {activeDiagnosis.evidence}
                    </pre>
                  ),
                },
              ]}
            />
          )}
        </Space>
      }
    />
  )
}
