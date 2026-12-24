import { useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Alert, Button, Form, Modal, Select, Skeleton, Space, Table, Tag, Typography, message } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { bindApplicationEnvironment, preflightEnvironmentOnboard } from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import { PERM, hasPerm } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import type { Application, ExistingWorkloadDeployment } from '../../types/application'
import type { Environment } from '../../types/environment'

interface OnboardEnvironmentModalProps {
  open: boolean
  app: Application
  targetEnv: Environment | null
  canBind: boolean
  onClose: () => void
  onBound: (envId: string) => void
  onSwitchExistingEnv: (envId: string) => void
}

const workloadColumns: ColumnsType<ExistingWorkloadDeployment> = [
  { title: '命名空间', dataIndex: 'namespace', key: 'namespace', width: 140 },
  {
    title: '当前镜像',
    dataIndex: 'image',
    key: 'image',
    ellipsis: true,
    render: (v: string) => <Typography.Text code>{v || '-'}</Typography.Text>,
  },
  {
    title: '副本',
    key: 'replicas',
    width: 84,
    render: (_, r) => `${r.ready_replicas}/${r.replicas}`,
  },
  {
    title: '状态',
    dataIndex: 'already_managed',
    key: 'already_managed',
    width: 110,
    render: (managed: boolean) =>
      managed ? <Tag color="blue">含管理标签</Tag> : <Tag color="orange">未纳管存量</Tag>,
  },
]

