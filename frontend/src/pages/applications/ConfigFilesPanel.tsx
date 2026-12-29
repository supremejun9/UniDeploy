import { useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  DeleteOutlined,
  EditOutlined,
  EyeOutlined,
  FileTextOutlined,
  PlusOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Form,
  Input,
  Modal,
  Popconfirm,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { extractErrorMessage } from '../../api/client'
import { queryKeys } from '../../api/queryKeys'
import {
  deleteConfigFile,
  listConfigFiles,
  upsertConfigFile,
  type ConfigFileMutationResult,
} from '../../api/secrets'
import { PERM, hasPerm } from '../../auth/permissions'
import DisabledWithReason from '../../components/DisabledWithReason'
import EmptyState from '../../components/EmptyState'
import { useAuthStore } from '../../stores/authStore'
import { fontMono, ui } from '../../theme/tokens'
import type { Application, ApplicationEnvPermissions } from '../../types/application'
import type { ConfigFileItem } from '../../types/secret'
import { resolveEnvActionPermission } from '../../utils/envPermissions'

interface ConfigFilesPanelProps {
  app: Application
  environmentId?: string
  environmentName?: string
  envPermissions?: ApplicationEnvPermissions
}

interface ConfigFileFormValues {
  name: string
  mount_path?: string
  as_env_from?: boolean
  content: string
  description?: string
}

const FILENAME_PATTERN = /^[a-zA-Z0-9._-]+$/

export default function ConfigFilesPanel({
  app,
  environmentId,
  environmentName,
  envPermissions,
}: ConfigFilesPanelProps) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canEditBase = hasPerm(user, permissions, PERM.ApplicationsEdit)
  const editPerm = resolveEnvActionPermission(
    envPermissions,
    'edit_config',
    canEditBase,
    '当前账号无编辑配置文件权限（applications:edit），请联系管理员',
  )

  const [editorOpen, setEditorOpen] = useState(false)
  const [editingItem, setEditingItem] = useState<ConfigFileItem | null>(null)
  const [previewItem, setPreviewItem] = useState<ConfigFileItem | null>(null)
  const [approvalResult, setApprovalResult] = useState<ConfigFileMutationResult | null>(null)
  const [deletingName, setDeletingName] = useState<string | null>(null)
  const [form] = Form.useForm<ConfigFileFormValues>()

  const listQuery = useQuery({
    queryKey: environmentId
      ? queryKeys.configFiles.byAppEnv(app.id, environmentId)
      : ['application-config-files-empty', app.id],
    queryFn: () => listConfigFiles(app.id, environmentId!),
    enabled: !!environmentId,
  })

  const handleMutationOutcome = (res: ConfigFileMutationResult, actionText: string) => {
    if (res.approval_required) {
      setApprovalResult(res)
      message.success('审批单已提交，审批通过后将自动写入配置仓并触发滚动更新')
      void Promise.all([
        queryClient.invalidateQueries({ queryKey: queryKeys.deployments.detailForApp }),
        queryClient.invalidateQueries({ queryKey: ['approvals'] }),
        queryClient.invalidateQueries({ queryKey: ['pending-approvals-count'] }),
      ])
      return
    }
    setApprovalResult(null)
    message.success(`${actionText}并已提交至 GitOps 仓库`)
    if (environmentId) {
      void queryClient.invalidateQueries({
        queryKey: queryKeys.configFiles.byAppEnv(app.id, environmentId),
      })
    }
    void queryClient.invalidateQueries({ queryKey: ['application-values'] })
  }

  const upsertMutation = useMutation({
    mutationFn: (values: ConfigFileFormValues) =>
      upsertConfigFile(app.id, {
        environment_id: environmentId!,
        name: values.name.trim(),
        content: values.content,
        mount_path: values.mount_path?.trim() || undefined,
        as_env_from: values.as_env_from ?? false,
        base_commit_sha: listQuery.data?.commit_sha || undefined,
        description: values.description?.trim() || undefined,
      }),
    onSuccess: (res) => {
      setEditorOpen(false)
      setEditingItem(null)
      form.resetFields()
      handleMutationOutcome(res, '配置文件已保存')
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const deleteMutation = useMutation({
    mutationFn: (name: string) => {
      setDeletingName(name)
      return deleteConfigFile(app.id, {
        environment_id: environmentId!,
        name,
        base_commit_sha: listQuery.data?.commit_sha || undefined,
        description: `删除配置文件 ${name}`,
      })
    },
    onSuccess: (res) => handleMutationOutcome(res, '配置文件已删除'),
    onError: (err) => message.error(extractErrorMessage(err)),
    onSettled: () => setDeletingName(null),
  })

  const openCreate = () => {
    setEditingItem(null)
    form.resetFields()
    form.setFieldsValue({
      name: '',
      mount_path: '/etc/app',
      as_env_from: false,
      content: '',
      description: '',
    })
    setEditorOpen(true)
  }

  const openEdit = (item: ConfigFileItem) => {
    setEditingItem(item)
    form.setFieldsValue({
      name: item.name,
      mount_path: item.mount_path || '',
      as_env_from: Boolean(item.as_env_from),
      content: item.content,
      description: '',
    })
    setEditorOpen(true)
  }

  if (!environmentId) {
    return (
      <Alert
        type="info"
        showIcon
        message="请先在顶部选择或接入一个 GitOps 部署环境，即可管理该环境的业务配置文件。"
      />
    )
  }

  const items = listQuery.data?.items ?? []

  const columns: ColumnsType<ConfigFileItem> = [
    {
      title: '文件名',
      dataIndex: 'name',
      width: 200,
      render: (name: string) => (
        <Space size={6}>
          <FileTextOutlined style={{ color: ui.primaryText }} />
          <Typography.Text strong className="ud-mono">
            {name}
          </Typography.Text>
        </Space>
      ),
    },
    {
      title: 'ConfigMap 名称',
      dataIndex: 'config_map_name',
      width: 190,
      render: (v?: string) =>
        v ? <Typography.Text className="ud-mono">{v}</Typography.Text> : <Typography.Text type="secondary">-</Typography.Text>,
    },
    {
      title: '挂载路径',
      dataIndex: 'mount_path',
      width: 180,
      render: (v?: string) =>
        v ? <Typography.Text code>{v}</Typography.Text> : <Typography.Text type="secondary">-</Typography.Text>,
    },
    {
      title: '注入方式',
      dataIndex: 'as_env_from',
      width: 110,
      render: (asEnvFrom?: boolean) =>
        asEnvFrom ? (
          <Tag color="blue" style={{ marginInlineEnd: 0 }}>
            envFrom
          </Tag>
        ) : (
          <Tag style={{ marginInlineEnd: 0 }}>文件挂载</Tag>
        ),
    },
    {
      title: '内容预览',
      dataIndex: 'content',
      ellipsis: true,
      render: (content: string, row) => {
        const firstLine = (content || '').split('\n').find((l) => l.trim().length > 0) ?? ''
        const snippet = firstLine.length > 64 ? `${firstLine.slice(0, 64)}…` : firstLine
        return (
          <Space size={8}>
            <Typography.Text
              type="secondary"
              className="ud-mono"
              style={{ fontSize: 12 }}
              ellipsis
            >
              {snippet || '(空文件)'}
            </Typography.Text>
            <Button
              type="link"
              size="small"
              icon={<EyeOutlined />}
              style={{ padding: 0 }}
              onClick={() => setPreviewItem(row)}
            >
              预览
            </Button>
          </Space>
        )
      },
    },
    {
      title: '操作',
      key: 'actions',
      width: 150,
      align: 'right',
      render: (_, row) => (
        <Space size={6}>
          {editPerm.allowed ? (
            <Button size="small" icon={<EditOutlined />} onClick={() => openEdit(row)}>
              编辑
            </Button>
          ) : (
            <DisabledWithReason reason={editPerm.reason}>
              <Button size="small" icon={<EditOutlined />} disabled>
                编辑
              </Button>
            </DisabledWithReason>
          )}
          {editPerm.allowed ? (
            <Popconfirm
              title={`确定删除配置文件「${row.name}」？`}
              description="删除后将更新 kustomization.yaml 并按环境策略提交或进入审批流。"
              okText="删除"
              okButtonProps={{ danger: true }}
              cancelText="取消"
              onConfirm={() => deleteMutation.mutate(row.name)}
            >
              <Button
                size="small"
                danger
                icon={<DeleteOutlined />}
                loading={deletingName === row.name}
              >
                删除
              </Button>
            </Popconfirm>
          ) : (
            <DisabledWithReason reason={editPerm.reason}>
              <Button size="small" danger icon={<DeleteOutlined />} disabled>
                删除
              </Button>
            </DisabledWithReason>
          )}
        </Space>
      ),
    },
  ]

  return (
    <Space direction="vertical" size={14} style={{ width: '100%' }}>
      <Alert
        type="info"
        showIcon
        data-testid="config-files-info-banner"
        message="Kustomize configMapGenerator 安全滚动生效机制"
        description="此处维护的 configs/* 文件由 Kustomize configMapGenerator 自动计算内容哈希后缀并生成不可变 ConfigMap；当配置内容变更时，Pod Template 引用的 ConfigMap 名称随之更新，从而自动触发安全零停机滚动重启。"
      />

      {approvalResult?.approval_required && (
        <Alert
          type="success"
          showIcon
          closable
          onClose={() => setApprovalResult(null)}
          data-testid="config-file-approval-alert"
          message="审批单已提交"
          description="目标环境已开启变更审批，本次配置文件修改已生成配置变更审批单，审批通过后将自动写入 GitOps 仓库并同步集群。"
          action={
            <Space>
              {approvalResult.deployment?.id && (
                <Button
                  size="small"
                  type="primary"
                  onClick={() => navigate(`/deployments/${approvalResult.deployment!.id}`)}
                >
                  查看部署单
                </Button>
              )}
              <Button size="small" onClick={() => navigate('/deployments/pending-approvals')}>
                前往待审批
              </Button>
            </Space>
          }
        />
      )}

      {listQuery.isError && (
        <Alert
          type="error"
          showIcon
          message={`配置文件加载失败：${extractErrorMessage(listQuery.error)}`}
          action={
            <Button size="small" onClick={() => void listQuery.refetch()}>
              重试
            </Button>
          }
        />
      )}

      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          flexWrap: 'wrap',
          gap: 8,
        }}
      >
        <Space size={8} wrap>
          <Typography.Text strong>
            {environmentName ? `${environmentName} 环境配置文件` : '环境配置文件'}
          </Typography.Text>
          {listQuery.data?.commit_sha && (
            <Tooltip title={`当前 GitOps Commit: ${listQuery.data.commit_sha}`}>
              <Tag style={{ marginInlineEnd: 0, fontFamily: fontMono }}>
                commit {listQuery.data.commit_sha.slice(0, 8)}
              </Tag>
            </Tooltip>
          )}
        </Space>
        <Space size={8}>
          <Button
            icon={<ReloadOutlined />}
            loading={listQuery.isFetching}
            onClick={() => void listQuery.refetch()}
          >
            刷新
          </Button>
          {editPerm.allowed ? (
            <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
              新增配置文件
            </Button>
          ) : (
            <DisabledWithReason reason={editPerm.reason}>
              <Button type="primary" icon={<PlusOutlined />} disabled>
                新增配置文件
              </Button>
            </DisabledWithReason>
          )}
        </Space>
      </div>

      <Table<ConfigFileItem>
        rowKey="name"
        size="middle"
        loading={listQuery.isLoading}
        dataSource={items}
        columns={columns}
        scroll={{ x: 'max-content' }}
        pagination={false}
        locale={{
          emptyText: (
            <EmptyState
              kind="detail"
              description="当前环境尚未配置 configs/* 文件，点击右上角「新增配置文件」即可通过 configMapGenerator 挂载业务配置"
            />
          ),
        }}
      />

      <Modal
        title={editingItem ? `编辑配置文件 · ${editingItem.name}` : '新增配置文件'}
        open={editorOpen}
        width="min(680px, 94vw)"
        okText="保存并提交"
        cancelText="取消"
        confirmLoading={upsertMutation.isPending}
        onCancel={() => {
          if (!upsertMutation.isPending) setEditorOpen(false)
        }}
        onOk={() => form.submit()}
        destroyOnHidden
      >
        <Form
          form={form}
          layout="vertical"
          onFinish={(values) => upsertMutation.mutate(values)}
        >
          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 12 }}>
            <Form.Item
              name="name"
              label="文件名（configs/ 目录下）"
              rules={[
                { required: true, message: '请输入文件名' },
                {
                  pattern: FILENAME_PATTERN,
                  message: '仅允许字母、数字、点、下划线和中划线（如 application.yaml）',
                },
              ]}
            >
              <Input
                disabled={!!editingItem}
                placeholder="例如 application.yaml / nginx.conf"
                style={{ fontFamily: fontMono }}
              />
            </Form.Item>
            <Form.Item
              name="mount_path"
              label="容器挂载路径（可选）"
              extra="留空则默认按 configMapGenerator 规则挂载"
            >
              <Input placeholder="/etc/app" style={{ fontFamily: fontMono }} />
            </Form.Item>
          </div>
          <Form.Item
            name="as_env_from"
            label="以 envFrom 注入为环境变量（可选）"
            valuePropName="checked"
            extra="适用于 .env / key=value 类型的配置文件，可将所有键值自动注入容器环境变量"
          >
            <Switch aria-label="以 envFrom 注入为环境变量" />
          </Form.Item>
          <Form.Item
            name="content"
            label="文件内容（YAML / JSON / Properties / 文本）"
            rules={[{ required: true, message: '请输入配置文件内容' }]}
          >
            <Input.TextArea
              rows={10}
              placeholder="server:\n  port: 8080\nlogging:\n  level: info"
              style={{ fontFamily: fontMono, fontSize: 12.5 }}
            />
          </Form.Item>
          <Form.Item name="description" label="变更说明（可选）">
            <Input
              maxLength={200}
              placeholder="简要说明本次配置修改内容，将记录到 Git Commit 或审批单"
            />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title={previewItem ? `配置文件预览 · ${previewItem.name}` : '配置文件预览'}
        open={!!previewItem}
        footer={
          <Button type="primary" onClick={() => setPreviewItem(null)}>
            关闭
          </Button>
        }
        onCancel={() => setPreviewItem(null)}
        width="min(680px, 94vw)"
      >
        {previewItem && (
          <Space direction="vertical" size={10} style={{ width: '100%' }}>
            <Space wrap size={8}>
              {previewItem.config_map_name && (
                <Tag color="blue">ConfigMap: {previewItem.config_map_name}</Tag>
              )}
              {previewItem.mount_path && <Tag>挂载路径: {previewItem.mount_path}</Tag>}
              {previewItem.as_env_from && <Tag color="cyan">envFrom</Tag>}
            </Space>
            <pre
              style={{
                margin: 0,
                padding: 12,
                borderRadius: 8,
                background: ui.faintBg,
                border: ui.border,
                fontFamily: fontMono,
                fontSize: 12.5,
                maxHeight: 420,
                overflow: 'auto',
                whiteSpace: 'pre-wrap',
                wordBreak: 'break-word',
              }}
            >
              {previewItem.content || '(空文件)'}
            </pre>
          </Space>
        )}
      </Modal>
    </Space>
  )
}
