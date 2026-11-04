import type { ReactNode } from 'react'
import DeploymentTemplatePanel from './DeploymentTemplatePanel'
import { ReplicaValue, ResourceLimits } from './DeploymentConfigEditor'
import ApplicationEditor from './ApplicationEditor'
import RuntimeConfigCard from './RuntimeConfigCard'
import { useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import type { UseQueryResult } from '@tanstack/react-query'
import { ArrowLeftOutlined } from '@ant-design/icons'
import { Alert, Button, Descriptions, Space, Table, Tabs, Tag, Typography, Skeleton } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { getApplication } from '../../api/applications'
import { listDeployments } from '../../api/deployments'
import PipelinePanel from '../../components/pipeline/PipelinePanel'
import ApplicationArtifacts from '../../components/artifact/ApplicationArtifacts'
import PodsPanel from '../../components/pod/PodsPanel'
import MemberPanel from '../../components/applications/MemberPanel'
import StatusTag from '../../components/StatusTag'
import EmptyState from '../../components/EmptyState'
import GlassCard from '../../components/ui/GlassCard'
import PageHeader from '../../components/ui/PageHeader'
import { colors } from '../../theme/tokens'
import { formatDuration } from '../../utils/format'
import type { Paged } from '../../types/api'
import type { Application, DeploymentLocation } from '../../types/application'
import type { DeploymentRecord, DeploymentStatus } from '../../types/deployment'
import { queuePositionText } from '../../types/deployment'

export default function ApplicationDetailPage() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  // tab 进 URL（spec 4.4）：默认 tab 不占参数，URL 保持干净
  const [searchParams, setSearchParams] = useSearchParams()
  // 非法 ?tab= 值兜底回默认页，避免 Tabs 无选中项主区空白
  const VALID_TABS = ['info', 'template', 'deployments', 'pipeline', 'pods', 'artifacts', 'members']
  const rawTab = searchParams.get('tab') ?? 'info'
  const tab = VALID_TABS.includes(rawTab) ? rawTab : 'info'

  const appQuery = useQuery({
    queryKey: ['application', id],
    queryFn: () => getApplication(id!),
    enabled: !!id,
  })
  const app = appQuery.data

  const deploymentsQuery = useQuery({
    queryKey: ['application-detail-deployments', id],
    queryFn: () => listDeployments({ application_id: id, page: 1, page_size: 20 }),
    enabled: !!id && tab === 'deployments',
    refetchInterval: (query) => {
      const items = query.state.data?.items ?? []
      const hasActive = items.some((r) => r.status === 'pending' || r.status === 'running')
      return hasActive ? 3000 : false
    },
  })

  if (appQuery.isLoading) {
    return <Skeleton active paragraph={{ rows: 8 }} title />
  }
  if (appQuery.isError) {
    // 错误态（spec 4.4）：可重试可返回，替代裸文案
    return (
      <Alert
        type="error"
        showIcon
        message="应用详情加载失败"
        description="网络异常或服务暂不可用，请稍后重试。"
        action={
          <Space>
            <Button size="small" danger onClick={() => void appQuery.refetch()}>
              重试
            </Button>
            <Button size="small" onClick={() => navigate(-1)}>
              返回
            </Button>
          </Space>
        }
      />
    )
  }
  if (!app) {
    return <Typography.Text type="danger">应用不存在或已删除</Typography.Text>
  }

  const deploymentColumns: ColumnsType<DeploymentRecord> = [
    {
      title: '部署时间',
      dataIndex: 'created_at',
      width: 165,
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm:ss'),
    },
    {
      title: '环境',
      dataIndex: ['environment', 'name'],
      width: 100,
      render: (_, r) => r.environment?.name ?? r.environment_id,
    },
    {
      title: '镜像 Tag',
      dataIndex: 'image_tag',
      width: 130,
      render: (tag: string) => (
        <Typography.Text code className="ud-mono">
          {tag}
        </Typography.Text>
      ),
    },
    { title: '操作人', dataIndex: 'operator', width: 110 },
    {
      title: '状态',
      dataIndex: 'status',
      width: 100,
      render: (s: DeploymentStatus, record) => (
        <StatusTag status={s} text={queuePositionText(record)} />
      ),
    },
    {
      title: '耗时',
      dataIndex: 'duration_seconds',
      width: 90,
      render: (v: number | null) => formatDuration(v),
    },
  ]

  return (
    <div>
      <PageHeader
        title={app.name}
        subtitle="应用详情：配置、模板、发布与运行状态"
        extra={
          <Button icon={<ArrowLeftOutlined />} onClick={() => window.history.back()}>
            返回
          </Button>
        }
      />
      <GlassCard>
        <Space direction="vertical" size="middle" style={{ width: '100%' }}>
        <GitOpsBindingSection app={app} />
        <Tabs
          activeKey={tab}
          onChange={(k) => setSearchParams(k === 'info' ? {} : { tab: k })}
          items={tabItems(app, tab, deploymentsQuery, deploymentColumns)}
        />
      </Space>
      </GlassCard>
    </div>
  )
}

