import { useMemo, useState } from 'react'
import type { Key } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { ScanOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Card,
  Checkbox,
  Form,
  Modal,
  Select,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { listEnvironments } from '../../api/environments'
import { executeTakeover, scanTakeoverDeployments } from '../../api/takeover'
import { extractErrorMessage } from '../../api/client'
import EmptyState from '../../components/EmptyState'
import { PERM, hasPerm } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import type { ScannedDeployment } from '../../types/takeover'

const PAGE_SIZE = 10

/** 是否可选：未被纳管、无其它 owner、且匹配到了模板 */
function isSelectable(d: ScannedDeployment): boolean {
  return !d.already_managed && !d.owner_referenced && d.matched_template !== ''
}

/** 行不可选原因文案 */
function blockReason(d: ScannedDeployment): string {
  if (d.already_managed) return '已由 ArgoCD 纳管'
  if (d.owner_referenced) return '被其它资源（ownerReferences）管理'
  if (d.matched_template === '') return '未匹配到通用模板，无法反推接管'
  return ''
}

interface ExecuteFormValues {
  auto_sync: boolean
  overwrite: boolean
  create_mr: boolean
}

export default function TakeoverPage() {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canTakeover = hasPerm(user, permissions, PERM.DeploymentsCreate)

  const [envId, setEnvId] = useState<string>()
  const [selectedNames, setSelectedNames] = useState<Key[]>([])
  const [executeTarget, setExecuteTarget] = useState<string[]>() // 待确认接管的名单
  const [executeForm] = Form.useForm<ExecuteFormValues>()

  const { data: environments, isLoading: envLoading } = useQuery({
    queryKey: ['environments-active'],
    queryFn: () => listEnvironments({ is_active: true }),
  })

  const scanMutation = useMutation({
    mutationFn: () => scanTakeoverDeployments(envId!),
    onSuccess: () => setSelectedNames([]),
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const executeMutation = useMutation({
    mutationFn: ({ names, opts }: { names: string[]; opts: ExecuteFormValues }) =>
      executeTakeover(envId!, names, {
        auto_sync: opts.auto_sync,
        create_mr: opts.create_mr,
        commit_message: '',
        overwrite: opts.overwrite,
      }),
    onSuccess: (result) => {
      message.success(`接管任务已创建（共 ${result.total} 个应用）`)
      setExecuteTarget(undefined)
      navigate(`/takeover/tasks/${result.task_id}`)
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const deployments = useMemo(() => scanMutation.data?.deployments ?? [], [scanMutation.data])
  const selectable = useMemo(() => deployments.filter(isSelectable), [deployments])
  const selectedRows = useMemo(
    () => deployments.filter((d) => selectedNames.includes(d.name)),
    [deployments, selectedNames],
  )

  const openExecute = (names: string[]) => {
    if (names.length === 0) return
    setExecuteTarget(names)
  }

  const goPreview = () => {
    const names = selectedRows.map((d) => d.name)
    if (names.length === 0) return
    const params = new URLSearchParams({ env_id: envId!, apps: names.join(',') })
    navigate(`/takeover/preview?${params.toString()}`)
  }

  const columns: ColumnsType<ScannedDeployment> = [
    {
      title: '应用名',
      dataIndex: 'name',
      width: '20%',
      render: (v: string, record) =>
        isSelectable(record) ? (
          v
        ) : (
          <Tooltip title={blockReason(record)}>
            <span style={{ color: 'rgba(0,0,0,0.45)' }}>{v}</span>
          </Tooltip>
        ),
    },
    { title: '命名空间', dataIndex: 'namespace', width: '14%' },
    {
      title: '镜像版本',
      dataIndex: 'image',
      width: '24%',
      ellipsis: true,
      render: (v: string) => (
        <Typography.Text copyable={{ text: v }} style={{ fontSize: 12 }}>
          {v}
        </Typography.Text>
      ),
    },
    {
      title: '匹配模板',
      dataIndex: 'matched_template',
      width: '14%',
      render: (v: string) =>
        v ? <Tag color="blue">{v}</Tag> : <Tag>未匹配</Tag>,
    },
    {
      title: '置信度',
      dataIndex: 'confidence',
      width: '10%',
      render: (v: number, record) => {
        if (!record.matched_template) return '-'
        const pct = Math.round(v * 100)
        const color = pct >= 80 ? 'green' : pct >= 60 ? 'orange' : 'red'
        return <Tag color={color}>{pct}%</Tag>
      },
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: '18%',
      render: (_: string, record) => {
        if (record.already_managed) return <Tag color="success">已纳管</Tag>
        if (record.owner_referenced) return <Tag color="warning">被管理</Tag>
        return <Tag color="processing">可接管</Tag>
      },
    },
  ]

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Typography.Title level={4} style={{ marginBottom: 0 }}>
        接管存量应用
      </Typography.Title>

      <Card>
        <Space wrap>
          <Select
            showSearch
            optionFilterProp="label"
            style={{ width: 280 }}
            placeholder="选择环境"
            loading={envLoading}
            value={envId}
            onChange={(v) => {
              setEnvId(v)
              scanMutation.reset()
              setSelectedNames([])
            }}
            options={(environments ?? []).map((e) => ({ label: e.name, value: e.id }))}
          />
          <Button
            type="primary"
            icon={<ScanOutlined />}
            loading={scanMutation.isPending}
            disabled={!envId}
            onClick={() => scanMutation.mutate()}
          >
            扫描
          </Button>
        </Space>
        {scanMutation.isError ? (
          <Alert
            style={{ marginTop: 12 }}
            type="error"
            showIcon
            message="扫描失败"
            description={extractErrorMessage(scanMutation.error)}
          />
        ) : null}
      </Card>

      {scanMutation.isSuccess ? (
        <Card
          title={`扫描结果（${deployments.length} 个 Deployment，${selectable.length} 个可接管）`}
          extra={
            canTakeover && (
              <Space>
                <Button
                  disabled={selectedRows.length === 0}
                  onClick={goPreview}
                >
                  预览反推结果
                </Button>
                <Button
                  type="primary"
                  disabled={selectedRows.length === 0}
                  onClick={() => openExecute(selectedRows.map((d) => d.name))}
                >
                  批量接管
                </Button>
              </Space>
            )
          }
        >
          {deployments.length === 0 ? (
            <EmptyState description="当前环境没有可接管的 Deployment" />
          ) : (
            <Table<ScannedDeployment>
              rowKey="name"
              size="middle"
              loading={scanMutation.isPending}
              columns={columns}
              dataSource={deployments}
              pagination={{ pageSize: PAGE_SIZE, showSizeChanger: false }}
              rowSelection={{
                selectedRowKeys: selectedNames,
                onChange: setSelectedNames,
                getCheckboxProps: (record) => ({
                  disabled: !isSelectable(record) || !canTakeover,
                }),
              }}
            />
          )}
        </Card>
      ) : null}

      <Modal
        title={`确认接管（${executeTarget?.length ?? 0} 个应用）`}
        open={!!executeTarget}
        confirmLoading={executeMutation.isPending}
        okText="开始接管"
        cancelText="取消"
        onOk={() =>
          executeForm
            .validateFields()
            .then((opts) => executeMutation.mutate({ names: executeTarget!, opts }))
            .catch(() => undefined)
        }
        onCancel={() => setExecuteTarget(undefined)}
      >
        <Typography.Paragraph type="secondary" style={{ fontSize: 13 }}>
          将反推 values → 渲染验证 → 写入模板仓 → 创建 ArgoCD Application。
          集群中的存量 Deployment 保持不变。
        </Typography.Paragraph>
        <Typography.Paragraph style={{ fontSize: 13 }}>
          <Typography.Text strong>接管列表：</Typography.Text>
          <Typography.Paragraph code style={{ marginTop: 4, marginBottom: 0 }}>
            {(executeTarget ?? []).join('、')}
          </Typography.Paragraph>
        </Typography.Paragraph>
        <Form form={executeForm} layout="vertical" initialValues={{ auto_sync: true, overwrite: false, create_mr: false }}>
          <Form.Item name="auto_sync" valuePropName="checked" style={{ marginBottom: 8 }}>
            <Checkbox>创建后自动同步（ArgoCD auto-sync）</Checkbox>
          </Form.Item>
          <Form.Item name="overwrite" valuePropName="checked" style={{ marginBottom: 8 }}>
            <Checkbox>模板文件已存在时允许覆盖</Checkbox>
          </Form.Item>
          <Form.Item name="create_mr" valuePropName="checked" style={{ marginBottom: 0 }}>
            <Checkbox>以 MR 方式写入模板仓</Checkbox>
          </Form.Item>
        </Form>
        {executeMutation.isError ? (
          <Alert
            style={{ marginTop: 12 }}
            type="error"
            showIcon
            message={extractErrorMessage(executeMutation.error)}
          />
        ) : null}
      </Modal>
    </Space>
  )
}
