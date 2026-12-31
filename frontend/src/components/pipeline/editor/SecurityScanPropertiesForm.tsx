import { useQuery } from '@tanstack/react-query'
import { Alert, Form, Input, InputNumber, Select, Switch } from 'antd'
import { getSecurityScannersSummary, listBaseImageOptions, listBuildCredentialOptions } from '../../../api/settings'
import type { PipelineNodeType } from '../../../types/pipeline'

interface SecurityScanPropertiesFormProps {
  nodeType: PipelineNodeType
  config: Record<string, unknown>
  str: (key: string) => string
  setConfig: (key: string, value: unknown) => void
}

interface RichSelectOption {
  value: string
  label: string
  desc: string
}

const POLICY_OPTIONS: RichSelectOption[] = [
  {
    value: 'advisory',
    label: '旁路告警放行',
    desc: '检出风险标黄 UNSTABLE，不阻断部署',
  },
  {
    value: 'enforcing',
    label: '严格阻断门禁',
    desc: '检出异常或超阈值立即中止下游发布',
  },
]

const PROJECT_TYPE_OPTIONS: RichSelectOption[] = [
  {
    value: 'auto',
    label: '自动识别',
    desc: '按 pom.xml / package.json 自动判定工程类型',
  },
  {
    value: 'java',
    label: 'Java 工程',
    desc: '自动关联字节码与上游 CodeQL SARIF 报告',
  },
  {
    value: 'frontend',
    label: '前端工程',
    desc: 'TS / JS / Vue / React（自动排除构建产物目录）',
  },
]

function renderRichOption(opt: { data: RichSelectOption }) {
  return (
    <div style={{ padding: '2px 0', whiteSpace: 'normal', lineHeight: 1.4 }}>
      <div style={{ fontWeight: 500 }}>{opt.data.label}</div>
      <div style={{ fontSize: 12, color: 'var(--ud-text-tertiary, #64748b)' }}>{opt.data.desc}</div>
    </div>
  )
}

const RICH_DROPDOWN_STYLE = { minWidth: 280, maxWidth: 360 }
const WIDE_DROPDOWN_STYLE = { minWidth: 300, maxWidth: 480 }

function boolVal(config: Record<string, unknown>, key: string, defaultVal: boolean): boolean {
  const v = config[key]
  if (typeof v === 'boolean') return v
  if (typeof v === 'string') {
    const t = v.trim().toLowerCase()
    if (t === 'true' || t === '1') return true
    if (t === 'false' || t === '0') return false
  }
  return defaultVal
}