// GitOps 绑定信息：接管应用与平台新建应用统一展示（管理体验无差别）。
// 平台应用取 gitops 绑定，ArgoCD 项目按环境名派生（与后端部署模板一致）、
// ArgoCD 应用按「应用名-环境名」派生（部署时后端同规则创建）
function GitOpsBindingSection({ app }: { app: Application }) {
  const binding = app.takeover ?? app.gitops
  if (!binding) return null
  const envName = (id?: string) =>
    app.deployment_locations?.find((l) => l.environment_id === id)?.environment_name ?? id
  const boundEnv = envName(binding.environment_id) ?? ''
  const argoProject = app.takeover ? app.takeover.project : boundEnv
  const argoApp = app.takeover ? app.takeover.argocd_application : `${app.name}-${boundEnv}`
  const items: Array<[label: string, content: ReactNode, span?: number]> = [
    [
      '管理方式',
      app.takeover ? (
        app.takeover.status === 'rolled_back' ? (
          '接管已回滚（保留登记记录）'
        ) : (
          '已登记（接管）'
        )
      ) : (
        '平台管理'
      ),
    ],
    ['环境', boundEnv],
    ['命名空间', binding.namespace || '-'],
    ['ArgoCD 项目', argoProject],
    ['ArgoCD 应用', argoApp],
    ['分支', binding.revision],
    ['GitOps 仓库', binding.repo_url, 2],
    ['Chart 路径', binding.chart_path],
    ['Values 路径', binding.values_path],
  ]
  return (
    <Descriptions bordered size="small" column={2}>
      {items.map(([label, content, span]) => (
        <Descriptions.Item key={label} label={label} span={span}>
          {content}
        </Descriptions.Item>
      ))}
    </Descriptions>
  )
}