export default function OnboardEnvironmentModal({
  open,
  app,
  targetEnv,
  canBind,
  onClose,
  onBound,
  onSwitchExistingEnv,
}: OnboardEnvironmentModalProps) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canTakeover = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const [namespace, setNamespace] = useState<string>('')

  const preflightQuery = useQuery({
    queryKey: ['application-env-preflight', app.id, targetEnv?.id ?? ''],
    queryFn: () => preflightEnvironmentOnboard(app.id, targetEnv!.id),
    enabled: open && !!targetEnv,
    retry: false,
    refetchOnWindowFocus: false,
    staleTime: 0,
  })

  const preflight = preflightQuery.data

  useEffect(() => {
    if (!open || preflightQuery.isFetching) {
      setNamespace('')
      return
    }
    if (preflight?.status === 'ready') {
      setNamespace(preflight.suggested_namespace || '')
    }
  }, [open, preflight, preflightQuery.isFetching])

  const isHostEnv = targetEnv?.env_type === 'host'

  const bindMutation = useMutation({
    mutationFn: () =>
      bindApplicationEnvironment(app.id, {
        environment_id: targetEnv!.id,
        namespace: isHostEnv ? '' : namespace,
      }),
    onSuccess: async () => {
      message.success(
        isHostEnv
          ? `已接入 Docker 主机环境 ${targetEnv?.name ?? ''} 并初始化 DAG 流水线`
          : `已接入环境 ${targetEnv?.name ?? ''} 并初始化部署配置`,
      )
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['application', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['application-values'] }),
        queryClient.invalidateQueries({ queryKey: ['application-runtime-config', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['pipeline', app.id] }),
      ])
      if (targetEnv) {
        onBound(targetEnv.id)
      }
    },
  })

  useEffect(() => {
    if (open) {
      bindMutation.reset()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, targetEnv?.id])

  const handleClose = () => {
    if (bindMutation.isPending) return
    onClose()
  }

  const goTakeover = () => {
    if (!targetEnv) return
    onClose()
    const params = new URLSearchParams({ env: targetEnv.id, q: app.name })
    navigate(`/takeover?${params.toString()}`)
  }

  const renderFooter = () => {
    if (
      !targetEnv ||
      preflightQuery.isLoading ||
      preflightQuery.isFetching ||
      preflightQuery.isError ||
      !preflight
    ) {
      return [
        <Button key="close" onClick={handleClose}>
          关闭
        </Button>,
      ]
    }
    if (preflight.status === 'existing_workload') {
      return [
        <Button key="close" onClick={handleClose}>
          {canTakeover ? '取消' : '关闭'}
        </Button>,
        ...(canTakeover
          ? [
              <Button key="takeover" type="primary" onClick={goTakeover}>
                前往接管工作台
              </Button>,
            ]
          : []),
      ]
    }
    if (preflight.status === 'already_bound') {
      return [
        <Button key="close" onClick={handleClose}>
          关闭
        </Button>,
        <Button
          key="switch"
          type="primary"
          onClick={() => {
            onSwitchExistingEnv(targetEnv.id)
            onClose()
          }}
        >
          切换到该环境
        </Button>,
      ]
    }
    if (preflight.status === 'takeover_locked') {
      return [
        <Button key="close" onClick={handleClose}>
          知道了
        </Button>,
      ]
    }
    return [
      <Button key="cancel" disabled={bindMutation.isPending} onClick={handleClose}>
        取消
      </Button>,
      <Button
        key="bind"
        type="primary"
        loading={bindMutation.isPending}
        disabled={!canBind || (!isHostEnv && !namespace)}
        onClick={() => bindMutation.mutate()}
      >
        {isHostEnv ? '确认接入主机环境' : '确认接入并初始化配置'}
      </Button>,
    ]
  }

  return (
    <Modal
      title={
        targetEnv
          ? `接入新环境：${targetEnv.name}${isHostEnv ? '（Docker 主机）' : '（K8s 集群）'}`
          : '接入新环境'
      }
      open={open}
      onCancel={handleClose}
      footer={renderFooter()}
      width={620}
      destroyOnHidden
      maskClosable={!bindMutation.isPending}
      closable={!bindMutation.isPending}
    >
      {preflightQuery.isLoading || preflightQuery.isFetching ? (
        <Space direction="vertical" style={{ width: '100%' }} size={12}>
          <Typography.Text type="secondary">
            {isHostEnv
              ? '正在校验 Docker 主机环境接入状态...'
              : '正在检测目标集群是否存在存量同名负载，并读取可用命名空间...'}
          </Typography.Text>
          <Skeleton active paragraph={{ rows: 3 }} title={false} />
        </Space>
      ) : preflightQuery.isError ? (
        <Alert
          type="error"
          showIcon
          message="环境接入预检失败"
          description={extractErrorMessage(preflightQuery.error)}
          action={
            <Button size="small" onClick={() => void preflightQuery.refetch()}>
              重试
            </Button>
          }
        />
      ) : preflight?.status === 'takeover_locked' ? (
        <Alert
          type="warning"
          showIcon
          message="当前暂不可接入新环境"
          description={preflight.reason}
        />
      ) : preflight?.status === 'already_bound' ? (
        <Alert
          type="info"
          showIcon
          message="该环境已完成接入"
          description={preflight.reason}
        />
      ) : preflight?.status === 'existing_workload' ? (
        <Space direction="vertical" style={{ width: '100%' }} size={12}>
          <Alert
            type="warning"
            showIcon
            message="该环境集群已存在存量同名负载，请走接管工作台反推收编"
            description={preflight.reason}
          />
          <Table<ExistingWorkloadDeployment>
            size="small"
            pagination={false}
            rowKey={(r) => `${r.namespace}/${r.name}`}
            columns={workloadColumns}
            dataSource={preflight.existing_deployments ?? []}
          />
          {!canTakeover && (
            <Typography.Text type="secondary">
              当前账号缺少部署/接管权限（deployments:create），请联系应用负责人（owner）或管理员前往接管工作台处理。
            </Typography.Text>
          )}
        </Space>
      ) : preflight?.status === 'ready' ? (
        <Space direction="vertical" style={{ width: '100%' }} size={14}>
          {isHostEnv ? (
            <Alert
              type="success"
              showIcon
              message="Docker 主机环境就绪，可直接接入"
              description={`确认后将为应用「${app.name}」在环境「${targetEnv?.name ?? ''}」自动初始化标准 3 节点流水线（git_clone → buildkit → ssh_deploy，无需 K8s 命名空间与 GitOps 仓库），接入后即可在「部署配置」选择主机并一键发起部署。`}
            />
          ) : (
            <>
              <Alert
                type="success"
                showIcon
                message="目标集群无存量同名负载，可安全接入"
                description={`确认后将在 GitOps 仓库自动初始化 apps/${targetEnv?.name ?? ''}/${app.name}/values.yaml 并登记环境绑定，随后即可编辑本环境的构建配置与部署配置并发起首次发布。`}
              />
              <Form layout="vertical">
                <Form.Item
                  label="目标 K8s 命名空间"
                  required
                  help={
                    (preflight.namespaces ?? []).length === 0
                      ? '目标集群暂无可用命名空间，请先在集群中创建。'
                      : '首次部署时将在此命名空间创建工作负载，与现有环境相互隔离。'
                  }
                >
                  <Select
                    showSearch
                    placeholder="请选择命名空间"
                    value={namespace || undefined}
                    onChange={(v) => setNamespace(v)}
                    disabled={bindMutation.isPending || !canBind}
                    options={(preflight.namespaces ?? []).map((ns) => ({ label: ns, value: ns }))}
                  />
                </Form.Item>
              </Form>
            </>
          )}
          {!canBind && (
            <Typography.Text type="secondary">
              仅具备应用编辑权限的应用负责人（owner）或管理员可执行环境接入。
            </Typography.Text>
          )}
          {bindMutation.isError && (
            <Alert
              type="error"
              showIcon
              message="环境接入失败"
              description={extractErrorMessage(bindMutation.error)}
            />
          )}
        </Space>
      ) : null}
    </Modal>
  )
}
