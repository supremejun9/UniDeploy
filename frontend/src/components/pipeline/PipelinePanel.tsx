import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useNavigate } from 'react-router-dom'
import axios from 'axios'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  CaretRightOutlined,
  EditOutlined,
  MoreOutlined,
  PartitionOutlined,
  ReloadOutlined,
  RocketOutlined,
  RedoOutlined,
  FileTextOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Dropdown,
  Form,
  Modal,
  Skeleton,
  Space,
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
  extractPostScanConflict,
  extractTriggerFailure,
  listPipelineNodes,
  listPipelineRuns,
  triggerPipelineBuild,
  upsertApplicationPipeline,
} from '../../api/pipelines'
import { listApplicationGitRefs } from '../../api/applications'
import { listEnvironments } from '../../api/environments'
import { queryKeys } from '../../api/queryKeys'
import { listBaseImageOptions, listBuildCredentialOptions } from '../../api/settings'
import { toUniqueBaseImageSelectOptions } from '../../utils/baseImageOptions'
import { extractErrorMessage } from '../../api/client'
import { isOpsOrAdminUser } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import {
  clampScanPrefsByPolicy,
  clearPipelineScanPrefs,
  defaultPipelineScanPrefs,
  loadPipelineScanPrefs,
  savePipelineScanPrefs,
} from './scanPrefsStorage'
import { PERM, hasPerm } from '../../auth/permissions'
import { formatDuration } from '../../utils/format'
import { radius, ui } from '../../theme/tokens'
import StatusTag from '../StatusTag'
import { BUILD_STATUS_TEXT } from '../ui/statusMeta'
import StatusPill from '../ui/StatusPill'
import EmptyState from '../EmptyState'
import type { Pipeline, PipelineRun, PipelineRunStatus } from '../../types/pipeline'
import { pairsToRecord, recordToPairs, type ParamPair } from './panelParamUtils'
import PipelineConfigModal, { type PipelineFormValues } from './PipelineConfigModal'
import TriggerBuildModal, { type TriggerFormValues } from './TriggerBuildModal'
import BuildLogDrawer from './BuildLogDrawer'
import { computeTopologicalLayers } from './editor/topologicalFlow'

export { BuildLogDrawer }

/** 构建历史每页条数（服务端分页，与后端 page_size 一致） */
const RUN_PAGE_SIZE = 20

/** 后端 404 表示应用未配置流水线，属正常业务空态而非加载错误 */
function isNotFound(error: unknown): boolean {
  return axios.isAxiosError(error) && error.response?.status === 404
}

