import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ArrowDownOutlined,
  ArrowRightOutlined,
  ArrowUpOutlined,
  CopyOutlined,
  DeleteOutlined,
  EyeOutlined,
  MoreOutlined,
  PartitionOutlined,
  PlusOutlined,
  ReloadOutlined,
  SendOutlined,
} from '@ant-design/icons'
import {
  Button,
  Card,
  Divider,
  Dropdown,
  Form,
  Input,
  Modal,
  Select,
  Skeleton,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import {
  clonePipelineTemplate,
  createPipelineTemplate,
  deletePipelineTemplate,
  listPipelineTemplates,
  updatePipelineTemplate,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import EmptyState from '../../components/EmptyState'
import QueryState from '../../components/ui/QueryState'
import { NODE_TYPE_META } from '../../components/pipeline/dagMeta'
import { fontMono } from '../../theme/tokens'
import SettingsSection from './SettingsSection'
import BatchApplyTemplateModal from './BatchApplyTemplateModal'
import type { PipelineNodeType } from '../../types/pipeline'
import type {
  PipelineTemplate,
  PipelineTemplateNode,
  PipelineTemplateScene,
  PipelineTemplateTargetEnvType,
} from '../../types/setting'

const SCENE_LABEL: Record<PipelineTemplateScene, { text: string; color: string }> = {
  simple_host: { text: '主机标准发布', color: 'cyan' },
  standard_k8s: { text: 'K8s 标准发布', color: 'blue' },
  prod_approval: { text: '生产发布（含审批）', color: 'gold' },
  custom: { text: '自定义场景', color: 'default' },
}

const TARGET_ENV_LABEL: Record<PipelineTemplateTargetEnvType, string> = {
  host: 'Docker 主机环境',
  gitops: 'K8s / GitOps 环境',
  any: '通用环境',
}

const NODE_TYPE_OPTIONS: Array<{ value: PipelineNodeType; label: string }> = [
  { value: 'git_clone', label: '源码克隆 (git_clone)' },
  { value: 'shell', label: 'Shell 脚本 (shell)' },
  { value: 'buildkit', label: '镜像构建 (buildkit)' },
  { value: 'approval', label: '人工审批 (approval)' },
  { value: 'ssh_deploy', label: 'SSH 主机部署 (ssh_deploy)' },
  { value: 'argocd_deploy', label: 'ArgoCD 部署 (argocd_deploy)' },
  { value: 'notify', label: '消息通知 (notify)' },
]

/** 按节点类型生成安全无密钥的模板默认 config */
function defaultTemplateNodeConfig(type: PipelineNodeType): Record<string, unknown> {
  switch (type) {
    case 'git_clone':
      return { git_ref: '', depth: '1' }
    case 'buildkit':
      return { source: 'upstream', image_tag: '' }
    case 'ssh_deploy':
      return {
        transport: 'direct',
        deploy_mode: 'docker_run',
        image: '${IMAGE_REF}',
        container_name: '${APP_NAME}',
        ports: '8080:80',
        restart_policy: 'unless-stopped',
      }
    case 'argocd_deploy':
      return { app_name: '${APP_NAME}', env_name: '${ENV_NAME}' }
    case 'approval':
      return { approvers: '', timeout_hours: '48' }
    case 'notify':
      return { format: 'wecom', webhook_url: '', message: '应用 ${APP_NAME} 已发布到 ${ENV_NAME}' }
    case 'shell':
    default:
      return { image: 'alpine:3.20', script: 'echo "hello"\n' }
  }
}

interface NodeDraft {
  node_name: string
  node_type: PipelineNodeType
  depends_on: string[]
  config_json: string
}

interface TemplateFormValues {
  name: string
  scene: PipelineTemplateScene
  target_env_type: PipelineTemplateTargetEnvType
  description?: string
  nodes: NodeDraft[]
}

/** 轻量只读拓扑预览：按节点顺序展示横向流程步骤 */
export function TemplateTopologyStrip({ nodes }: { nodes: PipelineTemplateNode[] }) {
  return (
    <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 6 }}>
      {nodes.map((n, idx) => {
        const meta = NODE_TYPE_META[n.node_type]
        return (
          <Space key={`${n.node_name}-${idx}`} size={6}>
            <Tag
              style={{
                margin: 0,
                borderColor: meta?.color,
                color: meta?.color,
                background: 'transparent',
              }}
            >
              {meta?.label ?? n.node_type}
            </Tag>
            {idx < nodes.length - 1 ? (
              <ArrowRightOutlined style={{ fontSize: 12, color: 'var(--ud-text-secondary)' }} />
            ) : null}
          </Space>
        )
      })}
    </div>
  )
}

