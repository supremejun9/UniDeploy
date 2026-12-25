import type {
  Application,
  ApplicationGitOpsBinding,
  TakeoverBinding,
} from '../types/application'

/** 按环境解析后的绑定形态：接管绑定 / 主绑定 / 绑定表行 */
export type ApplicationEnvironmentBinding =
  | TakeoverBinding
  | NonNullable<Application['gitops']>
  | ApplicationGitOpsBinding

/**
 * 解析当前环境的 GitOps 绑定，优先级：
 * 1. 该环境接管进行中 → takeover；
 * 2. application_gitops_bindings 中该环境的行（多环境权威来源）；
 * 3. 兼容存量数据回退 applications.gitops 主绑定。
 * 无匹配返回 undefined（非绑定环境，走标准部署路径）。
 */
export function resolveEnvironmentBinding(
  app: Application | undefined,
  environmentId?: string,
): ApplicationEnvironmentBinding | undefined {
  if (!app) return undefined
  if (!environmentId) return app.takeover ?? app.gitops
  if (app.takeover?.environment_id === environmentId) return app.takeover
  const fromTable = app.gitops_bindings?.find((b) => b.environment_id === environmentId)
  if (fromTable) return fromTable
  if (app.gitops?.environment_id === environmentId) return app.gitops
  return undefined
}

const RFC1123_LABEL_RE = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/
const SENSITIVE_ENV_RE =
  /(password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential)/i
const NON_SENSITIVE_ENV_SUFFIX_RE =
  /(_(min|max)_length|_length|_len|_expire(_seconds|_ms|_minutes|_hours|_days)?|_ttl(_seconds|_ms)?|_timeout(_seconds|_ms)?|_path|_file|_dir|_header(_name)?|_name|_type|_enabled|_disabled|_required|_mode|_format|_algorithm|_alg|_issuer|_audience|_prefix|_suffix|_count|_retries|_limit|_policy)$/i
const CREDENTIAL_URI_RE = /[a-z][a-z0-9+.-]*:\/\/[^/\s:@]*:[^/\s@]+@/i
const INLINE_SECRET_FLAG_RE =
  /(?:^|[\s,=;])(?:-D|--)?[a-z0-9_.-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key)\s*=\s*[^\s"'$]+/i

/** 校验 K8s Namespace 等资源名称是否满足 RFC1123 DNS Label 规范（最长 63 字符） */
export function isValidRFC1123Label(value: string): boolean {
  const trimmed = value.trim()
  return trimmed.length > 0 && trimmed.length <= 63 && RFC1123_LABEL_RE.test(trimmed)
}

/** 前端同步检测疑似明文密码/密钥环境变量（与后端 kustomize.IsPlaintextSensitiveEnv 同口径） */
export function isPlaintextSensitiveEnv(name: string, value: string): boolean {
  if (!value.trim()) return false
  const keySensitive =
    SENSITIVE_ENV_RE.test(name.trim()) && !NON_SENSITIVE_ENV_SUFFIX_RE.test(name.trim())
  const valSensitive = CREDENTIAL_URI_RE.test(value) || INLINE_SECRET_FLAG_RE.test(value)
  return keySensitive || valSensitive
}

function parseTagFromImageRef(imageRef?: string | null): string | undefined {
  if (!imageRef) return undefined
  const withoutDigest = imageRef.trim().split('@')[0] ?? ''
  const lastSeg = withoutDigest.split('/').pop() ?? ''
  const colonIdx = lastSeg.lastIndexOf(':')
  if (colonIdx > 0 && colonIdx < lastSeg.length - 1) {
    return lastSeg.slice(colonIdx + 1).trim() || undefined
  }
  return undefined
}

/**
 * S9 / v2.0：从本环境 Kustomize manifest_summary.image、kustomization.yaml patch 或历史 YAML 解析期望镜像 Tag，
 * 避免接管或发布后误取历史失败部署记录里的旧 Tag。
 */
export function extractExpectedImageTag(
  yamlContent?: string | null,
  manifestImage?: string | null,
): string | undefined {
  const fromSummary = parseTagFromImageRef(manifestImage)
  if (fromSummary) return fromSummary
  if (!yamlContent) return undefined
  let inImageBlock = false
  let imageIndent = -1
  for (const rawLine of yamlContent.split(/\r?\n/)) {
    const trimmed = rawLine.trim()
    if (!trimmed || trimmed.startsWith('#')) continue
    // v2.0 Kustomize / Deployment container image: "harbor.example.com/team/app:v1.4.2"
    const containerImg = /^image\s*:\s*(.+)$/.exec(trimmed)
    if (containerImg) {
      const val = containerImg[1].replace(/\s+#.*$/, '').trim().replace(/^['"]|['"]$/g, '').trim()
      if (val) {
        const parsed = parseTagFromImageRef(val)
        if (parsed) return parsed
      }
    }
    const indent = rawLine.length - rawLine.trimStart().length
    if (indent === 0) {
      inImageBlock = /^image\s*:/.test(trimmed)
      imageIndent = inImageBlock ? 0 : -1
      continue
    }
    if (inImageBlock && indent > imageIndent) {
      const m = /^tag\s*:\s*(.+)$/.exec(trimmed)
      if (m) {
        const cleaned = m[1].replace(/\s+#.*$/, '').trim().replace(/^['"]|['"]$/g, '').trim()
        return cleaned || undefined
      }
    }
  }
  return undefined
}
