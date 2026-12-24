import './takeover.css'
import { useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { ArrowLeftOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Empty,
  Space,
  Spin,
  Tabs,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import { executeTakeover, previewTakeover } from '../../api/takeover'
import { extractErrorMessage } from '../../api/client'
import DiffView from '../../components/takeover/DiffView'
import YamlBlock from '../../components/takeover/YamlBlock'
import GlassCard from '../../components/ui/GlassCard'
import PageHeader from '../../components/ui/PageHeader'
import { ui } from '../../theme/tokens'
import type { TakeoverPreviewItem } from '../../types/takeover'
import TakeoverExecuteModal, { type ExecuteFormValues } from './TakeoverExecuteModal'

/** 一致性 Tag：一致/轻微差异/重大差异/未验证 */
function ConsistencyTag({ item }: { item: TakeoverPreviewItem }) {
  if (item.render_consistent === true) {
    return <Tag color="success">渲染一致</Tag>
  }
  if (item.render_consistent === null) {
    return <Tag>未验证</Tag>
  }
  if (item.severity === 'major') {
    return <Tag color="error">有重大差异</Tag>
  }
  return <Tag color="warning">有轻微差异</Tag>
}

const PREVIEW_EXECUTE_DESCRIPTION =
  '有重大差异（major）的应用会被后端自动跳过；轻微差异与渲染一致的应用将写入模板仓并创建 ArgoCD Application；创建后等待手动同步。'

export default function TakeoverPreviewPage() {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const envId = searchParams.get('env_id') ?? ''
  const apps = useMemo(
    () => (searchParams.get('apps') ?? '').split(',').filter(Boolean),
    [searchParams],
  )
  const [executeTarget, setExecuteTarget] = useState<string[]>()

  const { data, isLoading, error } = useQuery({
    queryKey: ['takeover-preview', envId, apps.join(',')],
    queryFn: () => previewTakeover(envId, apps),
    enabled: !!envId && apps.length > 0,
  })

  const executeMutation = useMutation({
    mutationFn: ({ names, opts }: { names: string[]; opts: ExecuteFormValues }) =>
      executeTakeover(envId, names, {
        auto_sync: false,
        create_mr: false,
        commit_message: '',
        overwrite: opts.overwrite,
      }),
    onSuccess: (result) => {
      message.success(`接管任务已创建（共 ${result.total} 个应用）`)
      navigate(`/takeover/tasks/${result.task_id}`)
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const previews = useMemo(() => data?.previews ?? [], [data])
  const isMajorDiff = (item: TakeoverPreviewItem) =>
    item.render_consistent === false && item.severity === 'major'
  const eligiblePreviews = useMemo(
    () => previews.filter((p) => !isMajorDiff(p)),
    [previews],
  )
  const majorCount = previews.length - eligiblePreviews.length
  const consistentCount = useMemo(
    () => previews.filter((p) => p.render_consistent === true).length,
    [previews],
  )
  const minorCount = useMemo(
    () => previews.filter((p) => p.render_consistent === false && p.severity !== 'major').length,
    [previews],
  )

  const openExecute = (names: string[]) => {
    if (names.length === 0) return
    executeMutation.reset()
    setExecuteTarget(names)
  }

  const appTabs = (item: TakeoverPreviewItem) => [
    { key: 'values', label: 'values.yaml', children: <YamlBlock value={item.values_yaml} /> },
    { key: 'chart', label: 'Chart.yaml', children: <YamlBlock value={item.chart_yaml} maxHeight={260} /> },
    { key: 'meta', label: 'meta.yaml', children: <YamlBlock value={item.meta_yaml} maxHeight={260} /> },
  ]

  if (!envId || apps.length === 0) {
    return (
      <div
        style={{
          minHeight: '60vh',
          display: 'flex',
          flexDirection: 'column',
          alignItems: 'center',
          justifyContent: 'center',
          gap: 16,
        }}
      >
        <Typography.Title level={4} style={{ margin: 0 }}>
          反推结果预览
        </Typography.Title>
        <Empty description="缺少扫描参数：请从接管页选择 Deployment 后再进入预览">
          <Button type="primary" onClick={() => navigate('/takeover')}>
            返回接管页
          </Button>
        </Empty>
      </div>
    )
  }

  return (
    <Space direction="vertical" size={14} style={{ width: '100%' }}>
      <PageHeader
        title="反推结果预览"
        subtitle="核对通用 Chart 反推配置与线上集群渲染差异，重大差异自动拦截"
        extra={
          <Space>
            <Button icon={<ArrowLeftOutlined />} onClick={() => navigate('/takeover')}>
              取消
            </Button>
            <Button
              type="primary"
              disabled={eligiblePreviews.length === 0}
              onClick={() => openExecute(eligiblePreviews.map((p) => `${p.namespace}/${p.app}`))}
            >
              全部接管（{eligiblePreviews.length}）
            </Button>
          </Space>
        }
      />

      {previews.length > 0 && (
        <div className="ud-statline">
          <div className="ud-statline-cell">
            <span className="ud-statline-label">预览应用总数</span>
            <span className="ud-statline-val">{previews.length}</span>
          </div>
          <div className="ud-statline-cell">
            <span className="ud-statline-label">一致无差异</span>
            <span className="ud-statline-val" style={{ color: ui.successText }}>
              {consistentCount}
            </span>
          </div>
          <div className="ud-statline-cell">
            <span className="ud-statline-label">轻微差异项</span>
            <span
              className="ud-statline-val"
              style={{ color: minorCount > 0 ? ui.warningText : undefined }}
            >
              {minorCount}
            </span>
          </div>
          <div className="ud-statline-cell">
            <span className="ud-statline-label">重大差异已拦截</span>
            <span
              className="ud-statline-val"
              style={{ color: majorCount > 0 ? ui.errorText : undefined }}
            >
              {majorCount}
            </span>
          </div>
        </div>
      )}

      {error ? (
        <Alert
          type="error"
          showIcon
          message="预览失败"
          description={extractErrorMessage(error)}
          action={
            <Button size="small" onClick={() => navigate('/takeover')}>
              返回接管页
            </Button>
          }
        />
      ) : null}

      {majorCount > 0 ? (
        <Alert
          type="warning"
          showIcon
          message={`共 ${majorCount} 个应用存在重大渲染差异（major），已禁用接管并从「全部接管」中剔除`}
          description="重大差异表示通用模板渲染结果与线上集群配置存在关键偏差，直接接管可能导致工作负载行为异常。请展开下方差异详情核对，在通用模板中补充映射或调整集群配置后重新扫描预览。"
        />
      ) : null}

      {isLoading ? (
        <GlassCard>
          <div style={{ textAlign: 'center', padding: 32 }}>
            <Spin tip="正在反推并渲染验证，可能需要数十秒…" size="large">
              <div style={{ minHeight: 60 }} />
            </Spin>
          </div>
        </GlassCard>
      ) : null}

      {previews.map((item) => (
        <GlassCard key={`${item.namespace}/${item.app}`} className="ud-takeover-preview-card">
          <div className="ud-takeover-preview-header">
            <Space wrap>
              <Typography.Text strong style={{ fontSize: 15 }}>
                {item.app}
              </Typography.Text>
              <Typography.Text type="secondary" style={{ fontSize: 13 }}>
                {item.namespace}
              </Typography.Text>
              <Tag color="blue">{item.template || '未匹配模板'}</Tag>
              {item.template ? (
                <Tag>置信度 {Math.round(item.confidence * 100)}%</Tag>
              ) : null}
              <ConsistencyTag item={item} />
            </Space>
            <Space>
              {isMajorDiff(item) ? (
                <Tooltip title="存在重大渲染差异（major），已禁止直接接管；请先核对下方差异，调整模板或集群配置后重新预览">
                  <span>
                    <Button size="small" disabled>
                      接管
                    </Button>
                  </span>
                </Tooltip>
              ) : (
                <Button
                  size="small"
                  type="primary"
                  onClick={() => openExecute([`${item.namespace}/${item.app}`])}
                >
                  接管
                </Button>
              )}
            </Space>
          </div>

          <Tabs items={appTabs(item)} size="small" />

          {item.render_consistent === false ? (
            <div className="ud-takeover-preview-diff">
              <div className="ud-takeover-preview-diff-title">
                {item.severity === 'major' ? (
                  <Typography.Text type="danger">渲染差异（重大）</Typography.Text>
                ) : (
                  <Typography.Text type="warning">渲染差异（轻微）</Typography.Text>
                )}
              </div>
              {isMajorDiff(item) ? (
                <Alert
                  type="error"
                  showIcon
                  style={{ marginBottom: 12 }}
                  message="存在重大渲染差异，已拦截接管"
                  description="请核对下方字段差异：若属于业务必需字段，请在「系统设置 → 模板管理」或对应通用 Chart 中补充参数映射，或先收敛集群 Deployment 配置后重新预览。"
                />
              ) : null}
              <DiffView diff={item.diff} details={item.diff_details} />
            </div>
          ) : null}
        </GlassCard>
      ))}

      <TakeoverExecuteModal
        targetNames={executeTarget}
        loading={executeMutation.isPending}
        isError={executeMutation.isError}
        error={executeMutation.error}
        description={PREVIEW_EXECUTE_DESCRIPTION}
        onConfirm={(opts) => executeMutation.mutate({ names: executeTarget!, opts })}
        onCancel={() => setExecuteTarget(undefined)}
      />
    </Space>
  )
}