function nodesToDrafts(nodes: PipelineTemplateNode[]): NodeDraft[] {
  return nodes.map((n) => ({
    node_name: n.node_name,
    node_type: n.node_type,
    depends_on: n.depends_on ?? [],
    config_json: JSON.stringify(n.config ?? {}, null, 2),
  }))
}

function draftsToNodes(drafts: NodeDraft[]): PipelineTemplateNode[] {
  return drafts.map((d, idx) => {
    let parsed: Record<string, unknown> = {}
    const raw = (d.config_json ?? '').trim()
    if (raw) {
      let val: unknown
      try {
        val = JSON.parse(raw)
      } catch {
        throw new Error(`节点「${d.node_name || idx + 1}」的预设配置 JSON 格式非法`)
      }
      if (!val || typeof val !== 'object' || Array.isArray(val)) {
        throw new Error(`节点「${d.node_name || idx + 1}」的预设配置须为 JSON 对象`)
      }
      parsed = val as Record<string, unknown>
    }
    return {
      node_name: (d.node_name ?? '').trim(),
      node_type: d.node_type,
      depends_on: d.depends_on ?? [],
      config: parsed,
      position_x: 60 + idx * 250,
      position_y: 140,
    }
  })
}

export default function PipelineTemplateSettingsPage() {
  const queryClient = useQueryClient()
  const [previewing, setPreviewing] = useState<PipelineTemplate | null>(null)
  const [batchApplying, setBatchApplying] = useState<PipelineTemplate | null>(null)
  const [modalOpen, setModalOpen] = useState(false)
  const [editing, setEditing] = useState<PipelineTemplate | null>(null)
  const [togglingId, setTogglingId] = useState<string | null>(null)
  const [cloningId, setCloningId] = useState<string | null>(null)
  const [deletingId, setDeletingId] = useState<string | null>(null)
  const [form] = Form.useForm<TemplateFormValues>()
  const watchedNodes = Form.useWatch('nodes', form) as NodeDraft[] | undefined

  const listQuery = useQuery({
    queryKey: ['pipeline-templates'],
    queryFn: listPipelineTemplates,
  })

  useEffect(() => {
    if (!modalOpen) return
    if (editing) {
      form.setFieldsValue({
        name: editing.name,
        scene: editing.scene,
        target_env_type: editing.target_env_type,
        description: editing.description,
        nodes: nodesToDrafts(editing.nodes ?? []),
      })
    } else {
      form.resetFields()
      form.setFieldsValue({
        name: '',
        scene: 'simple_host',
        target_env_type: 'host',
        description: '',
        nodes: [
          {
            node_name: 'clone-1',
            node_type: 'git_clone',
            depends_on: [],
            config_json: JSON.stringify(defaultTemplateNodeConfig('git_clone'), null, 2),
          },
          {
            node_name: 'buildkit-1',
            node_type: 'buildkit',
            depends_on: ['clone-1'],
            config_json: JSON.stringify(defaultTemplateNodeConfig('buildkit'), null, 2),
          },
          {
            node_name: 'ssh-deploy-1',
            node_type: 'ssh_deploy',
            depends_on: ['buildkit-1'],
            config_json: JSON.stringify(defaultTemplateNodeConfig('ssh_deploy'), null, 2),
          },
        ],
      })
    }
  }, [editing, form, modalOpen])

  const invalidate = () => {
    void queryClient.invalidateQueries({ queryKey: ['pipeline-templates'] })
    void queryClient.invalidateQueries({ queryKey: ['pipeline-template-options'] })
  }

  const toggleActiveMutation = useMutation({
    mutationFn: ({ id, is_active }: { id: string; is_active: boolean }) => {
      setTogglingId(id)
      return updatePipelineTemplate(id, { is_active })
    },
    onSuccess: () => {
      message.success('模板状态已更新')
      invalidate()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
    onSettled: () => setTogglingId(null),
  })

  const saveMutation = useMutation({
    mutationKey: ['settings-save'],
    mutationFn: async (values: TemplateFormValues) => {
      const nodes = draftsToNodes(values.nodes ?? [])
      if (nodes.length === 0) {
        throw new Error('模板至少需要包含一个节点')
      }
      const payload = {
        name: values.name.trim(),
        scene: values.scene,
        target_env_type: values.target_env_type,
        description: values.description?.trim() ?? '',
        nodes,
      }
      if (editing) {
        return updatePipelineTemplate(editing.id, payload)
      }
      return createPipelineTemplate(payload)
    },
    onSuccess: () => {
      message.success(editing ? '模板已更新（版本自动递增）' : '自定义模板已创建')
      setModalOpen(false)
      setEditing(null)
      invalidate()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const cloneMutation = useMutation({
    mutationFn: (id: string) => {
      setCloningId(id)
      return clonePipelineTemplate(id)
    },
    onSuccess: (created) => {
      message.success(`已复制为自定义模板「${created.name}」，可直接编辑节点`)
      invalidate()
      setEditing(created)
      setModalOpen(true)
    },
    onError: (err) => message.error(extractErrorMessage(err)),
    onSettled: () => setCloningId(null),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: string) => {
      setDeletingId(id)
      return deletePipelineTemplate(id)
    },
    onSuccess: () => {
      message.success('模板已删除')
      invalidate()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
    onSettled: () => setDeletingId(null),
  })

  const columns: ColumnsType<PipelineTemplate> = [
    {
      title: '模板名称',
      dataIndex: 'name',
      width: 180,
      render: (name: string, record) => (
        <div>
          <Space size={6} wrap>
            <Typography.Text strong>{name}</Typography.Text>
            {record.is_builtin ? <Tag color="blue">内置</Tag> : null}
            <Tag>v{record.version}</Tag>
          </Space>
          {record.description ? (
            <div style={{ fontSize: 12, color: 'var(--ud-text-secondary)', marginTop: 2 }}>
              {record.description}
            </div>
          ) : null}
        </div>
      ),
    },
    {
      title: '场景 / 适用环境',
      key: 'scene',
      width: 140,
      render: (_, r) => {
        const s = SCENE_LABEL[r.scene] ?? SCENE_LABEL.custom
        return (
          <Space direction="vertical" size={2}>
            <Tag color={s.color} style={{ margin: 0 }}>{s.text}</Tag>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {TARGET_ENV_LABEL[r.target_env_type] ?? r.target_env_type}
            </Typography.Text>
          </Space>
        )
      },
    },
    {
      title: '节点拓扑',
      dataIndex: 'nodes',
      render: (nodes: PipelineTemplateNode[]) => <TemplateTopologyStrip nodes={nodes ?? []} />,
    },
    {
      title: '启用',
      dataIndex: 'is_active',
      width: 68,
      render: (active: boolean, record) => (
        <Switch
          size="small"
          checked={active}
          loading={togglingId === record.id}
          onChange={(checked) => toggleActiveMutation.mutate({ id: record.id, is_active: checked })}
        />
      ),
    },
    {
      title: '更新时间',
      dataIndex: 'updated_at',
      width: 160,
      responsive: ['xxl'],
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm:ss'),
    },
    {
      title: '操作',
      key: 'actions',
      width: 210,
      render: (_, record) => (
        <Space size={6} wrap={false}>
          <Tooltip title="预览拓扑">
            <Button
              size="small"
              icon={<EyeOutlined />}
              aria-label="预览"
              onClick={() => setPreviewing(record)}
            />
          </Tooltip>
          <Tooltip title={record.is_active ? '按环境批量下发到多个应用' : '停用状态的模板请先启用后再下发'}>
            <Button
              size="small"
              icon={<SendOutlined />}
              disabled={!record.is_active}
              onClick={() => setBatchApplying(record)}
            >
              下发
            </Button>
          </Tooltip>
          {record.is_builtin ? (
            <Button
              size="small"
              icon={<CopyOutlined />}
              loading={cloningId === record.id}
              onClick={() => cloneMutation.mutate(record.id)}
            >
              派生
            </Button>
          ) : (
            <Dropdown
              trigger={['click']}
              menu={{
                items: [
                  {
                    key: 'edit',
                    label: '编辑模板',
                    onClick: () => {
                      setEditing(record)
                      setModalOpen(true)
                    },
                  },
                  {
                    key: 'clone',
                    icon: <CopyOutlined />,
                    label: '复制模板',
                    disabled: cloningId === record.id,
                    onClick: () => cloneMutation.mutate(record.id),
                  },
                  { type: 'divider' as const },
                  {
                    key: 'delete',
                    danger: true,
                    icon: <DeleteOutlined />,
                    label: '删除模板',
                    disabled: deletingId === record.id,
                    onClick: () =>
                      Modal.confirm({
                        title: `删除模板「${record.name}」？`,
                        content: '删除后不影响已套用该模板的存量流水线',
                        okText: '删除',
                        okButtonProps: { danger: true },
                        cancelText: '取消',
                        onOk: () => deleteMutation.mutateAsync(record.id),
                      }),
                  },
                ],
              }}
            >
              <Button
                size="small"
                icon={<MoreOutlined />}
                aria-label={`更多操作-${record.name}`}
                loading={cloningId === record.id || deletingId === record.id}
              >
                更多
              </Button>
            </Dropdown>
          )}
        </Space>
      ),
    },
  ]

  const livePreviewNodes: PipelineTemplateNode[] = (watchedNodes ?? [])
    .filter((n) => n && n.node_type)
    .map((n, i) => ({
      node_name: n.node_name || `node-${i + 1}`,
      node_type: n.node_type,
      depends_on: n.depends_on ?? [],
      config: {},
    }))

  return (
    <SettingsSection
      icon={<PartitionOutlined />}
      title="流水线模板"
      description="支持直接新建或编辑自定义 DAG 模板；内置模板可点击「派生」快速创建团队定制版，套用模板采用快照复制并自动回填 ${APP_NAME}/${ENV_NAME}，不影响存量流水线。"
      extra={
        <Space>
          <Button
            icon={<ReloadOutlined />}
            aria-label="刷新流水线模板"
            onClick={() => void listQuery.refetch()}
            loading={listQuery.isFetching}
          />
          <Button
            type="primary"
            icon={<PlusOutlined />}
            onClick={() => {
              setEditing(null)
              setModalOpen(true)
            }}
          >
            新增模板
          </Button>
        </Space>
      }
    >
      {listQuery.isLoading ? (
        <Skeleton active paragraph={{ rows: 5 }} />
      ) : listQuery.isError ? (
        <QueryState
          isError
          error={listQuery.error}
          errorTitle="流水线模板加载失败"
          onRetry={() => void listQuery.refetch()}
          retrying={listQuery.isFetching}
        />
      ) : (listQuery.data ?? []).length === 0 ? (
        <EmptyState
          kind="dag"
          description="暂无流水线模板。可点击「新增模板」直接编排，或在应用 DAG 编辑器中「另存为模板」。"
          action={{
            label: '新增模板',
            onClick: () => {
              setEditing(null)
              setModalOpen(true)
            },
          }}
        />
      ) : (
        <Table
          rowKey="id"
          columns={columns}
          dataSource={listQuery.data}
          pagination={{ pageSize: 10, showSizeChanger: false }}
        />
      )}

      <BatchApplyTemplateModal
        template={batchApplying}
        onClose={() => setBatchApplying(null)}
      />

      <Modal
        title={previewing ? `模板拓扑预览：${previewing.name}` : '预览'}
        open={!!previewing}
        centered
        styles={{ body: { maxHeight: '72vh', overflowY: 'auto', paddingRight: 4 } }}
        footer={<Button onClick={() => setPreviewing(null)}>关闭</Button>}
        onCancel={() => setPreviewing(null)}
        width={680}
      >
        {previewing ? (
          <Space direction="vertical" style={{ width: '100%' }} size={14}>
            <Typography.Paragraph type="secondary" style={{ marginBottom: 0 }}>
              {previewing.description || '无描述'}
            </Typography.Paragraph>
            <TemplateTopologyStrip nodes={previewing.nodes ?? []} />
            <Table
              size="small"
              rowKey="node_name"
              pagination={false}
              dataSource={previewing.nodes ?? []}
              columns={[
                { title: '节点名', dataIndex: 'node_name', width: 150 },
                {
                  title: '类型',
                  dataIndex: 'node_type',
                  width: 150,
                  render: (t: PipelineTemplateNode['node_type']) => NODE_TYPE_META[t]?.label ?? t,
                },
                {
                  title: '前置依赖',
                  dataIndex: 'depends_on',
                  width: 150,
                  render: (deps: string[]) => (deps?.length ? deps.join(', ') : '根节点'),
                },
                {
                  title: '预设配置',
                  dataIndex: 'config',
                  render: (cfg: Record<string, unknown>) => (
                    <pre
                      style={{
                        margin: 0,
                        fontSize: 12,
                        lineHeight: 1.45,
                        fontFamily: fontMono,
                        whiteSpace: 'pre-wrap',
                        wordBreak: 'normal',
                        overflowWrap: 'break-word',
                        maxHeight: 160,
                        overflowY: 'auto',
                        background: 'var(--ud-bg-faint)',
                        padding: '6px 8px',
                        borderRadius: 6,
                      }}
                    >
                      {JSON.stringify(cfg ?? {}, null, 2)}
                    </pre>
                  ),
                },
              ]}
            />
          </Space>
        ) : null}
      </Modal>

      <Modal
        title={editing ? `编辑自定义模板：${editing.name}` : '新增自定义流水线模板'}
        open={modalOpen}
        centered
        destroyOnHidden
        width={780}
        styles={{ body: { maxHeight: '70vh', overflowY: 'auto', paddingRight: 4 } }}
        onCancel={() => {
          setModalOpen(false)
          setEditing(null)
        }}
        onOk={() => form.submit()}
        confirmLoading={saveMutation.isPending}
        okText={editing ? '保存修改' : '创建模板'}
      >
        <Form form={form} layout="vertical" onFinish={(v) => saveMutation.mutate(v)}>
          <Space style={{ display: 'flex', width: '100%' }} align="start">
            <Form.Item
              name="name"
              label="模板名称"
              style={{ flex: 1 }}
              rules={[{ required: true, message: '请输入模板名称' }]}
            >
              <Input placeholder="例如：Node.js 主机发布（含单测）" maxLength={128} />
            </Form.Item>
            <Form.Item name="scene" label="场景分类" style={{ width: 180 }} rules={[{ required: true }]}>
              <Select
                options={[
                  { value: 'simple_host', label: '主机标准发布' },
                  { value: 'standard_k8s', label: 'K8s 标准发布' },
                  { value: 'prod_approval', label: '生产发布（含审批）' },
                  { value: 'custom', label: '自定义场景' },
                ]}
              />
            </Form.Item>
            <Form.Item name="target_env_type" label="适用环境类型" style={{ width: 170 }} rules={[{ required: true }]}>
              <Select
                options={[
                  { value: 'host', label: 'Docker 主机环境' },
                  { value: 'gitops', label: 'K8s / GitOps 环境' },
                  { value: 'any', label: '通用环境' },
                ]}
              />
            </Form.Item>
          </Space>
          <Form.Item name="description" label="模板说明">
            <Input placeholder="简要说明该模板适用的业务形态与阶段" maxLength={500} />
          </Form.Item>

          <Divider plain orientation="left" style={{ margin: '10px 0' }}>
            DAG 节点编排（支持占位符 {'${APP_NAME}'} / {'${ENV_NAME}'} / {'${IMAGE_REF}'}，禁止填明文密钥）
          </Divider>

          {livePreviewNodes.length > 0 && (
            <div style={{ marginBottom: 12, padding: '8px 12px', borderRadius: 8, background: 'var(--ud-bg-faint)', border: '1px solid var(--ud-border)' }}>
              <TemplateTopologyStrip nodes={livePreviewNodes} />
            </div>
          )}

          <Form.List name="nodes">
            {(fields, { add, remove, move }) => {
              const allNodeNames = (watchedNodes ?? [])
                .map((n) => n?.node_name?.trim())
                .filter((x): x is string => !!x)
              return (
                <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
                  {fields.map((field, index) => {
                    const currentName = watchedNodes?.[index]?.node_name?.trim()
                    const depOptions = allNodeNames
                      .filter((n) => n !== currentName)
                      .map((n) => ({ value: n, label: n }))
                    return (
                      <Card
                        key={field.key}
                        size="small"
                        title={`步骤 ${index + 1}`}
                        extra={
                          <Space size={4}>
                            <Button
                              size="small"
                              type="text"
                              icon={<ArrowUpOutlined />}
                              disabled={index === 0}
                              onClick={() => move(index, index - 1)}
                            />
                            <Button
                              size="small"
                              type="text"
                              icon={<ArrowDownOutlined />}
                              disabled={index === fields.length - 1}
                              onClick={() => move(index, index + 1)}
                            />
                            <Button
                              size="small"
                              type="text"
                              danger
                              icon={<DeleteOutlined />}
                              disabled={fields.length <= 1}
                              onClick={() => remove(field.name)}
                            />
                          </Space>
                        }
                      >
                        <Space style={{ display: 'flex', width: '100%' }} align="start">
                          <Form.Item
                            name={[field.name, 'node_name']}
                            label="节点名"
                            style={{ width: 170, marginBottom: 8 }}
                            rules={[
                              { required: true, message: '请输入节点名' },
                              { pattern: /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/, message: '字母数字开头，仅含 . _ -' },
                            ]}
                          >
                            <Input placeholder="例如：ssh-deploy-1" />
                          </Form.Item>
                          <Form.Item
                            name={[field.name, 'node_type']}
                            label="节点类型"
                            style={{ width: 220, marginBottom: 8 }}
                            rules={[{ required: true }]}
                          >
                            <Select
                              options={NODE_TYPE_OPTIONS}
                              onChange={(nextType: PipelineNodeType) => {
                                const list = [...(form.getFieldValue('nodes') ?? [])]
                                if (list[index]) {
                                  list[index] = {
                                    ...list[index],
                                    node_type: nextType,
                                    config_json: JSON.stringify(defaultTemplateNodeConfig(nextType), null, 2),
                                  }
                                  form.setFieldValue('nodes', list)
                                }
                              }}
                            />
                          </Form.Item>
                          <Form.Item
                            name={[field.name, 'depends_on']}
                            label="前置依赖节点"
                            style={{ flex: 1, marginBottom: 8 }}
                          >
                            <Select
                              mode="multiple"
                              allowClear
                              placeholder="留空为根节点"
                              options={depOptions}
                            />
                          </Form.Item>
                        </Space>
                        <Form.Item
                          name={[field.name, 'config_json']}
                          label="节点预设配置（JSON，切换节点类型自动填充默认值）"
                          style={{ marginBottom: 0 }}
                        >
                          <Input.TextArea rows={3} style={{ fontFamily: fontMono, fontSize: 12 }} />
                        </Form.Item>
                      </Card>
                    )
                  })}
                  <Button
                    type="dashed"
                    block
                    icon={<PlusOutlined />}
                    onClick={() => {
                      const prevName = watchedNodes?.[fields.length - 1]?.node_name?.trim()
                      add({
                        node_name: `step-${fields.length + 1}`,
                        node_type: 'shell',
                        depends_on: prevName ? [prevName] : [],
                        config_json: JSON.stringify(defaultTemplateNodeConfig('shell'), null, 2),
                      })
                    }}
                  >
                    添加节点
                  </Button>
                </div>
              )
            }}
          </Form.List>
        </Form>
      </Modal>
    </SettingsSection>
  )
}
