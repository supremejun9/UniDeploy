import { useMemo } from 'react'
import { ArrowRightOutlined, HistoryOutlined, SettingOutlined } from '@ant-design/icons'
import { Button, Space, Table, Tag, Tooltip, Typography } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import GlassCard from '../../components/ui/GlassCard'
import RelativeTime from '../../components/ui/RelativeTime'
import type {
  Application,
  ApplicationRuntimeConfig,
  DeploymentConfig,
  ManifestSummary,
} from '../../types/application'
import type { DeploymentRecord } from '../../types/deployment'
import type { PodSummary } from '../../types/pod'
import { ui } from '../../theme/tokens'

interface ExpectedVsActualCardProps {
  app: Application
  rows: ApplicationRuntimeConfig[]
  latestDeployment?: DeploymentRecord | null
  pods?: PodSummary[]
  /** 本环境 GitOps 期望配置（template-values 按 environment_id 读取）；缺失时回退应用级快照 */
  expectedConfig?: DeploymentConfig | null
  manifestSummary?: ManifestSummary | null
  /** 本环境 Git Kustomize 清单中的期望镜像 Tag */
  expectedImageTag?: string
  /** 本环境配置读取失败：期望列不得回退应用级快照比对，改标「读取失败」 */
  expectedValuesError?: boolean
  /** 本环境配置仍在拉取中：暂展示加载态，避免拿应用级 default_replicas 误标「不一致」 */
  expectedValuesLoading?: boolean
  /** 缺失原因属业务性（未绑定配置）：顶部提示用中性文案而非警示色 */
  expectedValuesUnbound?: boolean
  loading: boolean
  /** 集群运行态最近刷新时间（runtimeQuery.dataUpdatedAt） */
  updatedAt: number
  onOpenRuntimeConfig?: () => void
  onOpenDeployments?: () => void
}

type RowStatus = '一致' | '不一致' | '未就绪' | '拉取失败' | '读取失败' | '未部署' | '已休眠' | '未知'

interface CompareRow {
  key: string
  item: string
  expected: string
  actual: string
  status: RowStatus
  bad: boolean
  actualError?: boolean
}

const IMAGE_PULL_REASONS = ['ImagePullBackOff', 'ErrImagePull']

function limitPair(limit?: string | null, request?: string | null): string {
  return `${request || '—'} / ${limit || '未限制'}`
}

// 实际镜像（完整 registry/tag）是否与期望 tag 匹配：取路径尾段比较 `:tag`
function imageMatches(expectedTag: string, actualImage?: string | null): boolean {
  if (!actualImage) return false
  const tail = actualImage.split('/').pop() ?? ''
  if (!expectedTag.includes(':')) {
    return tail === expectedTag || tail.endsWith(`:${expectedTag}`)
  }
  return tail === expectedTag
}

/**
 * 「期望配置 vs 集群实际」通栏对比表：
 * 期望取 GitOps 渲染快照（deployment_config / 最近部署记录），实际取集群 Deployment 只读读取；
 * 异常行浅红底，状态列语义着色，卡片右上角标注数据来源与刷新时间。
 */
