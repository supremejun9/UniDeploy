import ResizableTable from '../ui/ResizableTable'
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
  Alert,
  Button,
  Card,
  Descriptions,
  Drawer,
  Form,
  Input,
  Modal,
  Select,
  Space,
  Switch,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import {
  getApplicationPipeline,
  extractTriggerFailure,
  getPipelineRunLogs,
  getPipelineRunStatus,
  listPipelineRuns,
  triggerPipelineBuild,
  upsertApplicationPipeline,
} from '../../api/pipelines'
import { listApplicationGitRefs } from '../../api/applications'
import type { ApplicationGitRefs } from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import { useAuthStore } from '../../stores/authStore'
import { PERM, hasPerm } from '../../auth/permissions'
import LogViewer from '../LogViewer'
import PipelineStages from './PipelineStages'
import { formatDuration } from '../../utils/format'
import StatusTag from '../StatusTag'
import StatusPill from '../ui/StatusPill'
import type { PillTone } from '../ui/StatusPill'
import type { PipelineRun, PipelineRunStatus } from '../../types/pipeline'

const runStatusTone: Record<PipelineRunStatus, PillTone> = {
  pending: 'neutral',
  running: 'running',
  success: 'success',
  failed: 'error',
  aborted: 'warning',
}

const runStatusText: Record<PipelineRunStatus, string> = {
  pending: '排队中',
  running: '构建中',
  success: '成功',
  failed: '失败',
  aborted: '已中止',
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
  /** 分支 / Tag 选择：非空时自动以 TAG 参数传给 Jenkins */
  branch_tag?: string
  params: ParamPair[]
}

// 分支/Tag 下拉选项：Tag 与分支分组展示，同名条目以 Tag 优先（构建场景更常用）
function buildGitRefGroups(refs: ApplicationGitRefs | undefined) {
  const groups: { label: string; title: string; options: { value: string; label: string }[] }[] = [
    { label: 'Tag', title: 'Tag', options: [] },
    { label: '分支', title: '分支', options: [] },
  ]
  const seen = new Set<string>()
  for (const tag of refs?.tags ?? []) {
    if (tag && !seen.has(tag)) {
      seen.add(tag)
      groups[0].options.push({ value: tag, label: tag })
    }
  }
  for (const branch of refs?.branches ?? []) {
    if (branch && !seen.has(branch)) {
      seen.add(branch)
      groups[1].options.push({ value: branch, label: branch })
    }
  }
  return groups.filter((g) => g.options.length > 0)
}

interface PipelinePanelProps {
  applicationId: string
  applicationName?: string
  onDeploy?: () => void
}

