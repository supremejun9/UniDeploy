import { useEffect, useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { BranchesOutlined, CloudServerOutlined, RocketOutlined, SettingOutlined, TagOutlined } from '@ant-design/icons'
import { Alert, Button, Form, Input, Modal, Skeleton, Space, Tag, Typography, message } from 'antd'
import dayjs from 'dayjs'
import {
  getApplicationPipeline,
  listPipelineNodes,
  savePipelineNodes,
  triggerPipelineBuild,
  upsertApplicationPipeline,
} from '../../api/pipelines'
import { listDeployHostOptions } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import type { Application } from '../../types/application'
import type { Environment } from '../../types/environment'

interface HostDeployModalProps {
  open: boolean
  app: Application
  env?: Environment
  onClose: () => void
  onOpenDeployConfig: () => void
  onOpenPipeline: () => void
}

interface DeployFormValues {
  git_ref?: string
  image_tag?: string
}

function defaultImageTag(): string {
  return `v${dayjs().format('YYYYMMDD-HHmm')}`
}

function extractHostIDs(cfg?: Record<string, unknown>): string[] {
  if (!cfg) return []
  const raw = cfg.host_ids
  if (Array.isArray(raw)) return raw.filter((v): v is string => typeof v === 'string' && v.trim() !== '')
  if (typeof raw === 'string' && raw.trim()) {
    return raw.split(',').map((s) => s.trim()).filter(Boolean)
  }
  return []
}

export default function HostDeployModal({
  open,
  app,
  env,
  onClose,
  onOpenDeployConfig,
  onOpenPipeline,
}: HostDeployModalProps) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [form] = Form.useForm<DeployFormValues>()

  const pipelineQuery = useQuery({
    queryKey: ['pipeline', app.id, env?.id ?? ''],
    queryFn: () => getApplicationPipeline(app.id, env?.id),
    enabled: open && !!env?.id,
    retry: false,
  })

  const nodesQuery = useQuery({
    queryKey: ['pipeline-nodes', pipelineQuery.data?.id ?? ''],
    queryFn: () => listPipelineNodes(pipelineQuery.data!.id),
    enabled: open && !!pipelineQuery.data?.id,
    retry: false,
  })

  const hostsQuery = useQuery({
    queryKey: ['deploy-host-options', env?.id ?? ''],
    queryFn: () => listDeployHostOptions(env?.id),
    enabled: open && !!env?.id,
    retry: false,
  })

  const nodes = useMemo(() => nodesQuery.data ?? [], [nodesQuery.data])
  const sshNode = useMemo(() => nodes.find((n) => n.node_type === 'ssh_deploy'), [nodes])
  const hasBuildNode = useMemo(
    () => nodes.some((n) => n.node_type === 'buildkit' || n.node_type === 'git_clone'),
    [nodes],
  )
  const effectiveImage =
    typeof sshNode?.config?.image === 'string' && sshNode.config.image.trim()
      ? sshNode.config.image.trim()
      : '${IMAGE_REF}'

  const targetHosts = useMemo(() => {
    const all = hostsQuery.data ?? []
    const pinned = extractHostIDs(sshNode?.config)
    if (pinned.length === 0) return all
    const map = new Map(all.map((h) => [h.id, h]))
    const matched = pinned.map((id) => map.get(id)).filter((h): h is NonNullable<typeof h> => !!h)
    return matched.length > 0 ? matched : all
  }, [hostsQuery.data, sshNode])

  useEffect(() => {
    if (open) {
      form.setFieldsValue({
        git_ref: '',
        image_tag: defaultImageTag(),
      })
    }
  }, [open, form])

  const deployMutation = useMutation({
    mutationFn: async (values: DeployFormValues) => {
      let pipelineId = pipelineQuery.data?.id
      if (!pipelineId) {
        const created = await upsertApplicationPipeline(app.id, {
          environment_id: env?.id,
          provider: 'dag',
          jenkins_job_name: '',
        })
        pipelineId = created.id
      }
      // 兜底：若尚无任何节点，自动生成标准 3 节点流水线（git_clone → buildkit → ssh_deploy）
      if (nodes.length === 0) {
        const defaultHostIds = (hostsQuery.data ?? []).map((h) => h.id)
        await savePipelineNodes(pipelineId, {
          nodes: [
            {
              node_name: 'clone-1',
              node_type: 'git_clone',
              config: { git_ref: '', depth: '1' },
              depends_on: [],
              position_x: 60,
              position_y: 140,
            },
            {
              node_name: 'buildkit-1',
              node_type: 'buildkit',
              config: { source: 'upstream', image_tag: '' },
              depends_on: ['clone-1'],
              position_x: 320,
              position_y: 140,
            },
            {
              node_name: 'ssh-deploy-1',
              node_type: 'ssh_deploy',
              config: {
                host_ids: defaultHostIds,
                transport: 'direct',
                deploy_mode: 'docker_run',
                image: '${IMAGE_REF}',
                container_name: app.name,
                ports: '8080:8080',
                restart_policy: 'unless-stopped',
              },
              depends_on: ['buildkit-1'],
              position_x: 580,
              position_y: 140,
            },
          ],
        })
      }
      const params: Record<string, string> = {}
      if (values.git_ref?.trim()) params.GIT_REF = values.git_ref.trim()
      if (values.image_tag?.trim()) params.TAG = values.image_tag.trim()
      return triggerPipelineBuild(pipelineId, Object.keys(params).length > 0 ? params : undefined)
    },
    onSuccess: (run) => {
      message.success('已触发部署流水线，正在跳转至实时日志')
      void queryClient.invalidateQueries({ queryKey: ['host-deployments-history', app.id] })
      void queryClient.invalidateQueries({ queryKey: ['host-env-runs', app.id] })
      onClose()
      navigate(`/pipelines/dag-runs/${run.id}`)
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const loading = pipelineQuery.isLoading || nodesQuery.isLoading || hostsQuery.isLoading
  const showBuildInputs = nodes.length === 0 || hasBuildNode

  return (
    <Modal
      open={open}
      title={
        <Space>
          <RocketOutlined style={{ color: 'var(--ud-primary)' }} />
          <span>发起 Docker 主机部署{env ? `（${env.name}）` : ''}</span>
        </Space>
      }
      onCancel={() => {
        if (!deployMutation.isPending) onClose()
      }}
      okText={showBuildInputs ? '开始编译并部署' : '立即部署到主机'}
      cancelText="取消"
      confirmLoading={deployMutation.isPending}
      okButtonProps={{
        disabled: loading || targetHosts.length === 0,
      }}
      onOk={() => {
        void form
          .validateFields()
          .then((vals) => deployMutation.mutate(vals))
          .catch(() => undefined)
      }}
      width={560}
      destroyOnHidden
    >
      {loading ? (
        <Skeleton active paragraph={{ rows: 4 }} />
      ) : (
        <Space direction="vertical" size={14} style={{ width: '100%' }}>
          {targetHosts.length === 0 && (
            <Alert
              type="warning"
              showIcon
              message="当前主机环境暂无可用的部署服务器"
              description="请先在「系统设置 → 部署资源 → 部署主机」登记目标主机并匹配该环境标签。"
            />
          )}

          <div
            style={{
              background: 'var(--ud-bg-subtle, #f8fafc)',
              border: '1px solid var(--ud-border, #e5e7eb)',
              borderRadius: 10,
              padding: '12px 14px',
            }}
          >
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 8 }}>
              <Typography.Text strong style={{ fontSize: 13 }}>
                <CloudServerOutlined style={{ marginRight: 6 }} />
                本次部署目标
              </Typography.Text>
              <Space size={4}>
                <Button
                  size="small"
                  type="link"
                  icon={<SettingOutlined />}
                  onClick={() => {
                    onClose()
                    onOpenDeployConfig()
                  }}
                >
                  修改部署配置
                </Button>
                <Button
                  size="small"
                  type="link"
                  onClick={() => {
                    onClose()
                    onOpenPipeline()
                  }}
                >
                  高级编排
                </Button>
              </Space>
            </div>
            <Space wrap size={[6, 6]} style={{ marginBottom: 8 }}>
              {targetHosts.map((h) => (
                <Tag key={h.id} color="blue">
                  {h.name} ({h.host}:{h.port})
                </Tag>
              ))}
            </Space>
            <div style={{ fontSize: 12, color: 'var(--ud-text-secondary)' }}>
              执行步骤：
              <Typography.Text code style={{ fontSize: 12 }}>
                {nodes.length > 0
                  ? nodes.map((n) => n.node_name).join(' → ')
                  : 'git_clone → buildkit → ssh_deploy'}
              </Typography.Text>
              {' · '}
              部署镜像：<Typography.Text code style={{ fontSize: 12 }}>{effectiveImage}</Typography.Text>
            </div>
          </div>

          <Form form={form} layout="vertical">
            {showBuildInputs && (
              <>
                <Form.Item
                  name="git_ref"
                  label="Git 分支 / Tag / Commit（可选）"
                  extra="留空则默认拉取仓库主分支最新代码"
                >
                  <Input prefix={<BranchesOutlined />} placeholder="如 main / master / release/v1.0" />
                </Form.Item>
                <Form.Item
                  name="image_tag"
                  label="本次构建镜像 Tag"
                  rules={[{ required: true, message: '请填写镜像 Tag' }]}
                  extra="BuildKit 编译完成后将以此 Tag 推送镜像，并自动传入目标主机部署"
                >
                  <Input prefix={<TagOutlined />} placeholder="如 v20261221-1540" />
                </Form.Item>
              </>
            )}
            {!showBuildInputs && (
              <Alert
                type="info"
                showIcon
                message="当前流水线为直接镜像部署模式"
                description={`将直接 SSH 到目标主机拉取镜像 ${effectiveImage} 并滚动替换容器。如需从源码编译构建，可在「高级编排」中套用「主机标准发布（Docker）」模板。`}
              />
            )}
          </Form>
        </Space>
      )}
    </Modal>
  )
}