/** 触发规则栏：左键值对 + 右对齐触发方式胶囊；DAG 引擎无 Jenkins Job 字段，保持规范四列 */
function RulesBar({ pipeline }: { pipeline: Pipeline }) {
  const entries = Object.entries(pipeline.jenkins_params ?? {})
  const pairs: { label: string; value: ReactNode }[] = []
  if (pipeline.provider !== 'dag') {
    pairs.push({
      label: 'Jenkins Job',
      value: (
        <Typography.Text className="ud-mono" style={{ fontSize: 12 }}>
          {pipeline.jenkins_job_name}
        </Typography.Text>
      ),
    })
  }
  pairs.push({
    label: '默认参数',
    value:
      entries.length === 0 ? (
        <Typography.Text type="secondary">-</Typography.Text>
      ) : (
        <Typography.Text className="ud-mono" style={{ fontSize: 12 }}>
          {entries.map(([k, v]) => `${k}=${v}`).join(' ')}
        </Typography.Text>
      ),
  })
  return (
    <div
      style={{
        display: 'flex',
        alignItems: 'center',
        flexWrap: 'wrap',
        gap: '8px 40px',
        padding: '10px 16px',
        marginBottom: 16,
        fontSize: 13,
        background: 'var(--ud-bg-faint)',
        border: ui.border,
        borderRadius: radius.control,
      }}
    >
      {pairs.map((p) => (
        <span key={p.label} style={{ display: 'inline-flex', alignItems: 'center', gap: 12, minWidth: 0 }}>
          <span style={{ color: ui.textSecondary, flexShrink: 0 }}>{p.label}</span>
          {p.value}
        </span>
      ))}
      <span style={{ marginLeft: 'auto', display: 'inline-flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
        {pipeline.auto_trigger && <StatusPill tone="success">Git push 自动构建</StatusPill>}
        {pipeline.auto_trigger_tag && (
          <StatusPill tone="success">
            Tag 自动构建{pipeline.tag_filter ? ` (${pipeline.tag_filter})` : ''}
          </StatusPill>
        )}
        {!pipeline.auto_trigger && !pipeline.auto_trigger_tag && (
          <StatusPill tone="neutral">仅手动触发</StatusPill>
        )}
      </span>
    </div>
  )
}

interface PipelinePanelProps {
  applicationId: string
  applicationName?: string
  /** 环境上下文（应用详情环境选项卡）：按应用 × 环境隔离独立流水线，编排画布锁定该目标环境 */
  environmentId?: string
  environmentName?: string
  onDeploy?: () => void
  showHistory?: boolean
}

export default function PipelinePanel({
  applicationId,
  applicationName,
  environmentId,
  environmentName,
  onDeploy,
  showHistory = true,
}: PipelinePanelProps) {
  const navigate = useNavigate()
  // 编排画布上下文：按应用 × 环境锁定部署目标（dev 流水线只能发 dev，uat 只能发 uat）
  const editorContext = () => {
    const sp = new URLSearchParams()
    if (applicationId) sp.set('app_id', applicationId)
    if (applicationName) sp.set('app_name', applicationName)
    if (environmentId) sp.set('env_id', environmentId)
    if (environmentName) sp.set('env_name', environmentName)
    const q = sp.toString()
    return q ? `?${q}` : ''
  }
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canManage = hasPerm(user, permissions, PERM.PipelinesConfigure)
  const canTrigger = hasPerm(user, permissions, PERM.PipelinesTrigger)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)

  // 构建成功 → 部署控制台并预填该应用与镜像 Tag（若触发参数含 TAG/IMAGE_TAG）与当前环境
  const deployThis = (run?: PipelineRun) => {
    if (onDeploy) {
      onDeploy()
      return
    }
    const sp = new URLSearchParams({ application: applicationId })
    const tag = (run?.parameters?.TAG || run?.parameters?.IMAGE_TAG || '').trim()
    if (tag) sp.set('image', tag)
    if (environmentId) sp.set('env', environmentId)
    navigate(`/deployments?${sp.toString()}`)
  }

  const [configOpen, setConfigOpen] = useState(false)
  const [triggerOpen, setTriggerOpen] = useState(false)
  const [restoredScanPrefs, setRestoredScanPrefs] = useState(false)
  const [logsRun, setLogsRun] = useState<PipelineRun | null>(null)
  const [highlightRunId, setHighlightRunId] = useState<string | null>(null)
  // 构建历史服务端分页：页码变化重新请求，总量取后端 total
  const [runPage, setRunPage] = useState(1)
  useEffect(() => {
    setRunPage(1)
  }, [applicationId, environmentId])

  const [configForm] = Form.useForm<PipelineFormValues>()
  const [triggerForm] = Form.useForm<TriggerFormValues>()

  const pipelineQuery = useQuery({
    queryKey: ['pipeline', applicationId, environmentId ?? ''],
    queryFn: () => getApplicationPipeline(applicationId, environmentId),
    retry: false,
  })
  const pipeline = pipelineQuery.data
  const dagNodesQuery = useQuery({
    queryKey: ['pipeline-nodes-preview', pipeline?.id ?? ''],
    queryFn: () => listPipelineNodes(pipeline!.id).catch(() => []),
    enabled: !!pipeline?.id && pipeline.provider === 'dag',
    staleTime: 30_000,
    retry: false,
  })
  const dagPreviewSteps = useMemo(() => {
    const raw = dagNodesQuery.data ?? []
    if (raw.length === 0) return []
    const items = raw.map((n) => ({ id: n.node_name, node: n }))
    const edges = raw.flatMap((n) => (n.depends_on ?? []).map((src) => ({ source: src, target: n.node_name })))
    return computeTopologicalLayers(items, edges).map((col) => col.map((c) => c.node))
  }, [dagNodesQuery.data])
  const nodeTypeLabel = (nodeType: string): string => {
    switch (nodeType) {
      case 'git_clone':
        return '拉取代码'
      case 'java_compile':
        return 'Java 编译'
      case 'buildkit':
        return '构建镜像'
      case 'murphysec_scan':
        return '墨菲安全'
      case 'codeql_scan':
        return 'CodeQL 审计'
      case 'sonarqube_scan':
        return 'SonarQube'
      case 'argocd_deploy':
        return '发布到 K8s'
      case 'ssh_deploy':
        return '发布到主机'
      case 'approval':
        return '人工审批'
      case 'notify':
        return '发送通知'
      case 'shell':
        return '执行脚本'
      default:
        return nodeType
    }
  }
  const invalidateRuns = () => queryClient.invalidateQueries({
    predicate: ({ queryKey: [key] }) => key === 'pipeline-runs' || key === 'pipeline-runs-all',
  })

  const runsQuery = useQuery({
    queryKey: ['pipeline-runs', applicationId, pipeline?.id, runPage],
    queryFn: () =>
      listPipelineRuns({
        pipeline_id: pipeline!.id,
        page: runPage,
        page_size: RUN_PAGE_SIZE,
      }),
    enabled: showHistory && !!pipeline,
    refetchInterval: (query) => {
      const items = query.state.data?.items ?? []
      const hasActive = items.some((r) => r.status === 'pending' || r.status === 'running')
      // 构建执行中兜底轮询；终态由 SSE pipeline.updated 驱动（useSSEInvalidation）
      return hasActive ? 60000 : false
    },
  })

  // 部署环境列名称映射：环境列表轻量、变化低频，长缓存
  const environmentsQuery = useQuery({
    queryKey: queryKeys.environments.all,
    queryFn: () => listEnvironments(),
    enabled: showHistory && !!pipeline,
    staleTime: 5 * 60_000,
  })
  const envNameById = new Map((environmentsQuery.data ?? []).map((e) => [e.id, e.name]))

  // 分支/Tag 下拉数据源：弹窗打开时读取应用源码仓分支与 Tag 列表
  const gitRefsQuery = useQuery({
    queryKey: ['application-git-refs', applicationId],
    queryFn: () => listApplicationGitRefs(applicationId),
    enabled: triggerOpen && !!applicationId,
    retry: false,
  })

  // 构建凭证下拉数据源：弹窗打开时读取全局凭证库轻量选项（不含内容）
  const buildCredOptionsQuery = useQuery({
    queryKey: ['build-credential-options'],
    queryFn: listBuildCredentialOptions,
    enabled: configOpen,
    retry: false,
  })

  // 基础镜像下拉数据源：弹窗打开时读取全局镜像库轻量选项；
  // 只展示名称（镜像地址对用户不可见），存量手填的非库内地址补兜底项回显
  const baseImageOptionsQuery = useQuery({
    queryKey: ['base-image-options'],
    queryFn: listBaseImageOptions,
    enabled: configOpen,
    retry: false,
  })
  const [legacyBaseImage, setLegacyBaseImage] = useState('')
  const baseImageOptions = toUniqueBaseImageSelectOptions(baseImageOptionsQuery.data, {
    extraValues: legacyBaseImage ? [legacyBaseImage] : [],
  })

  // 「进入编排画布」时置位：保存成功后先落库引擎切换，再跳转画布路由
  const canvasRedirectRef = useRef(false)

  const envScopeLabel = environmentName ? `当前环境（${environmentName}）` : '该应用'
  const emptyPipelineHint = canManage
    ? `${envScopeLabel}尚未配置流水线，点击右上角「配置流水线」选择 DAG 编排或 Jenkins`
    : `${envScopeLabel}尚未配置流水线，请联系管理员配置`

  const saveMutation = useMutation({
    mutationFn: (values: PipelineFormValues) =>
      upsertApplicationPipeline(applicationId, {
        environment_id: environmentId,
        jenkins_job_name: values.jenkins_job_name ?? '',
        jenkins_params: pairsToRecord(values.params),
        variables: pairsToRecord(values.variables),
        provider: values.provider ?? 'jenkins',
        native_dockerfile_path: values.native_dockerfile_path ?? '',
        native_base_image: values.native_base_image ?? '',
        native_build_credential_ids: values.native_build_credential_ids ?? [],
        auto_trigger: values.auto_trigger ?? false,
        ...(values.auto_trigger_tag || Boolean(pipeline?.auto_trigger_tag)
          ? {
              auto_trigger_tag: Boolean(values.auto_trigger_tag),
              tag_filter: values.auto_trigger_tag ? (values.tag_filter?.trim() ?? '') : '',
            }
          : {}),
        ...((values.watch_paths?.length ?? 0) > 0 || (pipeline?.watch_paths?.length ?? 0) > 0
          ? {
              watch_paths: (values.watch_paths ?? []).map((p) => p.trim()).filter(Boolean),
            }
          : {}),
      }),
    onSuccess: async (saved) => {
      message.success('流水线配置已保存')
      setConfigOpen(false)
      await queryClient.invalidateQueries({ queryKey: ['pipeline', applicationId, environmentId ?? ''] })
      await invalidateRuns()
      if (canvasRedirectRef.current) {
        canvasRedirectRef.current = false
        // 首次配置时闭包里的 pipeline 仍为空，须用保存接口返回的记录
        navigate(`/pipelines/dag/${saved.id}/edit${editorContext()}`)
      }
    },
    onError: (error) => {
      canvasRedirectRef.current = false
      message.error(extractErrorMessage(error))
    },
  })

  const buildTriggerParams = (values: TriggerFormValues, extra?: Record<string, string>) => {
    const params = pairsToRecord(values.params)
    if (values.branch_tag) params.TAG = values.branch_tag
    if (values.skip_security_scan) {
      params.SKIP_SECURITY_SCAN = 'true'
    } else {
      if (values.run_component_scan === false) params.RUN_COMPONENT_SCAN = 'false'
      if (values.run_sonarqube_scan === false) params.RUN_SONARQUBE_SCAN = 'false'
      if (values.enable_codeql_scan === 'true' || values.enable_codeql_scan === 'false') {
        params.ENABLE_CODEQL_SCAN = values.enable_codeql_scan
      }
    }
    return extra ? { ...params, ...extra } : params
  }

  const triggerMutation = useMutation({
    mutationFn: (payload: { values: TriggerFormValues; supersedePostScan?: boolean }) => {
      const params = buildTriggerParams(
        payload.values,
        payload.supersedePostScan ? { SUPERSEDE_POST_SCAN: 'true' } : undefined,
      )
      return triggerPipelineBuild(pipeline!.id, params)
    },
    onSuccess: async (run, variables) => {
      // 仅在非紧急跳过且当前为 DAG 流水线时，按「用户 × 应用 × 环境 × 流水线」严格隔离记住本次各扫描开关选择
      // 紧急通道 skip_security_scan 绝不记忆，避免热修后下次普通发布误跳过全部扫描
      if (pipeline?.provider === 'dag' && pipeline.id && !variables.values.skip_security_scan) {
        savePipelineScanPrefs(
          {
            userId: user?.id,
            applicationId,
            environmentId,
            pipelineId: pipeline.id,
          },
          {
            run_component_scan: variables.values.run_component_scan !== false,
            enable_codeql_scan:
              variables.values.enable_codeql_scan === 'true' || variables.values.enable_codeql_scan === 'false'
                ? variables.values.enable_codeql_scan
                : 'auto',
            run_sonarqube_scan: variables.values.run_sonarqube_scan !== false,
          },
        )
      }
      message.success('构建已触发')
      setTriggerOpen(false)
      // 新构建属于第一页（按创建时间倒序），回到第 1 页避免停留在旧页码看不到新记录
      setRunPage(1)
      await invalidateRuns()
      // DAG 运行统一直接跳转到 /pipelines/dag-runs/:id，避免在抽屉与运行页间割裂
      if (run.provider === 'dag' || pipeline?.provider === 'dag') {
        navigate(`/pipelines/dag-runs/${run.id}`)
        return
      }
      setLogsRun(run)
      setHighlightRunId(run.id)
      window.setTimeout(() => setHighlightRunId(null), 30000)
    },
    onError: async (error, variables) => {
      const postScanConflict = extractPostScanConflict(error)
      if (postScanConflict && !variables.supersedePostScan) {
        Modal.confirm({
          title: '上一轮发布正在执行投产后安全扫描',
          content:
            '上一轮发布的容器部署已全部成功完成，当前仅剩后台旁路安全/质量扫描在运行。是否立即终止上一轮后置扫描并启动本次新构建？',
          okText: '终止后置扫描并立即构建',
          cancelText: '等待扫描结束',
          onOk: () => triggerMutation.mutate({ values: variables.values, supersedePostScan: true }),
        })
        return
      }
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
        const now = new Date().toISOString()
        setLogsRun({
          id: failure.run_id,
          pipeline_id: pipeline?.id ?? '',
          jenkins_build_id: 0,
          status: 'failed',
          triggered_by: user?.username ?? '',
          parameters: pairsToRecord(triggerForm.getFieldValue('params') as ParamPair[]),
          started_at: null,
          finished_at: now,
          duration_seconds: null,
          failure_detail: failure.failure_detail ?? null,
          created_at: now,
          updated_at: now,
        })
        await invalidateRuns()
        return
      }
      message.error(extractErrorMessage(error))
    },
  })

  const openConfig = () => {
    const baseImageValue = pipeline?.native_config?.base_image ?? ''
    setLegacyBaseImage(baseImageValue)
    configForm.setFieldsValue({
      provider: pipeline?.provider ?? 'jenkins',
      jenkins_job_name: pipeline?.jenkins_job_name ?? '',
      params: recordToPairs(pipeline?.jenkins_params),
      variables: recordToPairs(pipeline?.variables as Record<string, string>),
      native_dockerfile_path: pipeline?.native_config?.dockerfile_path ?? '',
      native_base_image: baseImageValue,
      native_build_credential_ids: (pipeline?.native_config?.build_credential_ids ?? '')
        .split(',')
        .map((id) => id.trim())
        .filter(Boolean),
      auto_trigger: pipeline?.auto_trigger ?? false,
      auto_trigger_tag: pipeline?.auto_trigger_tag ?? false,
      tag_filter: pipeline?.tag_filter ?? '',
      watch_paths: pipeline?.watch_paths ?? [],
    })
    setConfigOpen(true)
  }

  const openTrigger = (parameters?: Record<string, string>) => {
    const isRetryWithParams = parameters !== undefined
    const source = parameters ?? {}
    const {
      TAG: tag,
      SKIP_SECURITY_SCAN: skipSec,
      RUN_COMPONENT_SCAN: runComp,
      ENABLE_CODEQL_SCAN: enableCql,
      RUN_SONARQUBE_SCAN: runSonar,
      ...params
    } = source

    const defaults = defaultPipelineScanPrefs(dagNodesQuery.data)
    let runComponentScan = runComp !== undefined ? runComp !== 'false' : defaults.run_component_scan
    let enableCodeqlScan: 'auto' | 'true' | 'false' =
      enableCql === 'true' || enableCql === 'false' ? enableCql : defaults.enable_codeql_scan
    let runSonarqubeScan = runSonar !== undefined ? runSonar !== 'false' : defaults.run_sonarqube_scan
    let usedSavedPrefs = false

    // 常规「立即构建」按当前「用户 × 应用 × 环境 × 流水线」回填上一次的选择（重试历史运行沿用历史参数，不覆盖）
    if (!isRetryWithParams && pipeline?.provider === 'dag' && pipeline.id) {
      const saved = loadPipelineScanPrefs({
        userId: user?.id,
        applicationId,
        environmentId,
        pipelineId: pipeline.id,
      })
      if (saved) {
        const effective = clampScanPrefsByPolicy(saved, dagNodesQuery.data, isOpsOrAdminUser(user))
        runComponentScan = effective.run_component_scan
        enableCodeqlScan = effective.enable_codeql_scan
        runSonarqubeScan = effective.run_sonarqube_scan
        usedSavedPrefs = true
      }
    }

    setRestoredScanPrefs(usedSavedPrefs)
    triggerForm.setFieldsValue({
      params: recordToPairs(params),
      branch_tag: tag,
      skip_security_scan: isRetryWithParams ? skipSec === 'true' : false,
      run_component_scan: runComponentScan,
      enable_codeql_scan: enableCodeqlScan,
      run_sonarqube_scan: runSonarqubeScan,
    })
    setTriggerOpen(true)
  }

  const handleResetScanPrefs = () => {
    if (pipeline?.id) {
      clearPipelineScanPrefs({
        userId: user?.id,
        applicationId,
        environmentId,
        pipelineId: pipeline.id,
      })
    }
    const defaults = defaultPipelineScanPrefs(dagNodesQuery.data)
    triggerForm.setFieldsValue({
      skip_security_scan: false,
      run_component_scan: defaults.run_component_scan,
      enable_codeql_scan: defaults.enable_codeql_scan,
      run_sonarqube_scan: defaults.run_sonarqube_scan,
    })
    setRestoredScanPrefs(false)
  }

  const columns: ColumnsType<PipelineRun> = [
    {
      title: '触发时间',
      dataIndex: 'created_at',
      width: 148,
      render: (v: string) => (
        <span className="ud-mono" title={dayjs(v).format('YYYY-MM-DD HH:mm:ss')}>
          {dayjs(v).format('MM-DD HH:mm:ss')}
        </span>
      ),
    },
    {
      title: '构建号',
      dataIndex: 'jenkins_build_id',
      width: 96,
      align: 'center',
      render: (v: number, record) => (
        <Button
          type="link"
          size="small"
          onClick={() =>
            record.provider === 'dag'
              ? navigate(`/pipelines/dag-runs/${record.id}`)
              : setLogsRun(record)
          }
        >
          {record.provider === 'native'
            ? 'Job 日志'
            : record.provider === 'dag'
              ? `#${record.id.slice(0, 8)}`
              : v > 0
                ? `#${v}`
                : '未创建构建'}
        </Button>
      ),
    },
    {
      title: '来源',
      dataIndex: 'provider',
      width: 84,
      align: 'center',
      render: (p: PipelineRun['provider']) =>
        p === 'native' ? (
          <Tag color="green">Native</Tag>
        ) : p === 'dag' ? (
          <Tag color="purple">DAG 编排</Tag>
        ) : (
          <Tag color="blue">Jenkins</Tag>
        ),
    },
    ...(!environmentId
      ? [
          {
            title: '部署环境',
            dataIndex: 'environment_ids',
            width: 96,
            render: (ids?: string[]) => {
              if (!ids?.length) return <Typography.Text type="secondary">未部署</Typography.Text>
              return (
                <Typography.Text style={{ fontSize: 12 }}>
                  {ids.map((id) => envNameById.get(id) ?? id).join('、')}
                </Typography.Text>
              )
            },
          },
        ]
      : []),
    { title: '触发人', dataIndex: 'triggered_by', width: 92, ellipsis: true },
    {
      title: '参数',
      dataIndex: 'parameters',
      width: 180,
      ellipsis: { showTitle: false },
      render: (params: Record<string, string>) => {
        const entries = Object.entries(params ?? {})
        if (entries.length === 0) return '-'
        const text = entries.map(([k, v]) => `${k}=${v}`).join(' ')
        return (
          <Tooltip title={text}>
            <Typography.Text code ellipsis style={{ fontSize: 12, maxWidth: '100%' }}>
              {text}
            </Typography.Text>
          </Tooltip>
        )
      },
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 126,
      render: (s: PipelineRunStatus, record) => (
        <Space size={4} wrap>
          <StatusTag status={s} text={BUILD_STATUS_TEXT[s]} />
          {record.has_warning && (
            <Tooltip title={`包含 ${record.warning_count ?? 1} 个安全/代码质量告警节点（未阻断发布）`}>
              <Tag color="warning" style={{ marginInlineEnd: 0 }}>
                告警{record.warning_count && record.warning_count > 1 ? ` ×${record.warning_count}` : ''}
              </Tag>
            </Tooltip>
          )}
        </Space>
      ),
    },
    {
      title: '耗时',
      dataIndex: 'duration_seconds',
      width: 72,
      render: (v: number | null) => formatDuration(v),
    },
    {
      title: '操作',
      key: 'actions',
      width: 176,
      align: 'right',
      fixed: 'right' as const,
      render: (_, record) => (
        <Space
          size={4}
          style={{ display: 'flex', justifyContent: 'flex-end', whiteSpace: 'nowrap' }}
        >
          {record.provider === 'dag' ? (
            <Button
              size="small"
              icon={<PartitionOutlined />}
              onClick={() => navigate(`/pipelines/dag-runs/${record.id}`)}
            >
              查看 DAG
            </Button>
          ) : (
            <Button
              size="small"
              icon={<FileTextOutlined />}
              onClick={() => setLogsRun(record)}
            >
              阶段 / 日志
            </Button>
          )}
          {canTrigger && record.status === 'failed' && (
            <Tooltip title="使用本次构建参数重新触发流水线">
              <Button
                size="small"
                type="primary"
                ghost
                icon={<RedoOutlined />}
                onClick={() => openTrigger(record.parameters)}
              >
                重试
              </Button>
            </Tooltip>
          )}
          {canDeploy && record.status === 'success' && (
            <Tooltip title={onDeploy ? '前往部署模板，通过 GitOps 发布镜像' : '已构建产物可交付：前往部署控制台'}>
              <Button
                size="small"
                type="primary"
                ghost
                icon={<RocketOutlined />}
                onClick={() => deployThis(record)}
              >
                部署
              </Button>
            </Tooltip>
          )}
          {record.provider === 'dag' && (
            <Dropdown
              trigger={['click']}
              menu={{
                items: [
                  {
                    key: 'agg-logs',
                    icon: <FileTextOutlined />,
                    label: '聚合日志',
                    onClick: () => navigate(`/builds/${record.id}`),
                  },
                ],
              }}
            >
              <Button size="small" type="text" icon={<MoreOutlined />} aria-label="更多构建操作" />
            </Dropdown>
          )}
        </Space>
      ),
    },
  ]

  return (
    <div>
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          flexWrap: 'wrap',
          gap: 12,
          marginBottom: 16,
        }}
      >
        <Space size={8} align="center">
          <Typography.Text strong style={{ fontSize: 14, color: ui.textPrimary }}>
            流水线{applicationName ? ` · ${applicationName}` : ''}
          </Typography.Text>
          {environmentName && (
            <Tag color="blue" style={{ marginInlineEnd: 0 }}>
              {environmentName}
            </Tag>
          )}
        </Space>
        <Space wrap>
          <Button
            icon={<ReloadOutlined />}
            onClick={() => {
              void invalidateRuns()
              void pipelineQuery.refetch()
            }}
          >
            刷新
          </Button>
          {pipeline && canManage && (
            <Button icon={<EditOutlined />} onClick={openConfig}>
              修改配置
            </Button>
          )}
          {pipeline?.provider === 'dag' && canManage && (
            <Button icon={<PartitionOutlined />} onClick={() => navigate(`/pipelines/dag/${pipeline.id}/edit${editorContext()}`)}>
              编排画布
            </Button>
          )}
          {pipeline && canTrigger && (
            <Button type="primary" icon={<CaretRightOutlined />} onClick={() => openTrigger()}>
              立即构建
            </Button>
          )}
          {!pipeline && canManage && (
            <Button type="primary" icon={<EditOutlined />} onClick={openConfig}>
              配置流水线
            </Button>
          )}
        </Space>
      </div>
      {pipelineQuery.isLoading ? (
        <Skeleton active paragraph={{ rows: 4 }} />
      ) : pipelineQuery.isError ? (
        isNotFound(pipelineQuery.error) ? (
          <EmptyState description={emptyPipelineHint} kind="dag" />
        ) : (
          <Alert
            type="error"
            showIcon
            message="流水线加载失败"
            description={extractErrorMessage(pipelineQuery.error)}
            action={
              <Button size="small" loading={pipelineQuery.isFetching} onClick={() => void pipelineQuery.refetch()}>
                重试
              </Button>
            }
          />
        )
      ) : pipeline ? (
        <>
          <RulesBar pipeline={pipeline} />
          {pipeline.provider === 'dag' && dagPreviewSteps.length > 0 && (
            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                flexWrap: 'wrap',
                gap: 8,
                padding: '10px 14px',
                marginBottom: 12,
                borderRadius: 10,
                border: '1px solid var(--ud-border)',
                background: 'var(--ud-bg-subtle, rgba(148,163,184,0.06))',
              }}
            >
              <Space wrap size={[6, 6]} align="center">
                <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                  执行步骤：
                </Typography.Text>
                {dagPreviewSteps.map((col, idx) => (
                  <Space key={`step-${idx}-${col.map((n) => n.node_name).join('-')}`} size={6} align="center">
                    <Tag color="blue" style={{ margin: 0 }}>
                      {idx + 1}. {col.map((n) => nodeTypeLabel(n.node_type)).join(' + ')}
                    </Tag>
                    {idx < dagPreviewSteps.length - 1 && (
                      <Typography.Text type="secondary">→</Typography.Text>
                    )}
                  </Space>
                ))}
              </Space>
            </div>
          )}
          {showHistory && environmentName && (
            <Typography.Text type="secondary" style={{ display: 'block', fontSize: 12, marginBottom: 12 }}>
              当前为 {environmentName} 环境独立流水线，构建配置与发布目标均与 {environmentName} 环境绑定
            </Typography.Text>
          )}
          {showHistory && (
            <Table<PipelineRun>
              rowKey="id"
              size="middle"
              columns={columns}
              dataSource={runsQuery.data?.items ?? []}
              loading={runsQuery.isFetching && !runsQuery.data}
              scroll={{ x: 920 }}
              rowClassName={(r) => (r.id === highlightRunId ? 'pipeline-row-highlight' : '')}
              pagination={{
                current: runPage,
                pageSize: RUN_PAGE_SIZE,
                total: runsQuery.data?.total ?? 0,
                hideOnSinglePage: true,
                showTotal: (t) => `共 ${t} 次构建`,
                onChange: setRunPage,
              }}
              locale={{ emptyText: <EmptyState description="暂无构建记录，点击右上角「立即构建」触发第一次构建" kind="dag" /> }}
            />
          )}
        </>
      ) : (
        <EmptyState description={emptyPipelineHint} kind="dag" />
      )}

      <PipelineConfigModal
        open={configOpen}
        pipeline={pipeline}
        canManage={canManage}
        submitting={saveMutation.isPending}
        form={configForm}
        baseImageOptions={baseImageOptions}
        baseImageLoading={baseImageOptionsQuery.isLoading}
        baseImageError={baseImageOptionsQuery.isError}
        buildCredentialOptions={buildCredOptionsQuery.data ?? []}
        buildCredentialLoading={buildCredOptionsQuery.isLoading}
        buildCredentialError={buildCredOptionsQuery.isError}
        onCancel={() => {
          canvasRedirectRef.current = false
          setConfigOpen(false)
        }}
        onSubmit={(values) => saveMutation.mutate(values)}
        onFinishFailed={() => {
          canvasRedirectRef.current = false
        }}
        onEnterCanvas={() => {
          canvasRedirectRef.current = true
          configForm.submit()
        }}
      />

      <TriggerBuildModal
        open={triggerOpen}
        form={triggerForm}
        pipeline={pipeline}
        dagNodes={dagNodesQuery.data}
        gitRefs={gitRefsQuery.data}
        gitRefsFetching={gitRefsQuery.isFetching}
        gitRefsError={gitRefsQuery.error}
        submitting={triggerMutation.isPending}
        restoredScanPrefs={restoredScanPrefs}
        onResetScanPrefs={handleResetScanPrefs}
        onCancel={() => setTriggerOpen(false)}
        onSubmit={(values) => triggerMutation.mutate({ values })}
      />

      {logsRun && (
        <BuildLogDrawer
          key={logsRun.id}
          run={logsRun}
          onClose={() => setLogsRun(null)}
          onOpenDetailPage={() => {
            const id = logsRun.id
            setLogsRun(null)
            navigate(`/builds/${id}`)
          }}
          onOpenDagRun={
            logsRun.provider === 'dag'
              ? () => {
                  const id = logsRun.id
                  setLogsRun(null)
                  navigate(`/pipelines/dag-runs/${id}`)
                }
              : undefined
          }
          onRunUpdate={(updated) => {
            void invalidateRuns()
            if (updated.status !== logsRun.status) {
              setLogsRun({ ...logsRun, ...updated })
            }
          }}
        />
      )}
    </div>
  )
}
