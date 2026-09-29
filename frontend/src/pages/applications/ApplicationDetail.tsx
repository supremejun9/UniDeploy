import { useState } from 'react'
import DeploymentTemplatePanel from './DeploymentTemplatePanel'
import { useParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { UseQueryResult } from '@tanstack/react-query'
import { ArrowLeftOutlined, EditOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Card,
  Descriptions,
  Form,
  Input,
  InputNumber,
  Modal,
  Select,
  Space,
  Spin,
  Table,
  Tabs,
  Tag,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { getApplication, updateApplication } from '../../api/applications'
import { listDeployments } from '../../api/deployments'
import { listCredentials } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import { useAuthStore } from '../../stores/authStore'
import { PERM, hasPerm } from '../../auth/permissions'
import PipelinePanel from '../../components/pipeline/PipelinePanel'
import ApplicationArtifacts from '../../components/artifact/ApplicationArtifacts'
import PodsPanel from '../../components/pod/PodsPanel'
import MemberPanel from '../../components/applications/MemberPanel'
import StatusTag from '../../components/StatusTag'
import EmptyState from '../../components/EmptyState'
import { formatDuration } from '../../utils/format'
import type { Paged } from '../../types/api'
import type { Application, DeploymentLocation, UpdateApplicationPayload } from '../../types/application'
import type { DeploymentRecord, DeploymentStatus } from '../../types/deployment'
import type { RegistryCredential } from '../../types/setting'



interface EditFormValues {
  git_repo: string
  dockerfile_path?: string
  default_replicas?: number
  cpu_limit?: string
  memory_limit?: string
  registry_type?: string
  registry_url?: string
  registry_credential_id?: string
}

export default function ApplicationDetailPage() {
  const { id } = useParams<{ id: string }>()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const [tab, setTab] = useState('info')
  const [editOpen, setEditOpen] = useState(false)
  const [editForm] = Form.useForm<EditFormValues>()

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

  const openEdit = () => {
    editForm.setFieldsValue({
      git_repo: app.git_repo,
      dockerfile_path: app.dockerfile_path,
      default_replicas: app.default_replicas,
      cpu_limit: app.cpu_limit,
      memory_limit: app.memory_limit,
      registry_type: app.registry_type || undefined,
      registry_url: app.registry_url || undefined,
      registry_credential_id: app.registry_credential_id || undefined,
    })
    setEditOpen(true)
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
      render: (tag: string) => <Typography.Text code>{tag}</Typography.Text>,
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
    <Card
      title={
        <Space>
          <Button
            type="text"
            icon={<ArrowLeftOutlined />}
            onClick={() => window.history.back()}
          />
          {app.name}
        </Space>
      }
      extra={
        !app.takeover && hasPerm(user, permissions, PERM.ApplicationsEdit) ? (
          <Button icon={<EditOutlined />} onClick={openEdit}>
            编辑应用
          </Button>
        ) : undefined
      }
    >
      <Space direction="vertical" size="middle" style={{ width: '100%' }}>
        {app.takeover ? <>
          <Alert type="info" showIcon message="接管应用" description="已关联现有 ArgoCD 应用。可在“部署模板”中编辑 values 并提交 GitLab；普通部署和构建暂未开放。" />
          <Descriptions bordered size="small" column={2}>
            <Descriptions.Item label="登记状态">{app.takeover.status === "rolled_back" ? "接管已回滚（保留登记记录）" : "已登记"}</Descriptions.Item>
            <Descriptions.Item label="环境 ID">{app.takeover.environment_id}</Descriptions.Item>
            <Descriptions.Item label="命名空间">{app.takeover.namespace}</Descriptions.Item>
            <Descriptions.Item label="ArgoCD 项目">{app.takeover.project}</Descriptions.Item>
            <Descriptions.Item label="ArgoCD 应用">{app.takeover.argocd_application}</Descriptions.Item>
            <Descriptions.Item label="GitOps 仓库" span={2}>{app.takeover.repo_url}</Descriptions.Item>
            <Descriptions.Item label="分支">{app.takeover.revision}</Descriptions.Item>
            <Descriptions.Item label="Chart 路径">{app.takeover.chart_path}</Descriptions.Item>
            <Descriptions.Item label="Values 路径" span={2}>{app.takeover.values_path}</Descriptions.Item>
          </Descriptions>
        </> : null}
        <Tabs activeKey={tab} onChange={setTab} items={tabItems(app, tab, deploymentsQuery, deploymentColumns)} />
      </Space>

      <Modal
        title="编辑应用"
        open={editOpen}
        onCancel={() => setEditOpen(false)}
        onOk={async () => {
          try {
            const values = await editForm.validateFields()
            const replicasChanged =
              values.default_replicas !== undefined && values.default_replicas !== app.default_replicas
            const payload: UpdateApplicationPayload = {
              git_repo: values.git_repo,
              dockerfile_path: values.dockerfile_path,
              default_replicas: values.default_replicas,
              cpu_limit: values.cpu_limit,
              memory_limit: values.memory_limit,
              registry_type: values.registry_type,
              registry_url: values.registry_url,
              registry_credential_id: values.registry_credential_id ?? '',
            }
            await updateApplication(app.id, payload)
            message.success('应用已更新')
            setEditOpen(false)
            await queryClient.invalidateQueries({ queryKey: ['application', id] })
            await queryClient.invalidateQueries({ queryKey: ['applications'] })
            if (replicasChanged) {
              message.info({ content: '副本数已更新，正在自动同步到所有环境...', duration: 4 })
              setTimeout(() => {
                message.success('同步完成，Pod 正在扩缩容，可切换到 Pods 标签页查看')
              }, 4000)
            }
          } catch (error) {
            if (error && typeof error === 'object' && 'errorFields' in error) return
            message.error(extractErrorMessage(error))
          }
        }}
        okText="保存"
        cancelText="取消"
        destroyOnClose
        width={560}
      >
        <EditForm form={editForm} />
      </Modal>
    </Card>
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
    if (locs.length === 0) return <span style={{ color: '#bfbfbf' }}>未部署</span>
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
        <Descriptions bordered size="small" column={{ xs: 1, sm: 2 }}>
          <Descriptions.Item label="应用名称">{app.name}</Descriptions.Item>
          <Descriptions.Item label="创建人">{app.created_by}</Descriptions.Item>
          <Descriptions.Item label="Git 仓库" span={2}>
            <Typography.Text copyable code>
              {app.git_repo || "未配置源码仓库"}
            </Typography.Text>
          </Descriptions.Item>
          <Descriptions.Item label="Dockerfile 路径">{app.takeover ? "未配置" : app.dockerfile_path}</Descriptions.Item>
          <Descriptions.Item label="默认副本数">{app.takeover ? "由 GitOps 管理" : app.default_replicas}</Descriptions.Item>
          <Descriptions.Item label="资源限制">
            <Tag color="blue">
              {app.takeover ? "由 GitOps 管理" : `${app.cpu_limit} / ${app.memory_limit}`}
            </Tag>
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
              <span style={{ color: '#bfbfbf' }}>未部署</span>
            ) : (
              <Space size={8} wrap>
                {renderLocations(app, (l) => l.environment_name, 'geekblue')}
                {renderLocations(app, (l) => l.namespace, 'purple')}
              </Space>
            )}
          </Descriptions.Item>
        </Descriptions>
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
            emptyText: (
              <EmptyState description="该应用还没有部署记录" />
            ),
          }}
        />
      ),
    },
    {
      key: 'pipeline',
      label: '流水线',
      disabled: !!app.takeover,
      children: tab === 'pipeline' ? <PipelinePanel applicationId={app.id} applicationName={app.name} /> : null,
    },
    {
      key: 'pods',
      label: 'Pods',
      disabled: !!app.takeover,
      children: tab === 'pods' ? <PodsPanel applicationId={app.id} /> : null,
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

function EditForm({ form }: { form: ReturnType<typeof Form.useForm<EditFormValues>>[0] }) {
  const registryType = Form.useWatch('registry_type', form)
  // 凭证列表仅管理员可见（接口 Admin 权限）；加载失败时下拉禁用并提示
  const credsQuery = useQuery({
    queryKey: ['credentials'],
    queryFn: listCredentials,
    retry: false,
  })
  const credentialOptions = (credsQuery.data ?? []).map((c: RegistryCredential) => ({
    value: c.id,
    label: `${c.name}（${c.username}）`,
  }))
  const credsUnavailable = credsQuery.isError

  return (
    <Form<EditFormValues> form={form} layout="vertical">
      <Form.Item
        name="git_repo"
        label="Git 仓库地址"
        rules={[{ required: true, message: 'Git 仓库地址不能为空' }]}
      >
        <Input placeholder="https://git.example.com/team/user-service.git" />
      </Form.Item>
      <Form.Item name="dockerfile_path" label="Dockerfile 路径">
        <Input placeholder="/Dockerfile" />
      </Form.Item>
      <Form.Item name="default_replicas" label="默认副本数">
        <InputNumber min={1} max={100} style={{ width: '100%' }} />
      </Form.Item>
      <Space style={{ display: 'flex' }} align="baseline">
        <Form.Item name="cpu_limit" label="CPU 限制">
          <Input placeholder="500m" style={{ width: 140 }} />
        </Form.Item>
        <Form.Item name="memory_limit" label="内存限制">
          <Input placeholder="1Gi" style={{ width: 140 }} />
        </Form.Item>
      </Space>
      <Form.Item name="registry_type" label="镜像仓库类型">
        <Select
          allowClear
          placeholder="选择镜像仓库"
          options={[
            { label: 'Harbor', value: 'harbor' },
            { label: 'Docker Hub', value: 'dockerhub' },
            { label: '华为云 SWR', value: 'huaweicloud_swr' },
          ]}
        />
      </Form.Item>
      {registryType && (
        <Form.Item
          name="registry_url"
          label="仓库地址 / 命名空间"
          rules={
            registryType === 'harbor'
              ? [{ required: true, message: 'harbor 类型必须配置 registry_url' }]
              : []
          }
          extra={
            registryType === 'huaweicloud_swr'
              ? '填写 SWR 组织名（如 team-demo）；区域/AK/SK 在「系统设置 → 华为云 SWR」配置'
              : undefined
          }
        >
          <Input placeholder={registryType === 'huaweicloud_swr' ? '组织名，如 team-demo' : 'https://harbor.example.com/team'} />
        </Form.Item>
      )}
      {registryType && (
        <Form.Item
          name="registry_credential_id"
          label="镜像凭证"
          extra={
            credsUnavailable
              ? '凭证列表需要管理员权限，或前往「系统设置 → 镜像凭证」管理'
              : '选择已配置的仓库凭证（在「系统设置 → 镜像凭证」维护）；留空使用全局仓库配置'
          }
        >
          <Select
            allowClear
            showSearch
            optionFilterProp="label"
            disabled={credsUnavailable}
            loading={credsQuery.isLoading}
            placeholder="选择凭证（可选）"
            options={credentialOptions}
            notFoundContent={credsUnavailable ? '无权限查看凭证列表' : '暂无凭证'}
          />
        </Form.Item>
      )}
    </Form>
  )
}