function tabItems(
  app: Application,
  tab: string,
  deploymentsQuery: UseQueryResult<Paged<DeploymentRecord>>,
  deploymentColumns: ColumnsType<DeploymentRecord>,
) {
  // 位置渲染与列表页同款：多部署位置去重后逐个 Tag 展示;未部署过显示灰色占位
  const renderLocations = (
    record: Application,
    pick: (l: DeploymentLocation) => string,
    tagColor: string,
  ) => {
    const locs = record.deployment_locations ?? []
    if (locs.length === 0) return <span style={{ color: colors.textTertiary }}>未部署</span>
    const values = [...new Set(locs.map(pick).filter(Boolean))]
    return (
      <Space size={4} wrap>
        {values.map((v) => (
          <Tag key={v} color={tagColor} style={{ marginInlineEnd: 0 }}>
            {v}
          </Tag>
        ))}
      </Space>
    )
  }
  return [
    {
      key: 'info',
      label: '基本信息',
      children: (
        <Space direction="vertical" size="middle" style={{ width: '100%' }}>
          <ApplicationEditor app={app} />
          <RuntimeConfigCard appId={app.id} />
          {app.deployment_config_error ? (
            <Alert type="warning" showIcon message={app.deployment_config_error} />
          ) : null}
            {/* 固定两列：antd 响应式 column 对象在桌面断点回退默认 3 列，span=2 的长内容会被压缩错位 */}
            <Descriptions bordered size="small" column={2}>
            <Descriptions.Item label="应用名称">{app.name}</Descriptions.Item>
            <Descriptions.Item label="创建人">{app.created_by}</Descriptions.Item>
            <Descriptions.Item label="Git 仓库" span={2}>
              <Typography.Text copyable code>
                {app.git_repo || '未配置源码仓库'}
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label="Dockerfile 路径">
              {app.takeover ? '未配置' : app.dockerfile_path}
            </Descriptions.Item>
            <Descriptions.Item label="默认副本数">
              <ReplicaValue app={app} />
            </Descriptions.Item>
            <Descriptions.Item label="资源限制">
              <ResourceLimits app={app} />
            </Descriptions.Item>
            <Descriptions.Item label="镜像仓库">
              {app.registry_type ? (
                <Space>
                  <Tag color="geekblue">{app.registry_type}</Tag>
                  <Typography.Text code>{app.registry_url || '-'}</Typography.Text>
                </Space>
              ) : (
                <Tag>未配置</Tag>
              )}
            </Descriptions.Item>
            {/* span=2 项前须为偶数累计位（column=2），否则被 antd 压缩并告警；创建时间置于末尾落单半行 */}
            <Descriptions.Item label="部署位置" span={2}>
              {(app.deployment_locations?.length ?? 0) === 0 ? (
                <span style={{ color: colors.textTertiary }}>未部署</span>
              ) : (
                <Space size={8} wrap>
                  {renderLocations(app, (l) => l.environment_name, 'geekblue')}
                  {renderLocations(app, (l) => l.namespace, 'purple')}
                </Space>
              )}
            </Descriptions.Item>
            <Descriptions.Item label="创建时间">
              {dayjs(app.created_at).format('YYYY-MM-DD HH:mm:ss')}
            </Descriptions.Item>
          </Descriptions>
        </Space>
      ),
    },
    {
      key: 'template',
      label: '部署模板',
      children: <DeploymentTemplatePanel key={app.id} app={app} />,
    },
    {
      key: 'deployments',
      label: '部署历史',
      children: (
        <Table<DeploymentRecord>
          rowKey="id"
          size="middle"
          columns={deploymentColumns}
          dataSource={deploymentsQuery.data?.items ?? []}
          loading={deploymentsQuery.isFetching && !deploymentsQuery.data}
          pagination={{ pageSize: 20, hideOnSinglePage: true, showTotal: (t) => `共 ${t} 条` }}
          locale={{
            emptyText: <EmptyState description="该应用还没有部署记录" />,
          }}
        />
      ),
    },
    {
      key: 'pipeline',
      label: '流水线',
      children:
        tab === 'pipeline' ? (
          <PipelinePanel key={app.id} applicationId={app.id} applicationName={app.name} />
        ) : null,
    },
    {
      key: 'pods',
      label: 'Pods',
      children:
        tab === 'pods' ? (
          <PodsPanel
            key={app.id}
            applicationId={app.id}
            environmentId={app.takeover?.environment_id}
          />
        ) : null,
    },
    {
      key: 'artifacts',
      label: '制品',
      children: tab === 'artifacts' ? <ApplicationArtifacts applicationId={app.id} /> : null,
    },
    {
      key: 'members',
      label: '成员管理',
      children: tab === 'members' ? <MemberPanel applicationId={app.id} /> : null,
    },
  ]
}
