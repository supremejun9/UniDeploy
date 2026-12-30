import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import axios from 'axios'
import {
  CloudDownloadOutlined,
  EyeOutlined,
  FileTextOutlined,
  ReloadOutlined,
  SafetyCertificateOutlined,
  SettingOutlined,
  WarningOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Checkbox,
  Collapse,
  Descriptions,
  Input,
  Modal,
  Space,
  Spin,
  Tabs,
  Tag,
  Typography,
  Skeleton,
  message,
} from 'antd'
import {
  discoverApplicationNetworkCompanions,
  getApplicationValues,
  saveApplicationValues,
  listApplicationMembers,
} from '../../api/applications'
import type { ApplicationValues, ConfigChangeSaveResult } from '../../api/applications'
import type {
  Application,
  ApplicationEnvPermissions,
  NetworkCompanionCandidate,
  NetworkCompanionDiscoveryResult,
} from '../../types/application'
import type { Environment } from '../../types/environment'
import { extractErrorMessage } from '../../api/client'
import DiffView from '../../components/takeover/DiffView'
import { useAuthStore } from '../../stores/authStore'
import { hasPerm, isAdminUser, PERM } from '../../auth/permissions'
import { resolveEnvActionPermission } from '../../utils/envPermissions'
import { fontMono } from '../../theme/tokens'

const RENDERED_TAB_KEY = '__rendered__'
const STANDARD_FILE_ORDER = [
  'kustomization.yaml',
  'deployment.yaml',
  'service.yaml',
  'ingress.yaml',
]

/** 生成带 2 行上下文的轻量 unified diff，供提交前 DiffView 行级高亮核对 */
function buildValuesUnifiedDiff(filePath: string, beforeText: string, afterText: string): string {
  if (beforeText === afterText) return ''
  const oldLines = beforeText.split('\n')
  const newLines = afterText.split('\n')
  let prefix = 0
  while (
    prefix < oldLines.length &&
    prefix < newLines.length &&
    oldLines[prefix] === newLines[prefix]
  ) {
    prefix++
  }
  let oldEnd = oldLines.length - 1
  let newEnd = newLines.length - 1
  while (oldEnd >= prefix && newEnd >= prefix && oldLines[oldEnd] === newLines[newEnd]) {
    oldEnd--
    newEnd--
  }
  const ctxStart = Math.max(0, prefix - 2)
  const oldCtxEnd = Math.min(oldLines.length - 1, oldEnd + 2)
  const newCtxEnd = Math.min(newLines.length - 1, newEnd + 2)
  const out: string[] = [
    `--- a/${filePath}`,
    `+++ b/${filePath}`,
    `@@ -${ctxStart + 1},${oldCtxEnd - ctxStart + 1} +${ctxStart + 1},${newCtxEnd - ctxStart + 1} @@`,
  ]
  for (let i = ctxStart; i < prefix; i++) out.push(` ${oldLines[i]}`)
  for (let i = prefix; i <= oldEnd; i++) out.push(`-${oldLines[i]}`)
  for (let i = prefix; i <= newEnd; i++) out.push(`+${newLines[i]}`)
  for (let i = oldEnd + 1; i <= oldCtxEnd; i++) out.push(` ${oldLines[i]}`)
  return out.join('\n')
}

/** 轻量本地 YAML 语法预检：拦截 YAML 禁用的缩进 Tab 字符与明显键值语法异常 */
function lintYamlLocally(yamlText: string): string | null {
  const lines = yamlText.split('\n')
  for (let idx = 0; idx < lines.length; idx++) {
    const raw = lines[idx]
    if (/^\s*\t/.test(raw)) {
      return `第 ${idx + 1} 行包含 Tab 缩进字符（YAML 规范仅允许空格缩进）`
    }
  }
  return null
}