export default function PipelinePanel({ applicationId, applicationName, onDeploy }: PipelinePanelProps) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canManage = hasPerm(user, permissions, PERM.PipelinesConfigure)
  const canTrigger = hasPerm(user, permissions, PERM.PipelinesTrigger)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)

  // 构建成功 → 部署控制台并预填该应用：打通 CI→CD 链路（镜像 Tag 仍需人工选择）
  const deployThis = () => {
    if (onDeploy) onDeploy()
    else navigate(`/deployments?application=${applicationId}`)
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
      // 构建执行中兜底轮询；终态由 SSE pipeline.updated 驱动（useSSEInvalidation）
      return hasActive ? 60000 : false
    },
  })

  // 分支/Tag 下拉数据源：弹窗打开时读取应用源码仓分支与 Tag 列表
  const gitRefsQuery = useQuery({
    queryKey: ['application-git-refs', applicationId],
    queryFn: () => listApplicationGitRefs(applicationId),
    enabled: triggerOpen && !!applicationId,
    retry: false,
  })
  const gitRefGroups = buildGitRefGroups(gitRefsQuery.data)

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
    mutationFn: (values: TriggerFormValues) => {
      const params = pairsToRecord(values.params)
      // 分支/Tag 下拉选择后自动以 TAG 参数传给 Jenkins，无需手动添加参数
      if (values.branch_tag) params.TAG = values.branch_tag
      return triggerPipelineBuild(pipeline!.id, params)
    },
    onSuccess: async (run) => {
      message.success('构建已触发')
      setTriggerOpen(false)
      setLogsRun(run)
      setHighlightRunId(run.id)
      window.setTimeout(() => setHighlightRunId(null), 30000)
      await queryClient.invalidateQueries({ queryKey: ['pipeline-runs'] })
    },
    onError: async (error) => {
      // 触发失败：展示简短原因，并凭 run_id 直接打开对应失败记录
      const failure = extractTriggerFailure(error)
      if (failure) {
        message.error(
          `${extractErrorMessage(error)}（点击日志可查看原因，追踪编号 ${failure.request_id ?? '-'}）`,
          6,
        )
        setTriggerOpen(false)
        setHighlightRunId(failure.run_id)
        window.setTimeout(() => setHighlightRunId(null), 30000)
        setLogsRun({
          id: failure.run_id,
          pipeline_id: pipeline?.id ?? '',
          jenkins_build_id: 0,
          status: 'failed',
          triggered_by: user?.username ?? '',
          parameters: pairsToRecord(triggerForm.getFieldValue('params') as ParamPair[]),
          started_at: null,
          finished_at: new Date().toISOString(),
          duration_seconds: null,
          failure_detail: failure.failure_detail ?? null,
          created_at: new Date().toISOString(),
        })
        await queryClient.invalidateQueries({ queryKey: ['pipeline-runs'] })
        return
      }
      message.error(extractErrorMessage(error))
    },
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
    triggerForm.setFieldsValue({ params: [], branch_tag: undefined })
    setTriggerOpen(true)
  }

  const columns: ColumnsType<PipelineRun> = [
    {
      title: '触发时间',
      dataIndex: 'created_at',
      width: 165,
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm:ss'),
    },
    {
      title: '构建号',
      dataIndex: 'jenkins_build_id',
      width: 100,
      align: 'center',
      render: (v: number, record) => <Button type="link" onClick={() => setLogsRun(record)}>{v > 0 ? `#${v}` : '未创建构建'}</Button>,
    },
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
      fixed: 'right' as const,
      width: 190,
      render: (_, record) => (
        <Space size={4}>
          <Button
            size="small"
            icon={<FileTextOutlined />}
            onClick={() => setLogsRun(record)}
          >
            阶段 / 日志
          </Button>
          {canDeploy && record.status === 'success' && (
            <Tooltip title={onDeploy ? '前往部署模板，通过 GitOps 发布镜像' : '已构建产物可交付：前往部署控制台'}>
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
          {pipeline && canTrigger && (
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
                <StatusPill tone="success">Git push 自动构建</StatusPill>
              ) : (
                <StatusPill tone="neutral">仅手动触发</StatusPill>
              )}
            </Descriptions.Item>
          </Descriptions>
          <ResizableTable<PipelineRun>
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
        <p style={{ color: 'var(--ud-text-tertiary)' }}>
          选择分支/Tag 后自动以 TAG 参数传给 Jenkins；留空的参数将使用流水线默认值：
          {pipeline ? JSON.stringify(pipeline.jenkins_params ?? {}) : '-'}
        </p>
        <Form<TriggerFormValues> form={triggerForm} layout="vertical" onFinish={(values) => triggerMutation.mutate(values)}>
          <Form.Item
            name="branch_tag"
            label="分支 / Tag"
            extra={
              gitRefsQuery.isError
                ? `分支/Tag 列表读取失败：${extractErrorMessage(gitRefsQuery.error)}；可在下方手动添加 TAG 参数`
                : '从源码仓库分支与 Tag 中选择，选中值自动作为 TAG 构建参数'
            }
          >
            <Select
              showSearch
              allowClear
              optionFilterProp="label"
              loading={gitRefsQuery.isFetching}
              placeholder={gitRefsQuery.isFetching ? '正在读取分支/Tag 列表' : '选择分支或 Tag（可选）'}
              options={gitRefGroups}
              notFoundContent={gitRefsQuery.isFetching ? '加载中' : '暂无可选分支/Tag'}
            />
          </Form.Item>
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
          key={logsRun.id}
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

// 与后端 FailureDetail.FormatLines 同构：诊断行本地即时渲染，轮询返回后覆盖
function formatFailureLines(
  detail: NonNullable<PipelineRun['failure_detail']>,
  runId: string,
): string[] {
  const lines: string[] = []
  const push = (prefix: string, value?: string) => {
    if (value) lines.push(`${prefix} ${value}`)
  }
  push('[失败原因]', detail.summary)
  push('[失败阶段]', detail.stage)
  push('[原因来源]', detail.source === 'jenkins' ? 'Jenkins 原文' : '平台推断')
  if (detail.method && detail.path) push('[请求信息]', `${detail.method} ${detail.path}`)
  if (detail.upstream_status) push('[返回状态]', `HTTP ${detail.upstream_status}`)
  if (detail.source === 'jenkins') push('[Jenkins 原因]', detail.evidence)
  else push('[推断原因]', detail.evidence)
  push('[处理建议]', detail.suggestion)
  push('[追踪编号]', `request_id=${detail.request_id ?? '-'} run_id=${runId}`)
  return lines
}

export function BuildLogDrawer({ run, onClose, onRunUpdate }: BuildLogDrawerProps) {
  const runQuery = useQuery({
    queryKey: ['pipeline-run-detail', run.id],
    queryFn: () => getPipelineRunStatus(run.id),
    refetchInterval: (query) => {
      const status = query.state.data?.status ?? run.status
      return status === 'pending' || status === 'running' ? 3000 : false
    },
    retry: false,
  })
  const currentRun = runQuery.data ?? run
  const [lines, setLines] = useState<string[]>([])
  const [status, setStatus] = useState<PipelineRunStatus>(run.status)
  // 诊断信息与引擎日志分开存放：不进字节偏移轮询，避免重复或漏行
  const [diagnostics, setDiagnostics] = useState<string[]>([])
  const [fetchError, setFetchError] = useState<string>('')
  const offsetRef = useRef(0)
  const pollingRef = useRef(false)

  const isActiveRun = currentRun.status === 'pending' || currentRun.status === 'running'

  const poll = useCallback(async () => {
    if (pollingRef.current) return
    pollingRef.current = true
    try {
      const result = await getPipelineRunLogs(run.id, offsetRef.current)
      if (result.diagnostics && result.diagnostics.length > 0) {
        setDiagnostics(result.diagnostics)
      }
      setFetchError(result.log_fetch_error ?? '')
      if (result.lines.length > 0) {
        setLines((prev) => [...prev, ...result.lines])
        offsetRef.current = result.next
      }
      if (result.status !== status) {
        setStatus(result.status)
        onRunUpdate({ ...run, status: result.status })
      }
    } catch (error) {
      setFetchError(extractErrorMessage(error))
    } finally {
      pollingRef.current = false
    }
  }, [run, status, onRunUpdate])

  useEffect(() => {
    offsetRef.current = 0
    setLines([])
    setDiagnostics(run.failure_detail ? formatFailureLines(run.failure_detail, run.id) : [])
    setStatus(run.status)
    void poll()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [run.id])

  useEffect(() => {
    if (!isActiveRun) return
    const timer = window.setInterval(() => void poll(), 2000)
    return () => window.clearInterval(timer)
  }, [isActiveRun, poll])

  useEffect(() => {
    if (!isActiveRun) void poll()
    // 终态到达时补取最后一段日志。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [isActiveRun])

  const meta = runStatusTone[currentRun.status]
  const detail = currentRun.failure_detail
  // 复制全部：失败诊断 + 追踪编号 + 构建日志
  const copyText = [...diagnostics, ...lines].join('\n')

  return (
    <Drawer
      className="ud-build-log-drawer"
      title={
        <Space>
          <span>构建详情 · {currentRun.jenkins_build_id > 0 ? `#${currentRun.jenkins_build_id}` : '未创建构建'}</span>
          <StatusPill tone={meta} pulsing={meta === 'running'}>
            {runStatusText[currentRun.status]}
          </StatusPill>
          {!isActiveRun && <span style={{ fontSize: 12, color: 'var(--ud-text-tertiary)' }}>已结束（日志快照）</span>}
          {isActiveRun && <span style={{ fontSize: 12, color: 'var(--ud-text-tertiary)' }}>每 2s 自动刷新</span>}
        </Space>
      }
      open
      onClose={onClose}
      width="min(1100px, 95vw)"
      destroyOnClose
    >
      {runQuery.isError && <Alert type="warning" message={extractErrorMessage(runQuery.error)} />}
      <PipelineStages key={run.id} runId={run.id} active={isActiveRun} hasBuild={currentRun.jenkins_build_id > 0} />
      <Typography.Title level={5}>完整构建日志</Typography.Title>
      {detail && (
        <Alert
          type="error"
          showIcon
          style={{ marginBottom: 12 }}
          message={detail.summary || '构建失败'}
          description={
            <Space direction="vertical" size={2}>
              <span>失败阶段：{detail.stage}</span>
              <span>
                原因来源：{detail.source === 'jenkins' ? 'Jenkins 原文' : '平台推断'}
                {detail.upstream_status ? `（HTTP ${detail.upstream_status}）` : ''}
                {detail.method && detail.path ? ` · ${detail.method} ${detail.path}` : ''}
              </span>
              {detail.suggestion && <span>建议：{detail.suggestion}</span>}
              {detail.request_id && <span style={{ fontSize: 12 }}>追踪编号：request_id={detail.request_id} run_id={run.id}</span>}
            </Space>
          }
        />
      )}
      {fetchError && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 12 }}
          message={`拉取构建日志失败：${fetchError}`}
        />
      )}
      {diagnostics.length > 0 && (
        <pre
          style={{
            background: 'color-mix(in srgb, var(--ud-error) 6%, transparent)',
            border: '1px solid color-mix(in srgb, var(--ud-error) 25%, transparent)',
            borderRadius: 6,
            padding: '8px 12px',
            fontSize: 12,
            whiteSpace: 'pre-wrap',
            wordBreak: 'break-all',
            marginBottom: 12,
          }}
        >
          {diagnostics.join('\n')}
        </pre>
      )}
      <LogViewer lines={lines} copyText={copyText} height="calc(100vh - 160px)" />
    </Drawer>
  )
}
