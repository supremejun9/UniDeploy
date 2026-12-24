import { useEffect, useMemo } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { SaveOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Divider,
  Form,
  Input,
  Radio,
  Select,
  Skeleton,
  Space,
  Typography,
  message,
} from 'antd'
import {
  getApplicationPipeline,
  listPipelineNodes,
  savePipelineNodes,
  upsertApplicationPipeline,
} from '../../api/pipelines'
import { listDeployHostOptions } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import { PERM, hasPerm } from '../../auth/permissions'
import DisabledWithReason from '../../components/DisabledWithReason'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'
import { fontMono } from '../../theme/tokens'
import type { PipelineNodeDef } from '../../types/pipeline'

interface HostDeployConfigPanelProps {
  app: Application
  environmentId?: string
  environmentName?: string
  onDirtyChange?: (dirty: boolean) => void
  onOpenPipeline?: () => void
}

interface HostDeployFormValues {
  host_ids: string[]
  transport: 'direct' | 'job'
  deploy_mode: 'docker_run' | 'docker_compose'
  image: string
  container_name: string
  ports?: string
  restart_policy?: string
  network?: string
  volumes?: string
  env_vars?: string
  project_name?: string
  service_name?: string
  compose_source?: 'inline' | 'remote_path'
  compose_content?: string
  compose_path?: string
}

function strOf(cfg: Record<string, unknown> | undefined, key: string): string {
  const v = cfg?.[key]
  return typeof v === 'string' ? v : ''
}

function strListOf(cfg: Record<string, unknown> | undefined, key: string): string[] {
  const v = cfg?.[key]
  if (Array.isArray(v)) {
    return v.filter((x): x is string => typeof x === 'string' && x.trim().length > 0)
  }
  return []
}