export default function ExpectedVsActualCard({
  app,
  rows,
  latestDeployment,
  pods,
  expectedConfig,
  manifestSummary,
  expectedImageTag,
  expectedValuesError,
  expectedValuesLoading,
  expectedValuesUnbound,
  loading,
  updatedAt,
  onOpenRuntimeConfig,
  onOpenDeployments,
}: ExpectedVsActualCardProps) {
  const dataSource = useMemo<CompareRow[]>(() => {
    const fallbackDeployTag =
      latestDeployment &&
      latestDeployment.status !== 'failed' &&
      latestDeployment.status !== 'rejected'
        ? latestDeployment.image_tag
        : undefined
    const expectedTag = expectedImageTag || fallbackDeployTag
    const multi = rows.length > 1
    const hpaManaged = Boolean(manifestSummary?.hpa_managed || expectedConfig?.hpa_managed)
    // 期望副本/资源取本环境 GitOps 清单（manifest_summary / deployment_config）
    const expectedReplicas =
      manifestSummary?.replicas ??
      expectedConfig?.replicas ??
      app.deployment_config?.replicas ??
      app.default_replicas
    const summaryContainer =
      manifestSummary?.containers?.find((c) => c.is_target) ?? manifestSummary?.containers?.[0]
    const expectedContainer =
      summaryContainer ??
      expectedConfig?.containers?.[0] ??
      app.deployment_config?.containers?.[0]
    const targetName = manifestSummary?.target_container || expectedContainer?.name
    // values 读取失败时期望列不可用：展示读取失败占位而非比对回退快照，
    // 避免把其他环境的配置当成期望值误标「不一致」；
    // 未绑定模板/values 未生成属业务性缺失，用中性「未初始化」而非警示「读取失败」
    const expectedLost = expectedValuesError === true || expectedValuesLoading === true
    const expectedLostText = expectedValuesLoading
      ? '读取中…'
      : expectedValuesUnbound
        ? '未初始化'
        : '读取失败'

    return rows.flatMap((r) => {
      const rowPrefix = `${r.environment_id}-${r.namespace}`
      const envSuffix = multi ? `（${r.environment_name}）` : ''
      const envPods = pods?.filter((p) => p.environment === r.environment_name) ?? []
      const actualPodContainers = envPods[0]?.containers ?? []
      const actualPodContainer =
        (targetName ? actualPodContainers.find((c) => c.name === targetName) : undefined) ??
        actualPodContainers[0]
      const actualImage = actualPodContainer?.image
      const actualContainer =
        (targetName ? r.containers?.find((c) => c.name === targetName) : undefined) ??
        r.containers?.[0]

      const rowsOut: CompareRow[] = []

      if (r.not_found) {
        rowsOut.push(
          {
            key: `${rowPrefix}-replicas`,
            item: `副本数${envSuffix}`,
            expected: expectedLost ? expectedLostText : String(expectedReplicas),
            actual: '未部署',
            status: expectedLost ? '未知' : '未部署',
            bad: false,
          },
          {
            key: `${rowPrefix}-image`,
            item: `镜像${envSuffix}`,
            expected: expectedTag ?? '-',
            actual: '-',
            status: '未部署',
            bad: false,
          },
          {
            key: `${rowPrefix}-cpu`,
            item: `CPU（requests / limits）${envSuffix}`,
            expected: limitPair(expectedContainer?.cpu_limit, expectedContainer?.cpu_request),
            actual: '-',
            status: '未部署',
            bad: false,
          },
          {
            key: `${rowPrefix}-memory`,
            item: `内存（requests / limits）${envSuffix}`,
            expected: limitPair(expectedContainer?.memory_limit, expectedContainer?.memory_request),
            actual: '-',
            status: '未部署',
            bad: false,
          },
        )
        return rowsOut
      }

      if (r.error) {
        const readFailed: CompareRow = {
          key: `${rowPrefix}-read`,
          item: `集群读取${envSuffix}`,
          expected: '-',
          actual: r.error,
          status: '读取失败',
          bad: true,
          actualError: true,
        }
        rowsOut.push(readFailed)
        return rowsOut
      }

      const isHibernated = r.desired_replicas === 0 && r.ready_replicas === 0 && !actualImage
      const imagePullFailed = envPods.some((p) => p.reason && IMAGE_PULL_REASONS.includes(p.reason))
      const imageStatus: RowStatus = imagePullFailed
        ? '拉取失败'
        : isHibernated
          ? '已休眠'
          : expectedTag
            ? imageMatches(expectedTag, actualImage)
              ? '一致'
              : '不一致'
            : '未知'

      // 副本数与 GitOps 期望比对：ready<desired 只说明未就绪，集群被手动扩缩
      // （desired≠期望）时必须标「不一致」，不能因集群内部自洽而显示一致
      const replicasRow: CompareRow = expectedLost
        ? {
            key: `${rowPrefix}-replicas`,
            item: `副本数${envSuffix}`,
            expected: expectedLostText,
            actual: `${r.ready_replicas} ready`,
            status: '未知',
            bad: false,
          }
        : hpaManaged
          ? {
              key: `${rowPrefix}-replicas`,
              item: `副本数${envSuffix}`,
              expected: 'HPA 动态托管',
              actual: `${r.ready_replicas} ready`,
              status: r.ready_replicas < r.desired_replicas ? '未就绪' : '一致',
              bad: r.ready_replicas < r.desired_replicas,
            }
          : {
              key: `${rowPrefix}-replicas`,
              item: `副本数${envSuffix}`,
              expected: String(expectedReplicas),
              actual: `${r.ready_replicas} ready`,
              status:
                expectedReplicas == null
                  ? '未知'
                  : r.ready_replicas < r.desired_replicas
                    ? '未就绪'
                    : r.desired_replicas !== expectedReplicas
                      ? '不一致'
                      : '一致',
              bad:
                expectedReplicas != null &&
                (r.ready_replicas < r.desired_replicas || r.desired_replicas !== expectedReplicas),
            }
      rowsOut.push(replicasRow)
      rowsOut.push({
        key: `${rowPrefix}-image`,
        item: `镜像${envSuffix}`,
        expected: expectedTag ?? '-',
        actual: isHibernated ? '已休眠（0 实例）' : (actualImage ?? '-'),
        status: imageStatus,
        bad: imageStatus === '不一致' || imageStatus === '拉取失败',
      })
      rowsOut.push({
        key: `${rowPrefix}-cpu`,
        item: `CPU（requests / limits）${envSuffix}`,
        expected: expectedLost
          ? expectedLostText
          : limitPair(expectedContainer?.cpu_limit, expectedContainer?.cpu_request),
        actual: limitPair(actualContainer?.cpu_limit, actualContainer?.cpu_request),
        status:
          expectedLost || !expectedContainer?.cpu_limit || !actualContainer?.cpu_limit
            ? '未知'
            : expectedContainer.cpu_limit === actualContainer.cpu_limit &&
                (!expectedContainer.cpu_request ||
                  expectedContainer.cpu_request === actualContainer.cpu_request)
              ? '一致'
              : '不一致',
        bad:
          !expectedLost &&
          !!expectedContainer?.cpu_limit &&
          !!actualContainer?.cpu_limit &&
          (expectedContainer.cpu_limit !== actualContainer.cpu_limit ||
            (!!expectedContainer.cpu_request &&
              expectedContainer.cpu_request !== actualContainer.cpu_request)),
      })
      rowsOut.push({
        key: `${rowPrefix}-memory`,
        item: `内存（requests / limits）${envSuffix}`,
        expected: expectedLost
          ? expectedLostText
          : limitPair(expectedContainer?.memory_limit, expectedContainer?.memory_request),
        actual: limitPair(actualContainer?.memory_limit, actualContainer?.memory_request),
        status:
          expectedLost || !expectedContainer?.memory_limit || !actualContainer?.memory_limit
            ? '未知'
            : expectedContainer.memory_limit === actualContainer.memory_limit &&
                (!expectedContainer.memory_request ||
                  expectedContainer.memory_request === actualContainer.memory_request)
              ? '一致'
              : '不一致',
        bad:
          !expectedLost &&
          !!expectedContainer?.memory_limit &&
          !!actualContainer?.memory_limit &&
          (expectedContainer.memory_limit !== actualContainer.memory_limit ||
            (!!expectedContainer.memory_request &&
              expectedContainer.memory_request !== actualContainer.memory_request)),
      })
      return rowsOut
    })
  }, [
    app,
    rows,
    latestDeployment,
    pods,
    expectedConfig,
    manifestSummary,
    expectedImageTag,
    expectedValuesError,
    expectedValuesLoading,
    expectedValuesUnbound,
  ])

  const columns: ColumnsType<CompareRow> = [
    { title: '项目', dataIndex: 'item', width: 164 },
    {
      title: 'GitOps 期望',
      dataIndex: 'expected',
      render: (v: string) => (
        <Tooltip title={v} placement="topLeft">
          <span
            className="ud-mono"
            style={{
              fontSize: 12.5,
              display: 'block',
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            }}
          >
            {v}
          </span>
        </Tooltip>
      ),
    },
    {
      title: '集群实际',
      dataIndex: 'actual',
      render: (v: string, row) => (
        <Tooltip title={row.actualError ? undefined : v} placement="topLeft">
          <span
            className="ud-mono"
            style={{
              fontSize: 12.5,
              display: 'block',
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
              color: row.bad ? ui.dangerText : undefined,
              fontWeight: row.bad ? 600 : undefined,
            }}
          >
            {row.actualError ? (
              <Tooltip title={v}>
                <span>读取失败</span>
              </Tooltip>
            ) : (
              v
            )}
          </span>
        </Tooltip>
      ),
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 92,
      render: (v: RowStatus, row) => (
        <span
          style={{
            fontSize: 12.5,
            whiteSpace: 'nowrap',
            color: row.bad ? ui.dangerText : v === '一致' ? ui.successText : ui.textTertiary,
            fontWeight: row.bad ? 600 : undefined,
          }}
        >
          ● {v}
        </span>
      ),
    },
  ]

  const hpaManaged = Boolean(manifestSummary?.hpa_managed || expectedConfig?.hpa_managed)
  const envCount = expectedConfig?.envs?.length ?? 0
  const probe = expectedConfig?.readiness_probe
  const probeLabel = probe?.enabled
    ? probe.type === 'tcp'
      ? `TCP :${probe.port || '-'}`
      : `HTTP :${probe.port || '-'}${probe.path || ''}`
    : null
  const serviceCount = manifestSummary?.services?.length ?? 0
  const ingressCount = manifestSummary?.ingresses?.length ?? 0

  const latestStatusMeta = (() => {
    if (!latestDeployment) return null
    switch (latestDeployment.status) {
      case 'success':
        return { text: '成功', color: ui.successText }
      case 'failed':
      case 'rejected':
        return {
          text: latestDeployment.status === 'rejected' ? '已拒绝' : '失败',
          color: ui.dangerText,
        }
      case 'pending_approval':
        return { text: '待审批', color: ui.warningText }
      default:
        return { text: '发布中', color: ui.runningText }
    }
  })()

  return (
    <GlassCard
      title={<span style={{ fontWeight: 600 }}>期望配置 vs 集群实际</span>}
      extra={
        <Space size={8}>
          {updatedAt ? (
            <Typography.Text type="secondary" style={{ fontSize: 12, whiteSpace: 'nowrap' }}>
              <RelativeTime value={new Date(updatedAt).toISOString()} suffix=" 刷新" />
            </Typography.Text>
          ) : null}
          {onOpenRuntimeConfig && (
            <Button size="small" type="link" icon={<SettingOutlined />} style={{ padding: 0 }} onClick={onOpenRuntimeConfig}>
              运行配置
            </Button>
          )}
        </Space>
      }
      styles={{ body: { paddingTop: 0, paddingBottom: 0 } }}
    >
      <div
        style={{
          padding: '8px 0',
          fontSize: 12,
          color: ui.textTertiary,
          borderBottom: '1px solid var(--ud-border-soft, var(--ud-border))',
        }}
      >
        期望来自 GitOps · 实际读取自 Deployment
        {expectedValuesError ? (
          expectedValuesUnbound ? (
            <span> · 该环境未初始化 GitOps，期望列不可用</span>
          ) : (
            <span style={{ color: ui.warningText }}> · GitOps 期望读取失败，无法比对</span>
          )
        ) : null}
      </div>
      <Table<CompareRow>
        size="small"
        // 固定布局：镜像等长串不能撑开列宽（auto 布局下 nowrap 内容会把卡片推出视口），
        // 「集群实际」单元格的 ellipsis+Tooltip 依赖列宽被约束后才生效
        tableLayout="fixed"
        loading={loading && dataSource.length === 0 && !expectedValuesError}
        rowKey="key"
        columns={columns}
        dataSource={dataSource}
        pagination={false}
        rowClassName={(row) => (row.bad ? 'ud-row-bad' : '')}
      />
      <div
        style={{
          padding: '12px 0 14px',
          borderTop: '1px solid var(--ud-border-soft, var(--ud-border))',
          display: 'flex',
          flexDirection: 'column',
          gap: 8,
        }}
      >
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            flexWrap: 'wrap',
            gap: 8,
            fontSize: 12,
          }}
        >
          <Space size={6} wrap align="center">
            <HistoryOutlined style={{ color: ui.textTertiary }} />
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              最近发布：
            </Typography.Text>
            {latestDeployment && latestStatusMeta ? (
              <>
                <span style={{ color: latestStatusMeta.color, fontWeight: 500 }}>
                  ● {latestStatusMeta.text}
                </span>
                {latestDeployment.image_tag &&
                latestDeployment.status !== 'failed' &&
                latestDeployment.status !== 'rejected' ? (
                  <Typography.Text className="ud-mono" style={{ fontSize: 12 }}>
                    版本 {latestDeployment.image_tag}
                  </Typography.Text>
                ) : null}
                {latestDeployment.operator ? (
                  <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                    {latestDeployment.operator}
                  </Typography.Text>
                ) : null}
                <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                  <RelativeTime value={latestDeployment.created_at} />
                </Typography.Text>
              </>
            ) : (
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                暂无平台发布记录（存量已纳管）
              </Typography.Text>
            )}
          </Space>
          {onOpenDeployments ? (
            <Button
              size="small"
              type="link"
              style={{ padding: 0, fontSize: 12 }}
              onClick={onOpenDeployments}
            >
              全部记录 <ArrowRightOutlined />
            </Button>
          ) : null}
        </div>
        <Space size={6} wrap>
          <Tag style={{ marginInlineEnd: 0, fontSize: 12 }}>
            {hpaManaged ? 'HPA 动态托管' : '固定副本模式'}
          </Tag>
          {expectedConfig ? (
            <Tag style={{ marginInlineEnd: 0, fontSize: 12 }}>环境变量 {envCount} 项</Tag>
          ) : null}
          {probeLabel ? (
            <Tag color="green" style={{ marginInlineEnd: 0, fontSize: 12 }}>
              就绪探针 {probeLabel}
            </Tag>
          ) : expectedConfig ? (
            <Tag style={{ marginInlineEnd: 0, fontSize: 12 }}>就绪探针 未配置</Tag>
          ) : null}
          {serviceCount > 0 ? (
            <Tag style={{ marginInlineEnd: 0, fontSize: 12 }}>Service {serviceCount}</Tag>
          ) : null}
          {ingressCount > 0 ? (
            <Tag style={{ marginInlineEnd: 0, fontSize: 12 }}>Ingress {ingressCount}</Tag>
          ) : null}
        </Space>
      </div>
    </GlassCard>
  )
}