export default function SecurityScanPropertiesForm({
  nodeType,
  config,
  str,
  setConfig,
}: SecurityScanPropertiesFormProps) {
  const summaryQuery = useQuery({
    queryKey: ['security-scanners-summary'],
    queryFn: getSecurityScannersSummary,
    staleTime: 60_000,
    retry: false,
  })
  const credsQuery = useQuery({
    queryKey: ['build-credential-options'],
    queryFn: listBuildCredentialOptions,
    enabled: nodeType === 'java_compile' || nodeType === 'murphysec_scan' || nodeType === 'codeql_scan',
    staleTime: 60_000,
    retry: false,
  })
  const baseImagesQuery = useQuery({
    queryKey: ['base-image-options'],
    queryFn: listBaseImageOptions,
    enabled: nodeType === 'java_compile',
    staleTime: 60_000,
    retry: false,
  })

  const mavenCredOptions = (credsQuery.data ?? [])
    .filter((c) => c.type === 'maven_settings')
    .map((c) => ({ value: c.id, label: `${c.name}${c.remarks ? `（${c.remarks}）` : ''}` }))

  const mavenImageOptions = (baseImagesQuery.data ?? []).map((img) => ({
    value: img.image_ref,
    label: `${img.name} (${img.image_ref})`,
  }))

  const summary = summaryQuery.data

  if (nodeType === 'java_compile') {
    return (
      <>
        <Form.Item
          label="Maven 编译镜像"
          style={{ marginBottom: 10 }}
          extra={`留空默认使用全局镜像：${summary?.default_maven_image || 'JDK 17 + Maven 3.8.7'}`}
        >
          <Select
            allowClear
            showSearch
            optionFilterProp="label"
            placeholder="留空继承平台默认 JDK17 Maven 镜像"
            value={str('maven_image') || undefined}
            onChange={(v) => setConfig('maven_image', v ?? '')}
            options={mavenImageOptions}
            popupMatchSelectWidth={false}
            dropdownStyle={WIDE_DROPDOWN_STYLE}
            style={{ width: '100%' }}
          />
        </Form.Item>
        <Form.Item
          className="ud-props-wide"
          label="Maven 编译命令"
          style={{ marginBottom: 10 }}
          extra="绑定 Maven settings.xml 凭证后，执行器会自动注入 -s settings.xml"
        >
          <Input
            data-testid="prop-javac-cmd"
            placeholder="mvn clean package -Dmaven.test.skip=true -B"
            value={str('compile_cmd')}
            onChange={(e) => setConfig('compile_cmd', e.target.value)}
          />
        </Form.Item>
        <Form.Item label="Maven 私服凭证 (settings.xml)" style={{ marginBottom: 10 }}>
          <Select
            allowClear
            placeholder="留空继承流水线构建凭证或使用默认源"
            options={mavenCredOptions}
            value={str('maven_credential_id') || undefined}
            onChange={(v) => setConfig('maven_credential_id', v ?? '')}
            popupMatchSelectWidth={false}
            dropdownStyle={WIDE_DROPDOWN_STYLE}
            style={{ width: '100%' }}
          />
        </Form.Item>
        <Form.Item
          label="产物目录 (JAR_PATH，可选)"
          style={{ marginBottom: 10 }}
          extra="单模块留空自动识别 target；多模块可填如 service-api/target"
        >
          <Input
            placeholder="自动识别 target 或 */target"
            value={str('jar_path')}
            onChange={(e) => setConfig('jar_path', e.target.value)}
          />
        </Form.Item>
        <Form.Item label="无侵入采集 CodeQL 数据库" style={{ marginBottom: 10 }}>
          <Switch
            checked={boolVal(config, 'collect_codeql_db', true)}
            onChange={(v) => setConfig('collect_codeql_db', v)}
          />
        </Form.Item>
        <Form.Item
          label="自动开启 CodeQL 采集的分支规则"
          style={{ marginBottom: 10 }}
          extra="逗号分隔通配符；其他分支默认仅执行普通 Maven 快速编译（也可在触发构建弹窗手动开启）"
        >
          <Input
            placeholder="release/*,hotfix/*,master,main"
            value={str('auto_enable_branches')}
            onChange={(e) => setConfig('auto_enable_branches', e.target.value)}
          />
        </Form.Item>
        <Form.Item label="采集异常策略" style={{ marginBottom: 10 }}>
          <Select
            value={str('policy') || 'advisory'}
            options={POLICY_OPTIONS}
            optionRender={renderRichOption}
            popupMatchSelectWidth={false}
            dropdownStyle={RICH_DROPDOWN_STYLE}
            style={{ width: '100%' }}
            onChange={(v) => setConfig('policy', v)}
          />
        </Form.Item>
      </>
    )
  }

  if (nodeType === 'murphysec_scan') {
    return (
      <>
        {summary && !summary.murphysec_configured && (
          <Alert
            className="ud-props-wide"
            type="warning"
            showIcon
            style={{ marginBottom: 10 }}
            message="全局墨菲安全 API Token 尚未配置，请管理员前往「系统设置 → 安全扫描集成」填写。"
          />
        )}
        <Form.Item label="门禁策略" style={{ marginBottom: 10 }}>
          <Select
            value={str('policy') || 'advisory'}
            options={POLICY_OPTIONS}
            optionRender={renderRichOption}
            popupMatchSelectWidth={false}
            dropdownStyle={RICH_DROPDOWN_STYLE}
            style={{ width: '100%' }}
            onChange={(v) => setConfig('policy', v)}
          />
        </Form.Item>
        <Form.Item
          label="归属项目组 (projects-name)"
          style={{ marginBottom: 10 }}
          extra="留空自动继承全局默认项目组或按 Git 仓库一级组名归类"
        >
          <Input
            placeholder="留空自动推导"
            value={str('projects_name')}
            onChange={(e) => setConfig('projects_name', e.target.value)}
          />
        </Form.Item>
        <Form.Item label="Maven 私服凭证 (可选)" style={{ marginBottom: 10 }}>
          <Select
            allowClear
            placeholder="Java 项目解析私服依赖树时可绑定 settings.xml"
            options={mavenCredOptions}
            value={str('maven_credential_id') || undefined}
            onChange={(v) => setConfig('maven_credential_id', v ?? '')}
            popupMatchSelectWidth={false}
            dropdownStyle={WIDE_DROPDOWN_STYLE}
            style={{ width: '100%' }}
          />
        </Form.Item>
        <Form.Item label="默认随构建开启" style={{ marginBottom: 10 }}>
          <Switch
            checked={boolVal(config, 'default_enabled', true)}
            onChange={(v) => setConfig('default_enabled', v)}
          />
        </Form.Item>
        <Form.Item label="启用深度漏洞可达性分析 (--deep)" style={{ marginBottom: 10 }}>
          <Switch
            checked={boolVal(config, 'deep_scan', false)}
            onChange={(v) => setConfig('deep_scan', v)}
          />
        </Form.Item>
        <Form.Item label="分支过滤（可选，如 release/*,master）" style={{ marginBottom: 10 }}>
          <Input
            placeholder="留空表示所有分支均生效"
            value={str('branch_filter')}
            onChange={(e) => setConfig('branch_filter', e.target.value)}
          />
        </Form.Item>
      </>
    )
  }

  if (nodeType === 'codeql_scan') {
    return (
      <>
        {summary && summary.monkeycode_enabled && !summary.monkeycode_configured && (
          <Alert
            className="ud-props-wide"
            type="info"
            showIcon
            style={{ marginBottom: 10 }}
            message="CodeQL SARIF 归档已就绪；如需同步创建 MonkeyCode AI 审计任务，请在「系统设置 → 安全扫描集成」补充 MonkeyCode Token 与 OBS AK/SK。"
          />
        )}
        <Form.Item label="门禁策略" style={{ marginBottom: 10 }}>
          <Select
            value={str('policy') || 'advisory'}
            options={POLICY_OPTIONS}
            optionRender={renderRichOption}
            popupMatchSelectWidth={false}
            dropdownStyle={RICH_DROPDOWN_STYLE}
            style={{ width: '100%' }}
            onChange={(v) => setConfig('policy', v)}
          />
        </Form.Item>
        <Form.Item
          label="自动开启扫描的分支规则"
          style={{ marginBottom: 10 }}
          extra="与上游 Java 编译节点保持一致；未命中分支将自动直通跳过，不阻塞下游 SonarQube"
        >
          <Input
            placeholder="release/*,hotfix/*,master,main"
            value={str('auto_enable_branches')}
            onChange={(e) => setConfig('auto_enable_branches', e.target.value)}
          />
        </Form.Item>
        <Form.Item label="同步上报 MonkeyCode AI 白盒审计" style={{ marginBottom: 10 }}>
          <Switch
            checked={boolVal(config, 'enable_monkeycode', true)}
            onChange={(v) => setConfig('enable_monkeycode', v)}
          />
        </Form.Item>
        {str('policy') === 'enforcing' && (
          <Form.Item label="阻断允许的最大漏洞数" style={{ marginBottom: 10 }}>
            <InputNumber
              min={0}
              max={1000}
              style={{ width: '100%' }}
              value={typeof config.max_allowed_issues === 'number' ? config.max_allowed_issues : Number(str('max_allowed_issues') || 0)}
              onChange={(v) => setConfig('max_allowed_issues', v == null ? 0 : Number(v))}
            />
          </Form.Item>
        )}
        <Form.Item label="分析线程数（留空按全局默认 2）" style={{ marginBottom: 10 }}>
          <InputNumber
            min={1}
            max={16}
            style={{ width: '100%' }}
            placeholder="2"
            value={str('threads') ? Number(str('threads')) : undefined}
            onChange={(v) => setConfig('threads', v == null ? '' : String(v))}
          />
        </Form.Item>
        <Form.Item label="内存上限 MB（留空按全局默认 4096）" style={{ marginBottom: 10 }}>
          <InputNumber
            min={2048}
            max={32768}
            step={512}
            style={{ width: '100%' }}
            placeholder="4096"
            value={str('ram_mb') ? Number(str('ram_mb')) : undefined}
            onChange={(v) => setConfig('ram_mb', v == null ? '' : String(v))}
          />
        </Form.Item>
      </>
    )
  }

  if (nodeType === 'sonarqube_scan') {
    return (
      <>
        {summary && !summary.sonarqube_configured && (
          <Alert
            className="ud-props-wide"
            type="warning"
            showIcon
            style={{ marginBottom: 10 }}
            message="全局 SonarQube Token 尚未配置，请管理员前往「系统设置 → 安全扫描集成」填写。"
          />
        )}
        <Form.Item label="工程类型" style={{ marginBottom: 10 }}>
          <Select
            value={str('project_type') || 'auto'}
            options={PROJECT_TYPE_OPTIONS}
            optionRender={renderRichOption}
            popupMatchSelectWidth={false}
            dropdownStyle={RICH_DROPDOWN_STYLE}
            style={{ width: '100%' }}
            onChange={(v) => setConfig('project_type', v)}
          />
        </Form.Item>
        <Form.Item label="门禁策略" style={{ marginBottom: 10 }}>
          <Select
            value={str('policy') || 'advisory'}
            options={POLICY_OPTIONS}
            optionRender={renderRichOption}
            popupMatchSelectWidth={false}
            dropdownStyle={RICH_DROPDOWN_STYLE}
            style={{ width: '100%' }}
            onChange={(v) => setConfig('policy', v)}
          />
        </Form.Item>
        <Form.Item
          label="自定义 ProjectKey（强烈建议留空自动派生）"
          style={{ marginBottom: 10 }}
          extra="留空按原 Jenkins 规范 <git组:仓库名:应用名> 自动派生，无缝延续 Sonar 历史趋势"
        >
          <Input
            placeholder="留空自动派生"
            value={str('project_key')}
            onChange={(e) => setConfig('project_key', e.target.value)}
          />
        </Form.Item>
        <Form.Item label="扫描源码目录 (sonar.sources，可选)" style={{ marginBottom: 10 }}>
          <Input
            placeholder="Java 默认 src/main，前端默认 ."
            value={str('sources')}
            onChange={(e) => setConfig('sources', e.target.value)}
          />
        </Form.Item>
        <Form.Item label="等待 Quality Gate 质量门禁裁决" style={{ marginBottom: 10 }}>
          <Switch
            checked={boolVal(config, 'wait_quality_gate', str('policy') === 'enforcing')}
            onChange={(v) => setConfig('wait_quality_gate', v)}
          />
        </Form.Item>
        <Form.Item label="默认随构建开启" style={{ marginBottom: 10 }}>
          <Switch
            checked={boolVal(config, 'default_enabled', true)}
            onChange={(v) => setConfig('default_enabled', v)}
          />
        </Form.Item>
      </>
    )
  }

  return null
}