export default function HostDeployConfigPanel({
  app,
  environmentId,
  environmentName,
  onDirtyChange,
  onOpenPipeline,
}: HostDeployConfigPanelProps) {
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canEdit =
    hasPerm(user, permissions, PERM.ApplicationsEdit) ||
    hasPerm(user, permissions, PERM.PipelinesConfigure)
  const [form] = Form.useForm<HostDeployFormValues>()
  const deployMode = Form.useWatch('deploy_mode', form) ?? 'docker_run'
  const composeSource = Form.useWatch('compose_source', form) ?? 'inline'

  const pipelineQuery = useQuery({
    queryKey: ['pipeline', app.id, environmentId ?? ''],
    queryFn: () => getApplicationPipeline(app.id, environmentId),
    enabled: !!environmentId,
    retry: false,
  })

  const nodesQuery = useQuery({
    queryKey: ['pipeline-nodes', pipelineQuery.data?.id ?? ''],
    queryFn: () => listPipelineNodes(pipelineQuery.data!.id),
    enabled: !!pipelineQuery.data?.id,
  })

  const hostsQuery = useQuery({
    queryKey: ['deploy-host-options', environmentId ?? ''],
    queryFn: () => listDeployHostOptions(environmentId),
    enabled: !!environmentId,
    staleTime: 30_000,
  })

  const sshNode = useMemo<PipelineNodeDef | undefined>(
    () => (nodesQuery.data ?? []).find((n) => n.node_type === 'ssh_deploy'),
    [nodesQuery.data],
  )

  useEffect(() => {
    const cfg = sshNode?.config
    form.setFieldsValue({
      host_ids: strListOf(cfg, 'host_ids'),
      transport: (strOf(cfg, 'transport') as 'direct' | 'job') || 'direct',
      deploy_mode: (strOf(cfg, 'deploy_mode') as 'docker_run' | 'docker_compose') || 'docker_run',
      image: strOf(cfg, 'image') || '${IMAGE_REF}',
      container_name: strOf(cfg, 'container_name') || app.name,
      ports: strOf(cfg, 'ports') || '8080:8080',
      restart_policy: strOf(cfg, 'restart_policy') || 'unless-stopped',
      network: strOf(cfg, 'network'),
      volumes: strOf(cfg, 'volumes'),
      env_vars: strOf(cfg, 'env_vars'),
      project_name: strOf(cfg, 'project_name') || app.name,
      service_name: strOf(cfg, 'service_name'),
      compose_source: (strOf(cfg, 'compose_source') as 'inline' | 'remote_path') || 'inline',
      compose_content: strOf(cfg, 'compose_content'),
      compose_path: strOf(cfg, 'compose_path'),
    })
    onDirtyChange?.(false)
  }, [sshNode, app.name, form, onDirtyChange])

  // 切换环境或卸载面板时清理父级未保存标记
  useEffect(() => () => onDirtyChange?.(false), [onDirtyChange])

  const saveMutation = useMutation({
    mutationFn: async (values: HostDeployFormValues) => {
      let pipelineId = pipelineQuery.data?.id
      if (!pipelineId) {
        const created = await upsertApplicationPipeline(app.id, {
          environment_id: environmentId,
          provider: 'dag',
          jenkins_job_name: '',
        })
        pipelineId = created.id
      }
      const existingNodes = nodesQuery.data ?? []
      const nextConfig: Record<string, unknown> = {
        ...(sshNode?.config ?? {}),
        host_ids: values.host_ids ?? [],
        transport: values.transport || 'direct',
        deploy_mode: values.deploy_mode || 'docker_run',
        image: values.image?.trim() || '${IMAGE_REF}',
        container_name: values.container_name?.trim() || app.name,
        ports: values.ports?.trim() ?? '',
        restart_policy: values.restart_policy || '',
        network: values.network?.trim() ?? '',
        volumes: values.volumes ?? '',
        env_vars: values.env_vars ?? '',
        project_name: values.project_name?.trim() ?? '',
        service_name: values.service_name?.trim() ?? '',
        compose_source: values.compose_source || 'inline',
        compose_content: values.compose_content ?? '',
        compose_path: values.compose_path?.trim() ?? '',
      }

      const shouldSeedFullChain =
        !sshNode &&
        existingNodes.length === 0 &&
        String(nextConfig.image ?? '').includes('${IMAGE_REF}')

      const payloadNodes = sshNode
        ? existingNodes.map((n) => ({
            node_name: n.node_name,
            node_type: n.node_type,
            config: n.id === sshNode.id ? nextConfig : n.config,
            depends_on: n.depends_on ?? [],
            timeout_seconds: n.timeout_seconds ?? null,
            position_x: n.position_x ?? null,
            position_y: n.position_y ?? null,
          }))
        : shouldSeedFullChain
          ? [
              {
                node_name: 'clone-1',
                node_type: 'git_clone' as const,
                config: { git_ref: '', depth: '1' },
                depends_on: [] as string[],
                timeout_seconds: null,
                position_x: 60,
                position_y: 140,
              },
              {
                node_name: 'buildkit-1',
                node_type: 'buildkit' as const,
                config: { source: 'upstream', image_tag: '' },
                depends_on: ['clone-1'],
                timeout_seconds: null,
                position_x: 320,
                position_y: 140,
              },
              {
                node_name: 'ssh-deploy-1',
                node_type: 'ssh_deploy' as const,
                config: nextConfig,
                depends_on: ['buildkit-1'],
                timeout_seconds: null,
                position_x: 580,
                position_y: 140,
              },
            ]
          : [
              ...existingNodes.map((n) => ({
                node_name: n.node_name,
                node_type: n.node_type,
                config: n.config,
                depends_on: n.depends_on ?? [],
                timeout_seconds: n.timeout_seconds ?? null,
                position_x: n.position_x ?? null,
                position_y: n.position_y ?? null,
              })),
              {
                node_name: 'ssh-deploy-1',
                node_type: 'ssh_deploy' as const,
                config: nextConfig,
                depends_on: existingNodes.length > 0 ? [existingNodes[existingNodes.length - 1].node_name] : [],
                timeout_seconds: null,
                position_x: 120 + existingNodes.length * 260,
                position_y: 140,
              },
            ]

      return savePipelineNodes(pipelineId, { nodes: payloadNodes })
    },
    onSuccess: () => {
      message.success('主机部署配置已保存并同步至流水线')
      onDirtyChange?.(false)
      void queryClient.invalidateQueries({ queryKey: ['pipeline', app.id] })
      void queryClient.invalidateQueries({ queryKey: ['pipeline-nodes'] })
      void queryClient.invalidateQueries({ queryKey: ['host-docker-containers', app.id] })
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  if (pipelineQuery.isLoading || nodesQuery.isLoading) {
    return <Skeleton active paragraph={{ rows: 6 }} />
  }

  const hostOptions = (hostsQuery.data ?? []).map((h) => ({
    value: h.id,
    label: `${h.name} (${h.username}@${h.host}:${h.port})`,
  }))

  return (
    <div style={{ maxWidth: 820 }}>
      <Alert
        type="info"
        showIcon
        style={{ marginBottom: 16 }}
        message={`Docker 主机部署配置（环境：${environmentName ?? '-'}）`}
        description="在此直接维护该环境的容器发布参数（目标主机、端口映射、环境变量、卷挂载或 Compose 编排）；保存后自动同步至本环境流水线的 SSH 主机部署节点，无需每次进入画布修改。"
        action={
          onOpenPipeline ? (
            <Button size="small" onClick={onOpenPipeline}>
              打开流水线
            </Button>
          ) : null
        }
      />

      <Form
        form={form}
        layout="vertical"
        disabled={!canEdit}
        onValuesChange={() => {
          if (canEdit) onDirtyChange?.(true)
        }}
        onFinish={(values) => {
          if (canEdit) saveMutation.mutate(values)
        }}
      >
        <Divider plain orientation="left" orientationMargin={0}>
          目标主机与执行通道
        </Divider>
        <Form.Item
          name="host_ids"
          label="目标部署主机"
          rules={[{ required: true, message: '请至少选择一台目标部署主机' }]}
          extra="仅展示当前环境允许标签范围内的主机（环境管理 → 主机资源池维护）"
        >
          <Select
            mode="multiple"
            showSearch
            optionFilterProp="label"
            loading={hostsQuery.isLoading}
            placeholder="选择一台或多台目标宿主机（多机按串行滚动部署）"
            options={hostOptions}
          />
        </Form.Item>
        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(240px, 1fr))', gap: 16 }}>
          <Form.Item name="transport" label="执行通道">
            <Radio.Group
              optionType="button"
              options={[
                { value: 'direct', label: '后端 SSH 直连（推荐）' },
                { value: 'job', label: '集群 Job 跳板' },
              ]}
            />
          </Form.Item>
          <Form.Item name="deploy_mode" label="部署方式">
            <Radio.Group
              optionType="button"
              options={[
                { value: 'docker_run', label: '单容器（docker run）' },
                { value: 'docker_compose', label: 'Compose 编排' },
              ]}
            />
          </Form.Item>
        </div>

        <Divider plain orientation="left" orientationMargin={0}>
          容器运行参数
        </Divider>
        <Form.Item
          name="image"
          label="发布镜像"
          rules={deployMode === 'docker_run' ? [{ required: true, message: '请输入镜像地址或 ${IMAGE_REF}' }] : []}
          extra="配合上游 BuildKit 构建节点时保持 ${IMAGE_REF}；若直接部署现成镜像可填具体地址（如 nginx:1.27-alpine）"
        >
          <Input placeholder="${IMAGE_REF} 或 harbor.example.com/team/app:v1" />
        </Form.Item>

        {deployMode === 'docker_run' ? (
          <>
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(240px, 1fr))', gap: 16 }}>
              <Form.Item
                name="container_name"
                label="容器名称"
                rules={[{ required: true, message: '请输入容器名称' }]}
              >
                <Input placeholder={app.name} />
              </Form.Item>
              <Form.Item name="ports" label="端口映射（空格分隔多条）">
                <Input placeholder="8080:8080 8443:8443（后台服务可留空）" />
              </Form.Item>
            </div>
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(240px, 1fr))', gap: 16 }}>
              <Form.Item name="restart_policy" label="重启策略">
                <Select
                  allowClear
                  options={[
                    { value: 'unless-stopped', label: 'unless-stopped（推荐）' },
                    { value: 'always', label: 'always' },
                    { value: 'on-failure', label: 'on-failure' },
                    { value: 'no', label: 'no' },
                  ]}
                />
              </Form.Item>
              <Form.Item name="network" label="Docker 网络（可选）">
                <Input placeholder="例如：app-net" />
              </Form.Item>
            </div>
            <Form.Item name="volumes" label="卷挂载（每行一条 /宿主路径:/容器路径[:ro]）">
              <Input.TextArea rows={2} placeholder={'/data/logs:/app/logs\n/etc/localtime:/etc/localtime:ro'} />
            </Form.Item>
          </>
        ) : (
          <>
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(240px, 1fr))', gap: 16 }}>
              <Form.Item
                name="project_name"
                label="Compose 项目名"
                rules={[{ required: true, message: '请输入 Compose 项目名' }]}
              >
                <Input placeholder={app.name} />
              </Form.Item>
              <Form.Item name="service_name" label="仅更新指定服务（可选）">
                <Input placeholder="留空更新全部服务" />
              </Form.Item>
            </div>
            <Form.Item name="compose_source" label="Compose 文件来源">
              <Radio.Group
                options={[
                  { value: 'inline', label: '在线编辑 docker-compose.yml' },
                  { value: 'remote_path', label: '使用目标机已有路径' },
                ]}
              />
            </Form.Item>
            {composeSource === 'remote_path' ? (
              <Form.Item
                name="compose_path"
                label="目标机 Compose 绝对路径"
                rules={[{ required: true, message: '请输入绝对路径' }]}
              >
                <Input placeholder="/opt/apps/demo/docker-compose.yml" />
              </Form.Item>
            ) : (
              <Form.Item
                name="compose_content"
                label="docker-compose.yml 内容"
                rules={[{ required: true, message: '请输入 Compose YAML 内容' }]}
              >
                <Input.TextArea
                  rows={6}
                  style={{ fontFamily: fontMono }}
                  placeholder={'services:\n  app:\n    image: ${IMAGE_REF}\n    restart: unless-stopped\n    ports:\n      - "8080:8080"'}
                />
              </Form.Item>
            )}
          </>
        )}

        <Form.Item name="env_vars" label="环境变量（每行一条 KEY=VALUE，支持 ${VAR} 变量）">
          <Input.TextArea rows={3} placeholder={'SPRING_PROFILES_ACTIVE=prod\nTZ=Asia/Shanghai'} />
        </Form.Item>

        <Space wrap>
          {canEdit ? (
            <Button type="primary" htmlType="submit" icon={<SaveOutlined />} loading={saveMutation.isPending}>
              保存部署配置
            </Button>
          ) : (
            <DisabledWithReason reason="需要 applications:edit 或 pipelines:configure 权限">
              <Button type="primary" icon={<SaveOutlined />} disabled>
                保存部署配置
              </Button>
            </DisabledWithReason>
          )}
          {!sshNode && canEdit && (
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              当前流水线尚无 ssh_deploy 节点，保存时将自动追加
            </Typography.Text>
          )}
        </Space>
      </Form>
    </div>
  )
}
