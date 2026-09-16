import { useCallback, useEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  CaretRightOutlined,
  DownOutlined,
  EditOutlined,
  ReloadOutlined,
  RocketOutlined,
  FileTextOutlined,
} from '@ant-design/icons'
import {
  Button,
  Card,
  Descriptions,
  Drawer,
  Form,
  Input,
  Modal,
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
  getApplicationPipeline,
  getPipelineRunLogs,
  listPipelineRuns,
  triggerPipelineBuild,
  upsertApplicationPipeline,
} from '../../api/pipelines'
import { extractErrorMessage } from '../../api/client'
import { useAuthStore } from '../../stores/authStore'
import { PERM, hasPerm } from '../../auth/permissions'
import LogViewer from '../LogViewer'
import { formatDuration } from '../../utils/format'
import StatusTag from '../StatusTag'
import type { PipelineRun, PipelineRunStatus } from '../../types/pipeline'

const runStatusMeta: Record<PipelineRunStatus, { color: string; text: string }> = {
  pending: { color: 'default', text: '排队中' },
  running: { color: 'processing', text: '构建中' },
  success: { color: 'success', text: '成功' },
  failed: { color: 'error', text: '失败' },
  aborted: { color: 'warning', text: '已中止' },
}

interface ParamPair {
  key: string
  value: string
}

function pairsToRecord(pairs: ParamPair[] | undefined): Record<string, string> {
  const out: Record<string, string> = {}
  for (const pair of pairs ?? []) {
    if (pair.key?.trim()) out[pair.key.trim()] = pair.value ?? ''
  }
  return out
}

function recordToPairs(record: Record<string, string> | undefined): ParamPair[] {
  return Object.entries(record ?? {}).map(([key, value]) => ({ key, value }))
}

interface PipelineFormValues {
  jenkins_job_name: string
  params: ParamPair[]
  auto_trigger: boolean
}

interface TriggerFormValues {
  params: ParamPair[]
}

interface PipelinePanelProps {
  applicationId: string
  applicationName?: string
}