/** 向 kustomization.yaml 的 resources 列表追加新增的伴生清单文件名（保留原结构与注释） */
function appendResourcesToKustomization(kustomizationYaml: string, newFiles: string[]): string {
  const existing = new Set<string>()
  const lines = kustomizationYaml.split('\n')
  let resourcesLineIdx = -1
  let insertIdx = -1
  let indent = '  '

  for (let i = 0; i < lines.length; i++) {
    const trimmed = lines[i].trim()
    if (resourcesLineIdx === -1) {
      if (/^resources\s*:\s*$/.test(trimmed)) {
        resourcesLineIdx = i
        insertIdx = i + 1
      }
      continue
    }
    if (trimmed === '' || trimmed.startsWith('#')) {
      continue
    }
    const itemMatch = /^(\s*)-\s+(.+?)\s*$/.exec(lines[i])
    if (itemMatch) {
      indent = itemMatch[1] || '  '
      existing.add(itemMatch[2].replace(/^['"]|['"]$/g, ''))
      insertIdx = i + 1
    } else if (/^\S/.test(lines[i])) {
      break
    }
  }

  const toAdd = newFiles.filter((f) => f && !existing.has(f))
  if (toAdd.length === 0) return kustomizationYaml

  if (resourcesLineIdx === -1) {
    const prefix = kustomizationYaml.endsWith('\n') ? kustomizationYaml : `${kustomizationYaml}\n`
    return `${prefix}resources:\n${toAdd.map((f) => `  - ${f}`).join('\n')}\n`
  }

  const nextLines = [
    ...lines.slice(0, insertIdx),
    ...toAdd.map((f) => `${indent}- ${f}`),
    ...lines.slice(insertIdx),
  ]
  return nextLines.join('\n')
}

/** 检查 kustomization.yaml 是否移除了既有的 service*.yaml / ingress*.yaml 资源引用 */
function detectRemovedNetworkResources(beforeKust: string, afterKust: string): string[] {
  const extract = (text: string) => {
    const set = new Set<string>()
    for (const line of text.split('\n')) {
      const m = /^\s*-\s+(['"]?)((?:service|ingress)(?:-[^\s'"]+)?\.ya?ml)\1\s*$/.exec(line)
      if (m) set.add(m[2])
    }
    return set
  }
  const before = extract(beforeKust)
  const after = extract(afterKust)
  return [...before].filter((f) => !after.has(f))
}

function normalizeSnapshotFiles(snap: ApplicationValues): {
  files: Record<string, string>
  isMultiFile: boolean
  primaryKey: string
} {
  if (snap.files && Object.keys(snap.files).length > 0) {
    const keys = Object.keys(snap.files)
    const sortedKeys = [
      ...STANDARD_FILE_ORDER.filter((k) => keys.includes(k)),
      ...keys.filter((k) => !STANDARD_FILE_ORDER.includes(k)).sort(),
    ]
    const ordered: Record<string, string> = {}
    for (const k of sortedKeys) ordered[k] = snap.files[k]
    return {
      files: ordered,
      isMultiFile: true,
      primaryKey: sortedKeys[0] ?? 'kustomization.yaml',
    }
  }
  const baseName = snap.file_path?.split('/').pop() || 'kustomization.yaml'
  return {
    files: { [baseName]: snap.content ?? '' },
    isMultiFile: false,
    primaryKey: baseName,
  }
}

function resolveEnvColorTheme(envName?: string, isProduction?: boolean) {
  const lower = (envName ?? '').toLowerCase()
  if (isProduction || /^(prod|production|online)/.test(lower)) {
    return {
      tier: 'PROD · 生产高危环境',
      tagColor: 'red',
      border: '2px solid var(--ud-error)',
      bg: 'color-mix(in srgb, var(--ud-error) 8%, transparent)',
      hint: '当前处于生产环境配置目录，保存将进入变更审批闭环，请严防多浏览器页签切错环境！',
    }
  }
  if (/(uat|pre|stage|staging)/.test(lower)) {
    return {
      tier: 'UAT · 预发验收环境',
      tagColor: 'orange',
      border: '1.5px solid var(--ud-warning)',
      bg: 'color-mix(in srgb, var(--ud-warning) 8%, transparent)',
      hint: '当前处于预发/UAT 环境配置目录，修改仅作用于本环境命名空间。',
    }
  }
  return {
    tier: 'DEV/TEST · 研发测试环境',
    tagColor: 'cyan',
    border: '1.5px solid var(--ud-info, var(--ud-primary))',
    bg: 'color-mix(in srgb, var(--ud-info, var(--ud-primary)) 7%, transparent)',
    hint: '当前处于研发/测试环境配置目录，与生产环境目录物理隔离。',
  }
}

export default function DeploymentTemplatePanel({
  app,
  environmentId,
  environmentName,
  env,
  envPermissions,
  onDirtyChange,
  onOpenRuntimeConfig,
}: {
  app: Application
  /** 环境上下文：传入后读写该环境的 envs/<env>/<app>/ 多文件 Kustomize 清单 */
  environmentId?: string
  environmentName?: string
  env?: Environment
  envPermissions?: ApplicationEnvPermissions
  onDirtyChange?: (dirty: boolean) => void
  onOpenRuntimeConfig?: () => void
}) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const queryClient = useQueryClient()
  const permissions = useAuthStore((s) => s.permissions)
  const [snapshot, setSnapshot] = useState<ApplicationValues>()
  const [draftFiles, setDraftFiles] = useState<Record<string, string>>({})
  const [activeFile, setActiveFile] = useState<string>('kustomization.yaml')
  const [editing, setEditing] = useState(false)
  const [review, setReview] = useState(false)
  const [commitMessage, setCommitMessage] = useState('')
  const [commit, setCommit] = useState('')
  const [pendingApprovalRes, setPendingApprovalRes] = useState<ConfigChangeSaveResult | null>(null)
  const [loadError, setLoadError] = useState('')
  const [discoverOpen, setDiscoverOpen] = useState(false)
  const [discoverLoading, setDiscoverLoading] = useState(false)
  const [discoverError, setDiscoverError] = useState('')
  const [discoverResult, setDiscoverResult] = useState<NetworkCompanionDiscoveryResult | null>(null)
  const [selectedCompanions, setSelectedCompanions] = useState<string[]>([])
  const gutterRef = useRef<HTMLDivElement | null>(null)

  const valid = !app.takeover || app.takeover.status === 'registered'
  const query = useQuery({
    queryKey: ['application-values', user?.id, app.id, environmentId ?? ''],
    queryFn: () => getApplicationValues(app.id, environmentId),
    enabled: valid,
    retry: false,
    refetchOnWindowFocus: false,
  })
  const members = useQuery({
    queryKey: ['application-members', app.id, user?.id],
    queryFn: () => listApplicationMembers(app.id),
    enabled: valid && !isAdminUser(user),
  })
  const fallbackCanEdit =
    hasPerm(user, permissions, PERM.ApplicationsEdit) &&
    hasPerm(user, permissions, PERM.DeploymentsCreate) &&
    (isAdminUser(user) ||
      Boolean(members.data?.some((m) => m.user_id === user?.id && m.role === 'owner')))
  const editPerm = resolveEnvActionPermission(
    envPermissions,
    'edit_config',
    fallbackCanEdit,
    '当前账号无编辑部署配置权限，请联系管理员',
  )
  const permitted = editPerm.allowed

  const normalizedBaseline = useMemo(
    () => (snapshot ? normalizeSnapshotFiles(snapshot) : null),
    [snapshot],
  )

  useEffect(() => {
    if (!query.data) return
    const nextNorm = normalizeSnapshotFiles(query.data)
    const isClean =
      !snapshot ||
      (!editing &&
        Object.keys(draftFiles).every(
          (k) => draftFiles[k] === (normalizedBaseline?.files[k] ?? ''),
        ) &&
        query.data.last_commit_id !== snapshot.last_commit_id)
    if (isClean) {
      setSnapshot(query.data)
      setDraftFiles(nextNorm.files)
      setActiveFile((prev) =>
        prev === RENDERED_TAB_KEY || nextNorm.files[prev] !== undefined
          ? prev
          : nextNorm.primaryKey,
      )
    }
  }, [query.data, snapshot, editing, draftFiles, normalizedBaseline])

  const renderedPreview =
    snapshot?.rendered_yaml || snapshot?.manifest_summary?.rendered_yaml || ''

  const modifiedFileKeys = useMemo(() => {
    if (!normalizedBaseline) return []
    return Object.keys(draftFiles).filter(
      (k) => k !== RENDERED_TAB_KEY && draftFiles[k] !== (normalizedBaseline.files[k] ?? ''),
    )
  }, [draftFiles, normalizedBaseline])

  const dirty = modifiedFileKeys.length > 0
  const removedNetworkResources = useMemo(
    () =>
      detectRemovedNetworkResources(
        normalizedBaseline?.files['kustomization.yaml'] ?? '',
        draftFiles['kustomization.yaml'] ?? '',
      ),
    [normalizedBaseline?.files, draftFiles],
  )

  const openDiscoverNetworkModal = async () => {
    setDiscoverOpen(true)
    setDiscoverLoading(true)
    setDiscoverError('')
    setDiscoverResult(null)
    setSelectedCompanions([])
    try {
      const res = await discoverApplicationNetworkCompanions(app.id, environmentId)
      setDiscoverResult(res)
      setSelectedCompanions(
        (res.items ?? []).filter((item) => item.importable).map((item) => item.file_name),
      )
    } catch (err) {
      setDiscoverError(extractErrorMessage(err))
    } finally {
      setDiscoverLoading(false)
    }
  }

  const applySelectedCompanionsToDraft = () => {
    const items = (discoverResult?.items ?? []).filter(
      (item: NetworkCompanionCandidate) =>
        item.importable && item.yaml && selectedCompanions.includes(item.file_name),
    )
    if (items.length === 0) {
      message.warning('请至少选择 1 个可补录的伴生 Service 或 Ingress')
      return
    }
    const addedNames = items.map((i) => i.file_name)
    setDraftFiles((prev) => {
      const next: Record<string, string> = { ...prev }
      for (const item of items) {
        if (item.yaml) {
          next[item.file_name] = item.yaml
        }
      }
      if (next['kustomization.yaml'] !== undefined) {
        next['kustomization.yaml'] = appendResourcesToKustomization(
          next['kustomization.yaml'],
          addedNames,
        )
      }
      return next
    })
    setEditing(true)
    setActiveFile(addedNames[0])
    setCommit('')
    setPendingApprovalRes(null)
    if (!commitMessage.trim()) {
      setCommitMessage(`chore(${envDisplay}/${app.name}): adopt ${addedNames.join(', ')}`)
    }
    setDiscoverOpen(false)
    message.success(
      `已载入 ${items.length} 个伴生清单草稿（已同步追加至 kustomization.yaml），请核对后提交生效`,
    )
  }
  const envDisplay = environmentName || env?.name || 'default'
  const kustomizeDir =
    snapshot?.kustomize_path ||
    (snapshot?.file_path?.includes('/')
      ? snapshot.file_path.replace(/\/[^/]+$/, '')
      : `envs/${envDisplay}/${app.name}`)

  const unifiedDiff = useMemo(() => {
    if (!normalizedBaseline || !dirty) return ''
    return modifiedFileKeys
      .map((fileKey) => {
        const fullRelPath = normalizedBaseline.isMultiFile
          ? `${kustomizeDir}/${fileKey}`
          : snapshot?.file_path || fileKey
        return buildValuesUnifiedDiff(
          fullRelPath,
          normalizedBaseline.files[fileKey] ?? '',
          draftFiles[fileKey] ?? '',
        )
      })
      .filter(Boolean)
      .join('\n')
  }, [normalizedBaseline, dirty, modifiedFileKeys, kustomizeDir, snapshot?.file_path, draftFiles])

  useEffect(() => {
    onDirtyChange?.(dirty)
  }, [dirty, onDirtyChange])
  useEffect(() => () => onDirtyChange?.(false), [onDirtyChange])
  useEffect(() => {
    const warn = (e: BeforeUnloadEvent) => {
      if (dirty) {
        e.preventDefault()
        e.returnValue = ''
      }
    }
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [dirty])

  const requiresApproval = Boolean(
    env?.is_production || env?.require_approval || snapshot?.requires_approval,
  )
  // v2.0：生产/审批环境走变更审批单，不再因历史只读门禁锁死；仅保留非审批类的只读限制
  const effectiveReadOnlyReason =
    requiresApproval && snapshot?.read_only_reason?.includes('生产')
      ? undefined
      : snapshot?.read_only_reason

  const isRenderedTab = activeFile === RENDERED_TAB_KEY
  const activeContent = isRenderedTab
    ? renderedPreview || '# 当前环境暂无 krusty 渲染预览输出'
    : (draftFiles[activeFile] ?? '')
  const baselineActiveContent = isRenderedTab
    ? renderedPreview
    : (normalizedBaseline?.files[activeFile] ?? '')

  const yamlSyntaxError = useMemo(
    () => (!isRenderedTab && editing ? lintYamlLocally(activeContent) : null),
    [isRenderedTab, editing, activeContent],
  )

  const lineCount = useMemo(
    () => Math.max(1, activeContent.split('\n').length),
    [activeContent],
  )
  // 行号槽与 YAML 文本区统一 20px 行高 + 上下各 14px 内边距（共 28px），固定同步滚动高度，消除超 40 行错位
  const editorHeight = Math.min(Math.max(lineCount, 22), 40) * 20 + 28

  const updateActiveContent = (nextText: string) => {
    if (isRenderedTab) return
    setDraftFiles((prev) => ({ ...prev, [activeFile]: nextText }))
  }

  const mutation = useMutation({
    mutationFn: () => {
      if (!snapshot || !normalizedBaseline) throw new Error('尚未加载配置快照')
      if (normalizedBaseline.isMultiFile) {
        const sanitizedFiles: Record<string, string> = {}
        for (const [k, v] of Object.entries(draftFiles)) {
          if (k !== RENDERED_TAB_KEY) sanitizedFiles[k] = v
        }
        const targetFileKey =
          activeFile !== RENDERED_TAB_KEY && sanitizedFiles[activeFile] !== undefined
            ? activeFile
            : (modifiedFileKeys[0] ?? normalizedBaseline.primaryKey)
        return saveApplicationValues(
          app.id,
          {
            files: sanitizedFiles,
            content: sanitizedFiles[targetFileKey] ?? snapshot.content,
            file_path: `${kustomizeDir}/${targetFileKey}`,
            last_commit_id: snapshot.last_commit_id,
            base_commit_sha: snapshot.last_commit_id,
            message: commitMessage,
          },
          environmentId,
        )
      }
      const singleContent = draftFiles[normalizedBaseline.primaryKey] ?? ''
      return saveApplicationValues(
        app.id,
        {
          content: singleContent,
          last_commit_id: snapshot.last_commit_id,
          message: commitMessage,
        },
        environmentId,
      )
    },
    onSuccess: async (result) => {
      setReview(false)
      setEditing(false)
      if (result.pending_approval || (!result.commit_id && result.deployment_id)) {
        if (normalizedBaseline) {
          setDraftFiles(normalizedBaseline.files)
        }
        setPendingApprovalRes(result)
        setCommit('')
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: ['application-detail-deployments', app.id] }),
          queryClient.invalidateQueries({ queryKey: ['approvals'] }),
          queryClient.invalidateQueries({ queryKey: ['pending-approvals-count'] }),
        ])
        return
      }
      const nextCommit = result.commit_id ?? ''
      setCommit(nextCommit)
      setPendingApprovalRes(null)
      const nextPrimaryContent = normalizedBaseline
        ? (draftFiles[normalizedBaseline.primaryKey] ?? snapshot!.content)
        : snapshot!.content
      const updatedSnap: ApplicationValues = {
        ...snapshot!,
        content: nextPrimaryContent,
        ...(normalizedBaseline?.isMultiFile ? { files: { ...draftFiles } } : {}),
        ...(nextCommit ? { last_commit_id: nextCommit } : {}),
      }
      setSnapshot(updatedSnap)
      queryClient.setQueryData(
        ['application-values', user?.id, app.id, environmentId ?? ''],
        updatedSnap,
      )
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['application', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['applications'] }),
        queryClient.invalidateQueries({ queryKey: ['application-values'] }),
      ])
    },
  })

  const isConflict409 =
    mutation.isError &&
    ((axios.isAxiosError(mutation.error) && mutation.error.response?.status === 409) ||
      /409|conflict|冲突|base_commit_sha|last_commit_id/i.test(
        extractErrorMessage(mutation.error),
      ))

  const reload = async () => {
    const result = await query.refetch()
    if (result.data && !result.error) {
      const nextNorm = normalizeSnapshotFiles(result.data)
      setSnapshot(result.data)
      setDraftFiles(nextNorm.files)
      setActiveFile((prev) =>
        prev === RENDERED_TAB_KEY || nextNorm.files[prev] !== undefined
          ? prev
          : nextNorm.primaryKey,
      )
      setEditing(false)
      setReview(false)
      setCommit('')
      setPendingApprovalRes(null)
      setLoadError('')
      mutation.reset()
    } else {
      setLoadError(extractErrorMessage(result.error))
    }
  }

  if (!valid)
    return (
      <Alert
        type="info"
        showIcon
        message="尚未绑定 GitOps 配置目录"
        description="请先核对当前环境 GitOps 仓库和绑定状态。"
      />
    )
  if (query.isLoading && !snapshot) return <Skeleton active paragraph={{ rows: 4 }} title={false} />
  if (!snapshot || !normalizedBaseline) {
    const status = axios.isAxiosError(query.error) ? query.error.response?.status : undefined
    if (status === 404 || status === 409)
      return (
        <Alert
          type="info"
          showIcon
          message="该环境暂无可编辑的部署配置"
          description={extractErrorMessage(query.error)}
        />
      )
    return (
      <Alert
        type="error"
        message="读取部署配置失败"
        description={extractErrorMessage(query.error)}
        action={<Button onClick={() => void query.refetch()}>重试</Button>}
      />
    )
  }

  const envTheme = resolveEnvColorTheme(envDisplay, env?.is_production)
  const displayFileName = isRenderedTab ? 'rendered.yaml' : activeFile
  const fullBreadcrumbPath = `${snapshot.repo_url} / ${snapshot.branch} / ${kustomizeDir}/${displayFileName}`

  const fileTabItems = [
    ...Object.keys(draftFiles).map((fileKey) => {
      const fileModified = draftFiles[fileKey] !== (normalizedBaseline.files[fileKey] ?? '')
      return {
        key: fileKey,
        label: (
          <Space size={6}>
            <FileTextOutlined />
            <span className="ud-mono">{fileKey}</span>
            {fileModified && <Tag color="orange" style={{ marginInlineEnd: 0 }}>已改</Tag>}
          </Space>
        ),
      }
    }),
    ...(renderedPreview || normalizedBaseline.isMultiFile
      ? [
          {
            key: RENDERED_TAB_KEY,
            label: (
              <Space size={6}>
                <EyeOutlined />
                <span className="ud-mono">rendered.yaml</span>
                <Tag style={{ marginInlineEnd: 0 }}>只读预览</Tag>
              </Space>
            ),
          },
        ]
      : []),
  ]

  const primarySubmitText = requiresApproval ? '提交 YAML 变更审批' : '同步 GitLab'

  return (
    <Space direction="vertical" size={14} style={{ width: '100%' }}>
      {/* 4 层防混淆第 4 层：顶部常驻完整路径面包屑 + 环境强色标警示条 */}
      <div
        data-testid="yaml-env-color-banner"
        style={{
          padding: '12px 14px',
          borderRadius: 10,
          border: envTheme.border,
          background: envTheme.bg,
          display: 'flex',
          flexDirection: 'column',
          gap: 6,
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', flexWrap: 'wrap', gap: 8 }}>
          <Space size={8} wrap>
            <Tag color={envTheme.tagColor} style={{ marginInlineEnd: 0, fontWeight: 700 }}>
              {envTheme.tier}（{envDisplay}）
            </Tag>
            <Typography.Text
              code
              copyable={{ text: fullBreadcrumbPath }}
              style={{ fontSize: 12.5, fontFamily: fontMono, wordBreak: 'break-all' }}
            >
              {fullBreadcrumbPath}
            </Typography.Text>
          </Space>
          {snapshot.last_commit_id && (
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              基线 Commit：<Typography.Text code>{snapshot.last_commit_id.slice(0, 8)}</Typography.Text>
            </Typography.Text>
          )}
        </div>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          {envTheme.hint}
        </Typography.Text>
      </div>

      {snapshot.deployment_config && (
        <div
          style={{
            padding: '12px 14px',
            borderRadius: 10,
            border: '1px solid var(--ud-border)',
            background: 'var(--ud-bg-faint)',
            display: 'flex',
            flexWrap: 'wrap',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 12,
          }}
        >
          <Space size={16} wrap>
            <div>
              <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block' }}>
                当前环境常用运行参数{environmentName ? `（${environmentName}）` : ''}
              </Typography.Text>
              <Space size={12} wrap style={{ marginTop: 4 }}>
                <Tag color="blue" style={{ marginInlineEnd: 0 }}>
                  {snapshot.deployment_config.hpa_managed
                    ? '副本数：HPA 动态接管'
                    : `副本数：${snapshot.deployment_config.replicas}`}
                </Tag>
                {snapshot.deployment_config.containers.map((c) => (
                  <Tag key={c.name} style={{ marginInlineEnd: 0 }}>
                    {snapshot.deployment_config!.containers.length > 1 ? `${c.name} · ` : ''}
                    CPU {c.cpu_request ? `${c.cpu_request}~` : ''}
                    {c.cpu_limit || '不限'} / 内存 {c.memory_request ? `${c.memory_request}~` : ''}
                    {c.memory_limit || '不限'}
                  </Tag>
                ))}
              </Space>
            </div>
          </Space>
          <Space size={8} wrap>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              日常扩缩容、配额、环境变量与探针推荐走可视化抽屉；高级路由或完整清单在下方编辑多文件 YAML。
            </Typography.Text>
            {onOpenRuntimeConfig && (
              <Button size="small" icon={<SettingOutlined />} onClick={onOpenRuntimeConfig}>
                打开运行配置抽屉
              </Button>
            )}
          </Space>
        </div>
      )}

      {snapshot.env_note ? <Alert type="warning" showIcon message={snapshot.env_note} /> : null}

      <Collapse
        size="small"
        items={[
          {
            key: 'gitops-meta',
            label: (
              <Space size={8} wrap>
                <span>高级：GitOps 配置仓库与目录元信息</span>
                <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                  {snapshot.branch} · {kustomizeDir}
                </Typography.Text>
              </Space>
            ),
            children: (
              <Descriptions bordered size="small" column={2}>
                <Descriptions.Item label="配置仓库" span={2}>
                  {snapshot.repo_url}
                </Descriptions.Item>
                <Descriptions.Item label="分支">{snapshot.branch}</Descriptions.Item>
                <Descriptions.Item label="环境配置目录">{kustomizeDir}</Descriptions.Item>
                <Descriptions.Item label="当前查看文件">
                  {kustomizeDir}/{displayFileName}
                </Descriptions.Item>
                <Descriptions.Item label="基线 Commit SHA">
                  <Typography.Text copyable>{snapshot.last_commit_id}</Typography.Text>
                </Descriptions.Item>
              </Descriptions>
            ),
          },
        ]}
      />

      {effectiveReadOnlyReason ? (
        <Alert type="warning" showIcon message={effectiveReadOnlyReason} />
      ) : null}
      {requiresApproval && (
        <Alert
          type="info"
          showIcon
          icon={<SafetyCertificateOutlined />}
          message="当前环境已开启变更审批闭环：编辑 YAML 后将生成含 krusty 渲染 Diff 的变更审批单，审批通过后落库生效。"
        />
      )}
      {!permitted ? (
        <Typography.Text type="secondary">
          仅有应用编辑和部署权限的应用负责人（owner）或管理员可提交。
        </Typography.Text>
      ) : null}
      {loadError ? <Alert type="error" message={loadError} /> : null}
      {yamlSyntaxError ? (
        <Alert
          type="error"
          showIcon
          icon={<WarningOutlined />}
          message={`YAML 本地语法预检未通过：${yamlSyntaxError}`}
        />
      ) : null}
      {isConflict409 ? (
        <Alert
          type="warning"
          showIcon
          message="检测到 GitLab 基线版本冲突（409 乐观锁保护已触发）"
          description="其他人或外部 Git 提交刚刚更新了本环境配置目录，已阻止覆盖提交。请先复制暂存您的修改，再点击右侧「刷新最新基线」获取最新 Commit 后合并提交。"
          action={
            <Button
              size="small"
              type="primary"
              icon={<ReloadOutlined />}
              onClick={() =>
                Modal.confirm({
                  title: '刷新最新基线将重置当前未提交草稿，确定继续吗？',
                  okText: '刷新最新基线',
                  cancelText: '返回复制草稿',
                  onOk: reload,
                })
              }
            >
              刷新最新基线
            </Button>
          }
        />
      ) : null}
      {pendingApprovalRes ? (
        <Alert
          type="success"
          showIcon
          message="YAML 变更审批单已提交"
          description="批准前不会改动 GitLab 线上文件；审批通过瞬间将携带基线 Commit 乐观锁提交至仓库。"
          action={
            <Button
              size="small"
              type="primary"
              onClick={() => navigate('/deployments/pending-approvals')}
            >
              前往待审批中心
            </Button>
          }
        />
      ) : null}
      {commit ? (
        <Alert
          type="success"
          showIcon
          message="已提交到 GitLab"
          description={
            <>
              提交版本：<Typography.Text copyable>{commit}</Typography.Text>。集群同步结果请在
              ArgoCD 查看。
            </>
          }
        />
      ) : null}

      <Tabs
        size="small"
        activeKey={activeFile}
        onChange={setActiveFile}
        items={fileTabItems}
        style={{ marginBottom: -6 }}
      />

      <Space wrap>
        {!editing ? (
          <Button
            disabled={!permitted || !!effectiveReadOnlyReason || isRenderedTab}
            onClick={() => {
              setEditing(true)
              setCommit('')
              setPendingApprovalRes(null)
            }}
          >
            编辑 YAML
          </Button>
        ) : (
          <>
            <Button
              type="primary"
              disabled={!dirty || !permitted || !!effectiveReadOnlyReason || !!yamlSyntaxError || isRenderedTab}
              onClick={() => {
                mutation.reset()
                setReview(true)
              }}
            >
              {primarySubmitText}
            </Button>
            <Button
              onClick={() => {
                if (dirty)
                  Modal.confirm({
                    title: '放弃未提交的修改？',
                    onOk: () => {
                      setDraftFiles(normalizedBaseline.files)
                      setEditing(false)
                    },
                  })
                else setEditing(false)
              }}
            >
              取消编辑
            </Button>
          </>
        )}
        <Button
          loading={query.isFetching}
          disabled={mutation.isPending}
          onClick={() => {
            if (dirty)
              Modal.confirm({ title: '重新加载会丢弃未提交修改，是否继续？', onOk: reload })
            else void reload()
          }}
        >
          重新加载
        </Button>
        {normalizedBaseline?.isMultiFile && env?.env_type !== 'host' && permitted && !effectiveReadOnlyReason && (
          <Button
            icon={<CloudDownloadOutlined />}
            disabled={mutation.isPending}
            onClick={() => void openDiscoverNetworkModal()}
          >
            从集群补录 Service / Ingress
          </Button>
        )}
        {isRenderedTab ? (
          <Tag color="geekblue">最终渲染预览（krusty 合并输出 · 只读）</Tag>
        ) : dirty ? (
          <Tag color="orange">未提交修改（{modifiedFileKeys.length} 个文件）</Tag>
        ) : (
          <Tag>与已加载版本一致</Tag>
        )}
      </Space>

      {/* 带行号的暗色主题 YAML 代码编辑器，编辑态支持 Tab 2 空格缩进 */}
      <div
        style={{
          display: 'flex',
          alignItems: 'stretch',
          height: editorHeight,
          borderRadius: 10,
          overflow: 'hidden',
          border: '1px solid var(--ud-border)',
          background: '#0D1117',
        }}
      >
        <div
          ref={gutterRef}
          aria-hidden="true"
          style={{
            padding: '14px 10px',
            height: '100%',
            boxSizing: 'border-box',
            overflow: 'hidden',
            background: '#0D1117',
            borderRight: '1px solid rgba(201, 209, 217, 0.14)',
            color: 'rgba(201, 209, 217, 0.58)',
            fontFamily: fontMono,
            fontSize: 12.5,
            lineHeight: '20px',
            fontVariantNumeric: 'tabular-nums',
            textAlign: 'right',
            userSelect: 'none',
            minWidth: 48,
            flexShrink: 0,
          }}
        >
          {Array.from({ length: lineCount }, (_, idx) => (
            <div key={idx + 1} style={{ height: 20, lineHeight: '20px' }}>
              {idx + 1}
            </div>
          ))}
        </div>
        <Input.TextArea
          aria-label="values YAML"
          className="ud-yaml-dark"
          value={activeContent}
          readOnly={!editing || isRenderedTab || mutation.isPending}
          spellCheck={false}
          onScroll={(e) => {
            if (gutterRef.current) {
              gutterRef.current.scrollTop = e.currentTarget.scrollTop
            }
          }}
          onChange={(e) => updateActiveContent(e.target.value)}
          onKeyDown={(e) => {
            if (!editing || isRenderedTab || mutation.isPending || e.key !== 'Tab') return
            e.preventDefault()
            const target = e.currentTarget
            const start = target.selectionStart ?? activeContent.length
            const end = target.selectionEnd ?? activeContent.length
            const next = `${activeContent.slice(0, start)}  ${activeContent.slice(end)}`
            updateActiveContent(next)
            window.requestAnimationFrame(() => {
              target.selectionStart = start + 2
              target.selectionEnd = start + 2
            })
          }}
          style={{
            tabSize: 2,
            border: 'none',
            borderRadius: 0,
            padding: '14px 16px',
            height: '100%',
            boxSizing: 'border-box',
            resize: 'none',
            lineHeight: '20px',
            fontSize: 12.5,
            fontFamily: fontMono,
            whiteSpace: 'pre',
            overflowX: 'auto',
            overflowY: 'auto',
            background: '#0D1117',
            flex: 1,
            minWidth: 0,
          }}
        />
      </div>

      <Modal
        title={requiresApproval ? '确认提交 YAML 变更审批' : '确认同步 GitLab'}
        open={review}
        width="min(1000px, 94vw)"
        okText={requiresApproval ? '提交审批单' : '确认提交'}
        cancelText="返回编辑"
        confirmLoading={mutation.isPending}
        closable={!mutation.isPending}
        maskClosable={false}
        cancelButtonProps={{ disabled: mutation.isPending }}
        onCancel={() => setReview(false)}
        onOk={() => mutation.mutate()}
      >
        <Space direction="vertical" style={{ width: '100%' }} size={14}>
          <Alert
            type={env?.is_production ? 'error' : 'warning'}
            showIcon
            message={
              requiresApproval
                ? `目标：${snapshot.branch} 分支 · ${kustomizeDir}（需经审批通过后写入 GitLab）`
                : `提交到 ${snapshot.branch} 分支：${kustomizeDir}`
            }
            description="服务端提交前将执行 krusty 纯内存 Kustomize 试渲染门禁与 base_commit_sha 乐观锁校验，语法或合并非法将被直接拦截。"
          />
          {removedNetworkResources.length > 0 && (
            <Alert
              type="error"
              showIcon
              message={`高危 Prune 预警：本次提交移除了 ${removedNetworkResources.join('、')} 资源引用`}
              description="若该环境已开启 ArgoCD 自动同步（prune: true），提交生效后集群中对应的 Service/Ingress 路由资源将被直接删除，可能导致业务访问中断，请务必确认！"
            />
          )}
          <Input
            aria-label="提交说明"
            placeholder={`update(${envDisplay}/${app.name}): update kustomize manifests`}
            value={commitMessage}
            maxLength={500}
            onChange={(e) => setCommitMessage(e.target.value)}
            disabled={mutation.isPending}
          />
          {unifiedDiff && (
            <div>
              <Typography.Text strong style={{ display: 'block', marginBottom: 6 }}>
                变更差异预览（Unified Diff）
              </Typography.Text>
              <DiffView diff={unifiedDiff} details={[]} />
            </div>
          )}
          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(260px, 1fr))', gap: 12 }}>
            <div>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                修改前全文（{displayFileName}）
              </Typography.Text>
              <Input.TextArea
                aria-label="修改前"
                readOnly
                value={baselineActiveContent}
                rows={6}
                style={{ fontFamily: fontMono, fontSize: 12, marginTop: 4 }}
              />
            </div>
            <div>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                修改后全文（{displayFileName}）
              </Typography.Text>
              <Input.TextArea
                aria-label="修改后"
                readOnly
                value={activeContent}
                rows={6}
                style={{ fontFamily: fontMono, fontSize: 12, marginTop: 4 }}
              />
            </div>
          </div>
          {mutation.isError ? (
            <Alert
              type={isConflict409 ? 'warning' : 'error'}
              showIcon
              message={
                isConflict409
                  ? `乐观锁基线冲突（409）：${extractErrorMessage(mutation.error)}`
                  : extractErrorMessage(mutation.error)
              }
              description="编辑内容已保留。若基线版本冲突，请先复制修改内容，点击刷新最新基线后再合并提交。"
              action={
                isConflict409 ? (
                  <Button size="small" onClick={() => void reload()}>
                    刷新最新基线
                  </Button>
                ) : undefined
              }
            />
          ) : null}
        </Space>
      </Modal>

      <Modal
        title="从集群补录伴生 Service / Ingress"
        open={discoverOpen}
        width="min(680px, 94vw)"
        okText="载入到编辑器草稿"
        cancelText="取消"
        okButtonProps={{ disabled: discoverLoading || selectedCompanions.length === 0 }}
        onCancel={() => setDiscoverOpen(false)}
        onOk={applySelectedCompanionsToDraft}
        destroyOnHidden
      >
        <Space direction="vertical" style={{ width: '100%' }} size={12}>
          <Alert
            type="info"
            showIcon
            message="安全补录说明"
            description="平台将自动清洗 ClusterIP、Finalizers 与旧 ArgoCD 追踪注解，拦截多服务共享网关 Ingress 与跨应用托管冲突；载入草稿后仍需您核对 Diff 并走统一的 GitOps 提交/审批流程。"
          />
          {discoverLoading ? (
            <Spin style={{ display: 'block', margin: '32px auto' }} tip="正在从目标集群探测伴生 Service / Ingress…" />
          ) : discoverError ? (
            <Alert type="error" showIcon message={`探测失败：${discoverError}`} />
          ) : (discoverResult?.items ?? []).length === 0 ? (
            <Alert
              type="warning"
              showIcon
              message="目标集群中未探测到与该工作负载匹配的伴生 Service 或 Ingress"
            />
          ) : (
            <Space direction="vertical" style={{ width: '100%' }} size={8}>
              {(discoverResult?.items ?? []).map((item) => {
                const checked = selectedCompanions.includes(item.file_name)
                return (
                  <div
                    key={`${item.kind}-${item.name}`}
                    style={{
                      padding: '10px 12px',
                      borderRadius: 8,
                      border: '1px solid var(--ud-border)',
                      background: item.importable ? 'var(--ud-bg-faint)' : undefined,
                      opacity: item.importable ? 1 : 0.78,
                    }}
                  >
                    <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
                      <Checkbox
                        checked={checked}
                        disabled={!item.importable}
                        onChange={(e) => {
                          setSelectedCompanions((prev) =>
                            e.target.checked
                              ? [...prev, item.file_name]
                              : prev.filter((f) => f !== item.file_name),
                          )
                        }}
                      >
                        <Space size={6} wrap>
                          <Tag color={item.kind === 'Ingress' ? 'purple' : 'blue'} style={{ marginInlineEnd: 0 }}>
                            {item.kind}
                          </Tag>
                          <Typography.Text strong className="ud-mono">
                            {item.name}
                          </Typography.Text>
                          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                            → {item.file_name}
                          </Typography.Text>
                        </Space>
                      </Checkbox>
                      {item.already_managed ? (
                        <Tag color="success" style={{ marginInlineEnd: 0 }}>
                          已纳入 GitOps
                        </Tag>
                      ) : item.is_shared ? (
                        <Tag color="error" style={{ marginInlineEnd: 0 }}>
                          共享网关 · 禁止导入
                        </Tag>
                      ) : item.conflict_reason ? (
                        <Tag color="error" style={{ marginInlineEnd: 0 }}>
                          托管冲突 · 禁止导入
                        </Tag>
                      ) : (
                        <Tag color="cyan" style={{ marginInlineEnd: 0 }}>
                          可安全补录
                        </Tag>
                      )}
                    </div>
                    <div style={{ marginLeft: 24, marginTop: 4 }}>
                      <Typography.Text type="secondary" className="ud-mono" style={{ fontSize: 12 }}>
                        {item.summary}
                      </Typography.Text>
                      {item.conflict_reason && (
                        <div style={{ marginTop: 4 }}>
                          <Typography.Text type="danger" style={{ fontSize: 12 }}>
                            {item.conflict_reason}
                          </Typography.Text>
                        </div>
                      )}
                    </div>
                  </div>
                )
              })}
            </Space>
          )}
        </Space>
      </Modal>
    </Space>
  )
}
