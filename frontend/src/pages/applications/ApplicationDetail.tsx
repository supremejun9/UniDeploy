import { useState } from 'react'
import DeploymentTemplatePanel from './DeploymentTemplatePanel'
import { ReplicaValue, ResourceLimits } from './DeploymentConfigEditor'
import ApplicationEditor from './ApplicationEditor'
import { useParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import type { UseQueryResult } from '@tanstack/react-query'
import { ArrowLeftOutlined } from '@ant-design/icons'
import { Alert, Button, Descriptions, Space, Spin, Table, Tabs, Tag, Typography } from 'antd'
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

export default function ApplicationDetailPage() {
  const { id } = useParams<{ id: string }>()
  const [tab, setTab] = useState('info')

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
    return <Spin style={{ display: 'block', margin: '80px auto' }} />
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
      render: (s: DeploymentStatus) => <StatusTag status={s} />,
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
        {app.takeover ? (
          <>
            <Alert
              type="info"
              showIcon
              message="接管应用"
              description="已关联现有 ArgoCD 应用。可在“流水线”中关联 Jenkins Job 并构建，在“Pods”中查看运行状态；发布通过“部署模板”中的 GitOps 配置完成。"
            />
            <Descriptions bordered size="small" column={2}>
              <Descriptions.Item label="登记状态">
                {app.takeover.status === 'rolled_back' ? '接管已回滚（保留登记记录）' : '已登记'}
              </Descriptions.Item>
              <Descriptions.Item label="环境 ID">{app.takeover.environment_id}</Descriptions.Item>
              <Descriptions.Item label="命名空间">{app.takeover.namespace}</Descriptions.Item>
              <Descriptions.Item label="ArgoCD 项目">{app.takeover.project}</Descriptions.Item>
              <Descriptions.Item label="ArgoCD 应用">
                {app.takeover.argocd_application}
              </Descriptions.Item>
              <Descriptions.Item label="GitOps 仓库" span={2}>
                {app.takeover.repo_url}
              </Descriptions.Item>
              <Descriptions.Item label="分支">{app.takeover.revision}</Descriptions.Item>
              <Descriptions.Item label="Chart 路径">{app.takeover.chart_path}</Descriptions.Item>
              <Descriptions.Item label="Values 路径" span={2}>
                {app.takeover.values_path}
              </Descriptions.Item>
            </Descriptions>
          </>
        ) : null}
        <Tabs
          activeKey={tab}
          onChange={setTab}
          items={tabItems(app, tab, deploymentsQuery, deploymentColumns)}
        />
      </Space>
      </GlassCard>
    </div>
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
          {app.deployment_config_error ? (
            <Alert type="warning" showIcon message={app.deployment_config_error} />
          ) : null}
          <Descriptions bordered size="small" column={{ xs: 1, sm: 2 }}>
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
            <Descriptions.Item label="创建时间">
              {dayjs(app.created_at).format('YYYY-MM-DD HH:mm:ss')}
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