export default function PipelinePanel({ applicationId, applicationName }: PipelinePanelProps) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canManage = hasPerm(user, permissions, PERM.PipelinesConfigure)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)

  // 构建成功 → 部署控制台并预填该应用：打通 CI→CD 链路（镜像 Tag 仍需人工选择）
  const deployThis = () => {
    navigate(`/deployments?application=${applicationId}`)
  }

  const [configOpen, setConfigOpen] = useState(false)
  const [triggerOpen, setTriggerOpen] = useState(false)
  const [logsRun, setLogsRun] = useState<PipelineRun | null>(null)
  const [highlightRunId, setHighlightRunId] = useState<string | null>(null)

  const [configForm] = Form.useForm<PipelineFormValues>()
  const [triggerForm] = Form.useForm<TriggerFormValues>()

  const pipelineQuery = useQuery({
    queryKey: ['pipeline', applicationId],
    queryFn: () => getApplicationPipeline(applicationId),
    retry: false,
  })
  const pipeline = pipelineQuery.data

  const runsQuery = useQuery({
    queryKey: ['pipeline-runs', applicationId, pipeline?.id],
    queryFn: () => listPipelineRuns({ pipeline_id: pipeline!.id, page: 1, page_size: 20 }),
    enabled: !!pipeline,
    refetchInterval: (query) => {
      const items = query.state.data?.items ?? []
      const hasActive = items.some((r) => r.status === 'pending' || r.status === 'running')
      return hasActive ? 3000 : false
    },
  })

  const saveMutation = useMutation({
    mutationFn: (values: PipelineFormValues) =>
      upsertApplicationPipeline(applicationId, {
        jenkins_job_name: values.jenkins_job_name,
        jenkins_params: pairsToRecord(values.params),
        auto_trigger: values.auto_trigger ?? false,
      }),
    onSuccess: async () => {
      message.success('流水线配置已保存')
      setConfigOpen(false)
      await queryClient.invalidateQueries({ queryKey: ['pipeline', applicationId] })
      await queryClient.invalidateQueries({ queryKey: ['pipeline-runs'] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const triggerMutation = useMutation({
    mutationFn: (values: TriggerFormValues) =>
      triggerPipelineBuild(pipeline!.id, pairsToRecord(values.params)),
    onSuccess: async (run) => {
      message.success('构建已触发')
      setTriggerOpen(false)
      setHighlightRunId(run.id)
      window.setTimeout(() => setHighlightRunId(null), 30000)
      await queryClient.invalidateQueries({ queryKey: ['pipeline-runs'] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const openConfig = () => {
    configForm.setFieldsValue({
      jenkins_job_name: pipeline?.jenkins_job_name ?? '',
      params: recordToPairs(pipeline?.jenkins_params),
      auto_trigger: pipeline?.auto_trigger ?? false,
    })
    setConfigOpen(true)
  }

  const openTrigger = () => {
    triggerForm.setFieldsValue({ params: [] })
    setTriggerOpen(true)
  }

  const columns: ColumnsType<PipelineRun> = [
    {
      title: '触发时间',
      dataIndex: 'created_at',
      width: 165,
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm:ss'),
    },
    { title: '构建号', dataIndex: 'jenkins_build_id', width: 80, align: 'center' },
    { title: '触发人', dataIndex: 'triggered_by', width: 110 },
    {
      title: '参数',
      dataIndex: 'parameters',
      ellipsis: true,
      render: (params: Record<string, string>) => {
        const entries = Object.entries(params ?? {})
        if (entries.length === 0) return '-'
        const text = entries.map(([k, v]) => `${k}=${v}`).join(' ')
        return (
          <Typography.Text code style={{ fontSize: 12 }}>
            {text}
          </Typography.Text>
        )
      },
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 100,
      render: (s: PipelineRunStatus) => <StatusTag status={s} />,
    },
    {
      title: '耗时',
      dataIndex: 'duration_seconds',
      width: 90,
      render: (v: number | null) => formatDuration(v),
    },
    {
      title: '操作',
      key: 'actions',
      width: 190,
      render: (_, record) => (
        <Space size={4}>
          <Button
            size="small"
            icon={<FileTextOutlined />}
            onClick={() => setLogsRun(record)}
          >
            日志
          </Button>
          {canDeploy && record.status === 'success' && (
            <Tooltip title="已构建产物可交付：前往部署控制台">
              <Button
                size="small"
                type="primary"
                ghost
                icon={<RocketOutlined />}
                onClick={deployThis}
              >
                部署
              </Button>
            </Tooltip>
          )}
        </Space>
      ),
    },
  ]

  return (
    <Card
      title={`流水线${applicationName ? ` · ${applicationName}` : ''}`}
      extra={
        <Space>
          <Button icon={<ReloadOutlined />} onClick={() => {
            void queryClient.invalidateQueries({ queryKey: ['pipeline-runs'] })
            void pipelineQuery.refetch()
          }} />
          {pipeline && canManage && (
            <Button icon={<EditOutlined />} onClick={openConfig}>
              修改配置
            </Button>
          )}
          {pipeline && (
            <Button type="primary" icon={<CaretRightOutlined />} onClick={openTrigger}>
              立即构建
            </Button>
          )}
          {!pipeline && canManage && (
            <Button type="primary" icon={<EditOutlined />} onClick={openConfig}>
              配置流水线
            </Button>
          )}
        </Space>
      }
    >
      {pipelineQuery.isLoading ? null : pipeline ? (
        <>
          <Descriptions
            bordered
            size="small"
            column={{ xs: 1, sm: 2, md: 3 }}
            style={{ marginBottom: 16 }}
          >
            <Descriptions.Item label="Jenkins Job">
              <Typography.Text code>{pipeline.jenkins_job_name}</Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label="默认参数">
              {Object.entries(pipeline.jenkins_params ?? {}).length === 0
                ? '-'
                : Object.entries(pipeline.jenkins_params)
                    .map(([k, v]) => `${k}=${v}`)
                    .join(' ')}
            </Descriptions.Item>
            <Descriptions.Item label="自动触发">
              {pipeline.auto_trigger ? (
                <Tag color="success">Git push 自动构建</Tag>
              ) : (
                <Tag>仅手动触发</Tag>
              )}
            </Descriptions.Item>
          </Descriptions>
          <Table<PipelineRun>
            rowKey="id"
            size="middle"
            columns={columns}
            dataSource={runsQuery.data?.items ?? []}
            loading={runsQuery.isFetching && !runsQuery.data}
            rowClassName={(r) => (r.id === highlightRunId ? 'pipeline-row-highlight' : '')}
            pagination={{
              pageSize: 20,
              hideOnSinglePage: true,
              showTotal: (t) => `共 ${t} 次构建`,
            }}
            locale={{ emptyText: '暂无构建记录' }}
          />
        </>
      ) : (
        <Typography.Text type="secondary">
          该应用尚未配置流水线{canManage ? '，点击右上角「配置流水线」关联 Jenkins Job' : '，请联系管理员配置'}
        </Typography.Text>
      )}

      <style>{`
        .pipeline-row-highlight > td {
          background-color: rgba(82, 196, 26, 0.15) !important;
        }
        .pipeline-row-highlight:hover > td {
          background-color: rgba(82, 196, 26, 0.25) !important;
        }
      `}</style>

      <Modal
        title={pipeline ? '修改流水线配置' : '配置流水线'}
        open={configOpen}
        onCancel={() => setConfigOpen(false)}
        onOk={() => configForm.submit()}
        confirmLoading={saveMutation.isPending}
        okText="保存"
        cancelText="取消"
        destroyOnClose
        width={560}
      >
        <Form<PipelineFormValues>
          form={configForm}
          layout="vertical"
          initialValues={{ auto_trigger: false }}
          onFinish={(values) => saveMutation.mutate(values)}
        >
          <Form.Item
            name="jenkins_job_name"
            label="Jenkins Job 名"
            rules={[{ required: true, message: 'Jenkins Job 名不能为空' }]}
            extra="支持文件夹路径，如 team/user-service"
          >
            <Input placeholder="user-service/build" />
          </Form.Item>
          <Form.Item label="默认构建参数" style={{ marginBottom: 0 }}>
            <Form.List name="params">
              {(fields, { add, remove }) => (
                <>
                  {fields.map((field) => (
                    <Space key={field.key} style={{ display: 'flex', marginBottom: 8 }} align="baseline">
                      <Form.Item name={[field.name, 'key']} noStyle>
                        <Input placeholder="参数名，如 BRANCH" style={{ width: 180 }} />
                      </Form.Item>
                      <Form.Item name={[field.name, 'value']} noStyle>
                        <Input placeholder="值，如 main" style={{ width: 220 }} />
                      </Form.Item>
                      <Button type="text" danger onClick={() => remove(field.name)}>
                        删除
                      </Button>
                    </Space>
                  ))}
                  <Button type="dashed" block icon={<DownOutlined />} onClick={() => add({ key: '', value: '' })}>
                    添加参数
                  </Button>
                </>
              )}
            </Form.List>
          </Form.Item>
          <Form.Item
            name="auto_trigger"
            label="Git push 自动触发"
            valuePropName="checked"
            extra="开启后，代码推送到匹配的仓库时自动触发构建（需平台配置 Git Webhook）"
          >
            <Switch />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title="触发构建"
        open={triggerOpen}
        onCancel={() => setTriggerOpen(false)}
        onOk={() => triggerForm.submit()}
        confirmLoading={triggerMutation.isPending}
        okText="触发"
        cancelText="取消"
        destroyOnClose
        width={560}
      >
        <p style={{ color: 'rgba(0,0,0,0.45)' }}>
          留空的参数将使用流水线默认值：{pipeline ? JSON.stringify(pipeline.jenkins_params ?? {}) : '-'}
        </p>
        <Form<TriggerFormValues> form={triggerForm} layout="vertical" onFinish={(values) => triggerMutation.mutate(values)}>
          <Form.Item label="覆盖参数" style={{ marginBottom: 0 }}>
            <Form.List name="params">
              {(fields, { add, remove }) => (
                <>
                  {fields.map((field) => (
                    <Space key={field.key} style={{ display: 'flex', marginBottom: 8 }} align="baseline">
                      <Form.Item name={[field.name, 'key']} noStyle>
                        <Input placeholder="参数名" style={{ width: 180 }} />
                      </Form.Item>
                      <Form.Item name={[field.name, 'value']} noStyle>
                        <Input placeholder="值" style={{ width: 220 }} />
                      </Form.Item>
                      <Button type="text" danger onClick={() => remove(field.name)}>
                        删除
                      </Button>
                    </Space>
                  ))}
                  <Button type="dashed" block icon={<DownOutlined />} onClick={() => add({ key: '', value: '' })}>
                    添加参数
                  </Button>
                </>
              )}
            </Form.List>
          </Form.Item>
        </Form>
      </Modal>

      {logsRun && (
        <BuildLogDrawer
          run={logsRun}
          onClose={() => setLogsRun(null)}
          onRunUpdate={(updated) => {
            void queryClient.invalidateQueries({ queryKey: ['pipeline-runs'] })
            if (updated.status !== logsRun.status) {
              setLogsRun({ ...logsRun, ...updated })
            }
          }}
        />
      )}
    </Card>
  )
}

interface BuildLogDrawerProps {
  run: PipelineRun
  onClose: () => void
  onRunUpdate: (run: PipelineRun) => void
}

export function BuildLogDrawer({ run, onClose, onRunUpdate }: BuildLogDrawerProps) {
  const [lines, setLines] = useState<string[]>([])
  const [status, setStatus] = useState<PipelineRunStatus>(run.status)
  const offsetRef = useRef(0)
  const pollingRef = useRef(false)

  const isActiveRun = status === 'pending' || status === 'running'

  const poll = useCallback(async () => {
    if (pollingRef.current) return
    pollingRef.current = true
    try {
      const result = await getPipelineRunLogs(run.id, offsetRef.current)
      if (result.lines.length > 0) {
        setLines((prev) => [...prev, ...result.lines])
        offsetRef.current = result.next
      }
      if (result.status !== status) {
        setStatus(result.status)
        onRunUpdate({ ...run, status: result.status })
      }
    } catch {
      // 网络抖动时保留现有内容，下一轮继续
    } finally {
      pollingRef.current = false
    }
  }, [run, status, onRunUpdate])

  useEffect(() => {
    offsetRef.current = 0
    setLines([])
    setStatus(run.status)
    void poll()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [run.id])

  useEffect(() => {
    if (!isActiveRun) return
    const timer = window.setInterval(() => void poll(), 2000)
    return () => window.clearInterval(timer)
  }, [isActiveRun, poll])

  const meta = runStatusMeta[status] ?? { color: 'default', text: status }

  return (
    <Drawer
      title={
        <Space>
          <span>构建日志 · #{run.jenkins_build_id || '-'}</span>
          <Tag color={meta.color}>{meta.text}</Tag>
          {!isActiveRun && <span style={{ fontSize: 12, color: 'rgba(0,0,0,0.45)' }}>已结束（日志快照）</span>}
          {isActiveRun && <span style={{ fontSize: 12, color: 'rgba(0,0,0,0.45)' }}>每 2s 自动刷新</span>}
        </Space>
      }
      open
      onClose={onClose}
      width={720}
      destroyOnClose
    >
      <LogViewer lines={lines} height="calc(100vh - 160px)" />
    </Drawer>
  )
}
