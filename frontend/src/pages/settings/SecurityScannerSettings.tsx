import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AuditOutlined,
  CheckCircleFilled,
  CloudUploadOutlined,
  ExclamationCircleOutlined,
  LinkOutlined,
  RadarChartOutlined,
  ReloadOutlined,
  SafetyCertificateOutlined,
  SecurityScanOutlined,
  SettingOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Col,
  Collapse,
  Form,
  Input,
  InputNumber,
  Row,
  Select,
  Skeleton,
  Space,
  Switch,
  Tag,
  Typography,
  message,
} from 'antd'
import {
  getSecurityScannersSettings,
  testSecurityScannerConnection,
  updateSecurityScannersSettings,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import QueryState from '../../components/ui/QueryState'
import type { SecurityScannerTestTarget, SecurityScannersSettings } from '../../types/setting'
import SettingsSection from './SettingsSection'

interface SecurityFormValues {
  murphysec_enabled: boolean
  murphysec_server_url: string
  murphysec_api_token: string
  murphysec_default_projects_name: string
  murphysec_scanner_image: string
  murphysec_timeout_minutes: number
  murphysec_allow_insecure_tls: boolean

  sonarqube_enabled: boolean
  sonarqube_server_url: string
  sonarqube_token: string
  sonarqube_scanner_image: string
  sonarqube_allow_insecure_tls: boolean

  codeql_enabled: boolean
  codeql_bundle_image: string
  codeql_analyzer_image: string
  codeql_default_maven_image: string
  codeql_queries_path: string
  codeql_default_threads: number
  codeql_default_ram_mb: number
  codeql_max_concurrent_jobs: number
  codeql_maven_cache_host_path: string

  monkeycode_enabled: boolean
  monkeycode_base_url: string
  monkeycode_allow_insecure_tls: boolean
  monkeycode_api_token: string
  monkeycode_git_identity_id: string
  monkeycode_host_id: string
  monkeycode_image_id: string
  monkeycode_model_id: string
  monkeycode_skill_ids: string[]
  obs_endpoint: string
  obs_bucket: string
  obs_expires_seconds: number
  obs_access_key: string
  obs_secret_key: string
}

function toPayload(v: SecurityFormValues): SecurityScannersSettings {
  return {
    murphysec: {
      enabled: Boolean(v.murphysec_enabled),
      server_url: (v.murphysec_server_url ?? '').trim(),
      api_token: v.murphysec_api_token ?? '',
      token_set: false,
      default_projects_name: (v.murphysec_default_projects_name ?? '').trim(),
      scanner_image: (v.murphysec_scanner_image ?? '').trim(),
      timeout_minutes: Number(v.murphysec_timeout_minutes) || 15,
      allow_insecure_tls: Boolean(v.murphysec_allow_insecure_tls),
    },
    sonarqube: {
      enabled: Boolean(v.sonarqube_enabled),
      server_url: (v.sonarqube_server_url ?? '').trim(),
      token: v.sonarqube_token ?? '',
      token_set: false,
      scanner_image: (v.sonarqube_scanner_image ?? '').trim(),
      allow_insecure_tls: Boolean(v.sonarqube_allow_insecure_tls),
    },
    codeql: {
      enabled: Boolean(v.codeql_enabled),
      bundle_image: (v.codeql_bundle_image ?? '').trim(),
      analyzer_image: (v.codeql_analyzer_image ?? '').trim(),
      default_maven_image: (v.codeql_default_maven_image ?? '').trim(),
      queries_path: (v.codeql_queries_path ?? '').trim(),
      default_threads: Number(v.codeql_default_threads) || 2,
      default_ram_mb: Number(v.codeql_default_ram_mb) || 4096,
      max_concurrent_jobs: Number(v.codeql_max_concurrent_jobs) || 2,
      maven_cache_host_path: (v.codeql_maven_cache_host_path ?? '').trim(),
    },
    monkeycode: {
      enabled: Boolean(v.monkeycode_enabled),
      base_url: (v.monkeycode_base_url ?? '').trim(),
      allow_insecure_tls: Boolean(v.monkeycode_allow_insecure_tls),
      api_token: v.monkeycode_api_token ?? '',
      token_set: false,
      git_identity_id: (v.monkeycode_git_identity_id ?? '').trim(),
      host_id: (v.monkeycode_host_id ?? '').trim(),
      image_id: (v.monkeycode_image_id ?? '').trim(),
      model_id: (v.monkeycode_model_id ?? '').trim(),
      skill_ids: (v.monkeycode_skill_ids ?? []).map((s) => s.trim()).filter(Boolean),
      obs_endpoint: (v.obs_endpoint ?? '').trim(),
      obs_bucket: (v.obs_bucket ?? '').trim(),
      obs_expires_seconds: Number(v.obs_expires_seconds) || 6000,
      obs_access_key: (v.obs_access_key ?? '').trim(),
      obs_secret_key: v.obs_secret_key ?? '',
      obs_secret_key_set: false,
    },
  }
}

const optionalHttpUrlRule = {
  validator: async (_: unknown, value?: string) => {
    const trimmed = (value ?? '').trim()
    if (!trimmed) return
    if (!/^https?:\/\/\S+$/i.test(trimmed)) {
      throw new Error('请输入以 http:// 或 https:// 开头的有效地址')
    }
  },
}

export default function SecurityScannerSettingsPage() {
  const [form] = Form.useForm<SecurityFormValues>()
  const queryClient = useQueryClient()
  const [testingTarget, setTestingTarget] = useState<SecurityScannerTestTarget | null>(null)

  const configQuery = useQuery({
    queryKey: ['security-scanners-settings'],
    queryFn: getSecurityScannersSettings,
  })

  useEffect(() => {
    const d = configQuery.data
    if (!d) return
    form.setFieldsValue({
      murphysec_enabled: d.murphysec.enabled,
      murphysec_server_url: d.murphysec.server_url,
      murphysec_api_token: '',
      murphysec_default_projects_name: d.murphysec.default_projects_name,
      murphysec_scanner_image: d.murphysec.scanner_image,
      murphysec_timeout_minutes: d.murphysec.timeout_minutes,
      murphysec_allow_insecure_tls: d.murphysec.allow_insecure_tls,

      sonarqube_enabled: d.sonarqube.enabled,
      sonarqube_server_url: d.sonarqube.server_url,
      sonarqube_token: '',
      sonarqube_scanner_image: d.sonarqube.scanner_image,
      sonarqube_allow_insecure_tls: d.sonarqube.allow_insecure_tls,

      codeql_enabled: d.codeql.enabled,
      codeql_bundle_image: d.codeql.bundle_image,
      codeql_analyzer_image: d.codeql.analyzer_image,
      codeql_default_maven_image: d.codeql.default_maven_image,
      codeql_queries_path: d.codeql.queries_path,
      codeql_default_threads: d.codeql.default_threads,
      codeql_default_ram_mb: d.codeql.default_ram_mb,
      codeql_max_concurrent_jobs: d.codeql.max_concurrent_jobs,
      codeql_maven_cache_host_path: d.codeql.maven_cache_host_path ?? '',

      monkeycode_enabled: d.monkeycode.enabled,
      monkeycode_base_url: d.monkeycode.base_url,
      monkeycode_allow_insecure_tls: d.monkeycode.allow_insecure_tls,
      monkeycode_api_token: '',
      monkeycode_git_identity_id: d.monkeycode.git_identity_id,
      monkeycode_host_id: d.monkeycode.host_id,
      monkeycode_image_id: d.monkeycode.image_id,
      monkeycode_model_id: d.monkeycode.model_id,
      monkeycode_skill_ids: d.monkeycode.skill_ids ?? [],
      obs_endpoint: d.monkeycode.obs_endpoint,
      obs_bucket: d.monkeycode.obs_bucket,
      obs_expires_seconds: d.monkeycode.obs_expires_seconds,
      obs_access_key: '',
      obs_secret_key: '',
    })
  }, [configQuery.data, form])

  const saveMutation = useMutation({
    mutationKey: ['settings-save'],
    mutationFn: (values: SecurityFormValues) => updateSecurityScannersSettings(toPayload(values)),
    onSuccess: (saved) => {
      message.success('安全扫描集成配置已加密保存并即时热更新生效')
      // 直接写入最新返回快照，避免异步 refetch 在用户继续编辑时覆盖未保存输入
      queryClient.setQueryData(['security-scanners-settings'], saved)
      void queryClient.invalidateQueries({ queryKey: ['security-scanners-summary'] })
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const handleTest = async (target: SecurityScannerTestTarget) => {
    if (testingTarget !== null) return
    setTestingTarget(target)
    try {
      const current = toPayload(form.getFieldsValue(true))
      const res = await testSecurityScannerConnection(target, current)
      if (res.ok) {
        message.success(res.message)
      } else {
        message.warning(res.message)
      }
    } catch (err) {
      message.error(extractErrorMessage(err))
    } finally {
      setTestingTarget(null)
    }
  }

  const d = configQuery.data
  const secretBadge = (configured?: boolean) =>
    configured ? (
      <Tag color="success" icon={<CheckCircleFilled />} style={{ marginInlineEnd: 0 }}>
        密钥已配置
      </Tag>
    ) : (
      <Tag color="warning" icon={<ExclamationCircleOutlined />} style={{ marginInlineEnd: 0 }}>
        待填写密钥
      </Tag>
    )

  return (
    <SettingsSection
      icon={<SafetyCertificateOutlined />}
      title="安全扫描集成 (DevSecOps)"
      description="集中托管 DAG 原生安全与质量扫描节点的服务端地址、工具链镜像与凭据。所有 Token / SK 均采用 AES-256-GCM 加密落库，执行时仅经单次短期 K8s Secret 注入，完全脱离原 Jenkins 运行时。"
      extra={
        <Space>
          <Button
            icon={<ReloadOutlined />}
            onClick={() => void configQuery.refetch()}
            loading={configQuery.isFetching}
          >
            刷新
          </Button>
          <Button
            type="primary"
            loading={saveMutation.isPending}
            onClick={() => form.submit()}
            data-testid="save-security-scanners"
          >
            保存全部配置
          </Button>
        </Space>
      }
    >
      {configQuery.isError ? (
        <QueryState
          isError
          error={configQuery.error}
          errorTitle="安全扫描配置加载失败"
          onRetry={() => void configQuery.refetch()}
          retrying={configQuery.isFetching}
          compact
        />
      ) : null}

      <Alert
        type="info"
        showIcon
        style={{ marginBottom: 16 }}
        message="配置说明：默认扫描器镜像与通用参数已收纳于各卡片「高级配置」中；请按实际环境填写对应服务端地址、API Token（以及 MonkeyCode 环境 ID 与对象存储 AK/SK）并保存后即可在 DAG 流水线中使用。"
      />

      <Form
        form={form}
        layout="vertical"
        className="ud-settings-form-wide"
        onFinish={(vals) => saveMutation.mutate(vals)}
      >
        {configQuery.isLoading ? (
          <Skeleton active paragraph={{ rows: 10 }} title={false} />
        ) : (
          <>
            {/* 1. 墨菲安全 */}
            <div className="ud-settings-subpanel">
              <div className="ud-settings-subpanel-head" style={{ flexWrap: 'wrap' }}>
                <Space size={8} wrap className="ud-settings-subpanel-title">
                  <SecurityScanOutlined style={{ color: '#0284C7' }} />
                  <span>1. 墨菲安全 (MurphySec SCA)</span>
                  {secretBadge(d?.murphysec.token_set)}
                </Space>
                <Space size={10}>
                  <Button
                    size="small"
                    icon={<LinkOutlined />}
                    loading={testingTarget === 'murphysec'}
                    disabled={testingTarget !== null && testingTarget !== 'murphysec'}
                    onClick={() => void handleTest('murphysec')}
                  >
                    测试连接
                  </Button>
                  <Form.Item name="murphysec_enabled" valuePropName="checked" noStyle>
                    <Switch checkedChildren="已启用" unCheckedChildren="停用" />
                  </Form.Item>
                </Space>
              </div>

              <Row gutter={[16, 0]}>
                <Col xs={24} md={12}>
                  <Form.Item
                    name="murphysec_server_url"
                    label="服务端地址"
                    tooltip="对应原 Jenkins 环境变量 MPS_CLI_SERVER"
                    rules={[optionalHttpUrlRule]}
                    style={{ marginBottom: 14 }}
                  >
                    <Input placeholder="https://sca.example.com" />
                  </Form.Item>
                </Col>
                <Col xs={24} md={12}>
                  <Form.Item
                    name="murphysec_api_token"
                    label="API Token"
                    tooltip={
                      d?.murphysec.token_set
                        ? '已加密保存；留空表示保持原 Token，输入 __CLEAR__ 可清空'
                        : '在墨菲安全控制台个人中心生成的访问令牌'
                    }
                    style={{ marginBottom: 14 }}
                  >
                    <Input.Password
                      placeholder={d?.murphysec.token_set ? '••••••••（留空沿用已保存 Token）' : '输入墨菲安全 API Token'}
                      autoComplete="new-password"
                    />
                  </Form.Item>
                </Col>
                <Col xs={24} md={12}>
                  <Form.Item
                    name="murphysec_default_projects_name"
                    label="默认归属项目组"
                    style={{ marginBottom: 14 }}
                  >
                    <Input placeholder="业务系统" />
                  </Form.Item>
                </Col>
                <Col xs={24} md={12}>
                  <Form.Item
                    name="murphysec_timeout_minutes"
                    label="扫描超时（分钟）"
                    style={{ marginBottom: 14 }}
                  >
                    <InputNumber min={1} max={120} style={{ width: '100%' }} />
                  </Form.Item>
                </Col>
              </Row>

              <div className="ud-scanner-toggle-row">
                <div className="ud-scanner-toggle-meta">
                  <span>允许自签 TLS 证书</span>
                  <span className="ud-scanner-toggle-hint">内网自签 HTTPS 证书时开启</span>
                </div>
                <Form.Item name="murphysec_allow_insecure_tls" valuePropName="checked" noStyle>
                  <Switch size="small" />
                </Form.Item>
              </div>

              <Collapse
                ghost
                size="small"
                className="ud-scanner-adv-collapse"
                items={[
                  {
                    key: 'murphysec-adv',
                    forceRender: true,
                    label: (
                      <Space size={6}>
                        <SettingOutlined />
                        <span>高级配置 · 扫描器容器镜像</span>
                        <Tag style={{ marginInlineEnd: 0 }}>已预填</Tag>
                      </Space>
                    ),
                    children: (
                      <Form.Item
                        name="murphysec_scanner_image"
                        label="扫描器容器镜像"
                        style={{ marginBottom: 4 }}
                      >
                        <Input placeholder="unideploy/unideploy-scanner-murphysec:v1" />
                      </Form.Item>
                    ),
                  },
                ]}
              />
            </div>

            {/* 2. SonarQube */}
            <div className="ud-settings-subpanel">
              <div className="ud-settings-subpanel-head" style={{ flexWrap: 'wrap' }}>
                <Space size={8} wrap className="ud-settings-subpanel-title">
                  <RadarChartOutlined style={{ color: '#0F766E' }} />
                  <span>2. SonarQube 代码质量平台</span>
                  {secretBadge(d?.sonarqube.token_set)}
                </Space>
                <Space size={10}>
                  <Button
                    size="small"
                    icon={<LinkOutlined />}
                    loading={testingTarget === 'sonarqube'}
                    disabled={testingTarget !== null && testingTarget !== 'sonarqube'}
                    onClick={() => void handleTest('sonarqube')}
                  >
                    测试连接
                  </Button>
                  <Form.Item name="sonarqube_enabled" valuePropName="checked" noStyle>
                    <Switch checkedChildren="已启用" unCheckedChildren="停用" />
                  </Form.Item>
                </Space>
              </div>

              <Row gutter={[16, 0]}>
                <Col xs={24} md={12}>
                  <Form.Item
                    name="sonarqube_server_url"
                    label="SonarQube 地址"
                    tooltip="对应 SONAR_HOST_URL"
                    rules={[optionalHttpUrlRule]}
                    style={{ marginBottom: 14 }}
                  >
                    <Input placeholder="https://sonarqube.example.com" />
                  </Form.Item>
                </Col>
                <Col xs={24} md={12}>
                  <Form.Item
                    name="sonarqube_token"
                    label="SonarQube Token"
                    tooltip={
                      d?.sonarqube.token_set
                        ? '已加密保存；留空沿用原 Token，输入 __CLEAR__ 可清空'
                        : '建议使用全局分析令牌 (sqa_ / squ_)'
                    }
                    style={{ marginBottom: 14 }}
                  >
                    <Input.Password
                      placeholder={d?.sonarqube.token_set ? '••••••••（留空沿用已保存 Token）' : '输入 SonarQube Token'}
                      autoComplete="new-password"
                    />
                  </Form.Item>
                </Col>
              </Row>

              <div className="ud-scanner-toggle-row">
                <div className="ud-scanner-toggle-meta">
                  <span>允许自签 TLS 证书</span>
                  <span className="ud-scanner-toggle-hint">跳过自签 HTTPS 证书校验</span>
                </div>
                <Form.Item name="sonarqube_allow_insecure_tls" valuePropName="checked" noStyle>
                  <Switch size="small" />
                </Form.Item>
              </div>

              <Collapse
                ghost
                size="small"
                className="ud-scanner-adv-collapse"
                items={[
                  {
                    key: 'sonar-adv',
                    forceRender: true,
                    label: (
                      <Space size={6}>
                        <SettingOutlined />
                        <span>高级配置 · SonarScanner 镜像</span>
                        <Tag style={{ marginInlineEnd: 0 }}>已预填</Tag>
                      </Space>
                    ),
                    children: (
                      <Form.Item
                        name="sonarqube_scanner_image"
                        label="SonarScanner 容器镜像"
                        style={{ marginBottom: 4 }}
                      >
                        <Input placeholder="unideploy/unideploy-scanner-sonar:v1" />
                      </Form.Item>
                    ),
                  },
                ]}
              />
            </div>

            {/* 3. CodeQL */}
            <div className="ud-settings-subpanel">
              <div className="ud-settings-subpanel-head" style={{ flexWrap: 'wrap' }}>
                <Space size={8} wrap className="ud-settings-subpanel-title">
                  <AuditOutlined style={{ color: '#4F46E5' }} />
                  <span>3. CodeQL 静态数据流安全分析引擎</span>
                  <Tag color="processing" style={{ marginInlineEnd: 0 }}>
                    无侵入 initContainer 注入
                  </Tag>
                </Space>
                <Form.Item name="codeql_enabled" valuePropName="checked" noStyle>
                  <Switch checkedChildren="已启用" unCheckedChildren="停用" />
                </Form.Item>
              </div>

              <Row gutter={[16, 0]}>
                <Col xs={24} md={8}>
                  <Form.Item
                    name="codeql_default_threads"
                    label="单任务分析线程数"
                    style={{ marginBottom: 12 }}
                  >
                    <InputNumber min={1} max={16} style={{ width: '100%' }} />
                  </Form.Item>
                </Col>
                <Col xs={24} md={8}>
                  <Form.Item
                    name="codeql_default_ram_mb"
                    label="单任务内存上限 (MB)"
                    style={{ marginBottom: 12 }}
                  >
                    <InputNumber min={2048} max={32768} step={512} style={{ width: '100%' }} />
                  </Form.Item>
                </Col>
                <Col xs={24} md={8}>
                  <Form.Item
                    name="codeql_max_concurrent_jobs"
                    label="全局最大并发 Pod"
                    tooltip="超出上限的 CodeQL 分析自动排队，防止构建集群 OOM"
                    style={{ marginBottom: 12 }}
                  >
                    <InputNumber min={1} max={16} style={{ width: '100%' }} />
                  </Form.Item>
                </Col>
              </Row>

              <Collapse
                ghost
                size="small"
                className="ud-scanner-adv-collapse"
                items={[
                  {
                    key: 'codeql-adv',
                    forceRender: true,
                    label: (
                      <Space size={6}>
                        <SettingOutlined />
                        <span>高级配置 · 工具链镜像、规则路径与 Maven 缓存</span>
                        <Tag style={{ marginInlineEnd: 0 }}>已预填</Tag>
                      </Space>
                    ),
                    children: (
                      <Row gutter={[16, 0]}>
                        <Col xs={24} md={12}>
                          <Form.Item
                            name="codeql_bundle_image"
                            label="CodeQL 工具包注入镜像 (initContainer)"
                            style={{ marginBottom: 14 }}
                          >
                            <Input placeholder="unideploy/unideploy-codeql-bundle:v2.25.6" />
                          </Form.Item>
                        </Col>
                        <Col xs={24} md={12}>
                          <Form.Item
                            name="codeql_analyzer_image"
                            label="CodeQL 分析与上报一体化镜像"
                            style={{ marginBottom: 14 }}
                          >
                            <Input placeholder="unideploy/unideploy-scanner-codeql:v1" />
                          </Form.Item>
                        </Col>
                        <Col xs={24} md={12}>
                          <Form.Item
                            name="codeql_default_maven_image"
                            label="默认 Java Maven 编译镜像"
                            style={{ marginBottom: 14 }}
                          >
                            <Input placeholder="maven:3.9-eclipse-temurin-17" />
                          </Form.Item>
                        </Col>
                        <Col xs={24} md={12}>
                          <Form.Item
                            name="codeql_queries_path"
                            label="默认安全规则集目录"
                            style={{ marginBottom: 14 }}
                          >
                            <Input placeholder="/opt/codeqlrules/java/ql/src/Security/" />
                          </Form.Item>
                        </Col>
                        <Col xs={24}>
                          <Form.Item
                            name="codeql_maven_cache_host_path"
                            label="宿主机 Maven 缓存目录（可选）"
                            tooltip="留空使用 Pod EmptyDir；多任务复用依赖可填写如 /data/unideploy-m2-cache"
                            style={{ marginBottom: 4 }}
                          >
                            <Input placeholder="留空默认使用 Pod EmptyDir" />
                          </Form.Item>
                        </Col>
                      </Row>
                    ),
                  },
                ]}
              />
            </div>

            {/* 4. MonkeyCode + OBS */}
            <div className="ud-settings-subpanel" style={{ marginBlockEnd: 16 }}>
              <div className="ud-settings-subpanel-head" style={{ flexWrap: 'wrap' }}>
                <Space size={8} wrap className="ud-settings-subpanel-title">
                  <CloudUploadOutlined style={{ color: '#7C3AED' }} />
                  <span>4. MonkeyCode AI 白盒审计 &amp; 华为云 OBS</span>
                  {secretBadge(Boolean(d?.monkeycode.token_set && d?.monkeycode.obs_access_key_set && d?.monkeycode.obs_secret_key_set))}
                </Space>
                <Space size={8} wrap>
                  <Button
                    size="small"
                    icon={<LinkOutlined />}
                    loading={testingTarget === 'monkeycode'}
                    disabled={testingTarget !== null && testingTarget !== 'monkeycode'}
                    onClick={() => void handleTest('monkeycode')}
                  >
                    测试 MonkeyCode
                  </Button>
                  <Button
                    size="small"
                    icon={<CloudUploadOutlined />}
                    loading={testingTarget === 'obs'}
                    disabled={testingTarget !== null && testingTarget !== 'obs'}
                    onClick={() => void handleTest('obs')}
                  >
                    测试 OBS
                  </Button>
                  <Form.Item name="monkeycode_enabled" valuePropName="checked" noStyle>
                    <Switch checkedChildren="已启用" unCheckedChildren="停用" />
                  </Form.Item>
                </Space>
              </div>

              <Row gutter={[16, 0]}>
                <Col xs={24} md={12}>
                  <Form.Item
                    name="monkeycode_base_url"
                    label="MonkeyCode 平台地址"
                    rules={[optionalHttpUrlRule]}
                    style={{ marginBottom: 14 }}
                  >
                    <Input placeholder="https://monkeycode.example.com" />
                  </Form.Item>
                </Col>
                <Col xs={24} md={12}>
                  <Form.Item
                    name="monkeycode_api_token"
                    label="MonkeyCode API Token (Bearer)"
                    tooltip={
                      d?.monkeycode.token_set
                        ? '已加密保存；留空沿用原 Token，输入 __CLEAR__ 可清空'
                        : '在 MonkeyCode 个人设置生成 API Token（通过 Bearer Token 直连鉴权）'
                    }
                    style={{ marginBottom: 14 }}
                  >
                    <Input.Password
                      placeholder={d?.monkeycode.token_set ? '••••••••（留空沿用已保存 Token）' : '输入 MonkeyCode API Token'}
                      autoComplete="new-password"
                    />
                  </Form.Item>
                </Col>
              </Row>

              <div className="ud-scanner-toggle-row">
                <div className="ud-scanner-toggle-meta">
                  <span>允许 MonkeyCode 自签 TLS 证书</span>
                  <span className="ud-scanner-toggle-hint">内网 IP 或自签证书方式访问时建议保持开启</span>
                </div>
                <Form.Item name="monkeycode_allow_insecure_tls" valuePropName="checked" noStyle>
                  <Switch size="small" />
                </Form.Item>
              </div>

              <div className="ud-scanner-subsection-label">华为云 OBS 中转存储（上传 SARIF 供 MonkeyCode 拉取）</div>
              <Row gutter={[16, 0]}>
                <Col xs={24} md={12}>
                  <Form.Item name="obs_endpoint" label="OBS Endpoint" rules={[optionalHttpUrlRule]} style={{ marginBottom: 14 }}>
                    <Input placeholder="https://obs.example.com" />
                  </Form.Item>
                </Col>
                <Col xs={24} md={12}>
                  <Form.Item name="obs_bucket" label="OBS Bucket" style={{ marginBottom: 14 }}>
                    <Input placeholder="输入 OBS 存储桶名称" />
                  </Form.Item>
                </Col>
                <Col xs={24} md={12}>
                  <Form.Item
                    name="obs_access_key"
                    label="OBS Access Key (AK)"
                    tooltip={
                      d?.monkeycode.obs_access_key_set
                        ? '已加密保存；留空沿用原 AK，输入 __CLEAR__ 可清空'
                        : '用于生成 SARIF 临时预签名链接供 MonkeyCode 下载'
                    }
                    style={{ marginBottom: 12 }}
                  >
                    <Input.Password
                      placeholder={d?.monkeycode.obs_access_key_set ? '••••••••（留空沿用已保存 AK）' : '输入华为云 OBS AK'}
                      autoComplete="new-password"
                    />
                  </Form.Item>
                </Col>
                <Col xs={24} md={12}>
                  <Form.Item
                    name="obs_secret_key"
                    label="OBS Secret Key (SK)"
                    tooltip={
                      d?.monkeycode.obs_secret_key_set
                        ? '已加密保存；留空沿用原 SK，输入 __CLEAR__ 可清空'
                        : '用于生成 SARIF 临时预签名链接供 MonkeyCode 下载'
                    }
                    style={{ marginBottom: 12 }}
                  >
                    <Input.Password
                      placeholder={d?.monkeycode.obs_secret_key_set ? '••••••••（留空沿用已保存 SK）' : '输入华为云 OBS SK'}
                      autoComplete="new-password"
                    />
                  </Form.Item>
                </Col>
              </Row>

              <Collapse
                ghost
                size="small"
                className="ud-scanner-adv-collapse"
                items={[
                  {
                    key: 'monkeycode-adv',
                    forceRender: true,
                    label: (
                      <Space size={6}>
                        <SettingOutlined />
                        <span>高级配置 · 审计环境 UUID、Skill 列表与预签名有效期</span>
                        <Tag style={{ marginInlineEnd: 0 }}>已预填</Tag>
                      </Space>
                    ),
                    children: (
                      <Row gutter={[16, 0]}>
                        <Col xs={24} md={12}>
                          <Form.Item name="monkeycode_git_identity_id" label="Git 身份 ID" style={{ marginBottom: 14 }}>
                            <Input />
                          </Form.Item>
                        </Col>
                        <Col xs={24} md={12}>
                          <Form.Item name="monkeycode_host_id" label="执行宿主机 ID" style={{ marginBottom: 14 }}>
                            <Input />
                          </Form.Item>
                        </Col>
                        <Col xs={24} md={12}>
                          <Form.Item name="monkeycode_image_id" label="审计环境镜像 ID" style={{ marginBottom: 14 }}>
                            <Input />
                          </Form.Item>
                        </Col>
                        <Col xs={24} md={12}>
                          <Form.Item name="monkeycode_model_id" label="审计大模型 ID" style={{ marginBottom: 14 }}>
                            <Input />
                          </Form.Item>
                        </Col>
                        <Col xs={24} md={16}>
                          <Form.Item
                            name="monkeycode_skill_ids"
                            label="审计流水线 Skill ID 列表"
                            style={{ marginBottom: 4 }}
                          >
                            <Select mode="tags" tokenSeparators={[',']} placeholder="输入 Skill UUID 回车添加" />
                          </Form.Item>
                        </Col>
                        <Col xs={24} md={8}>
                          <Form.Item
                            name="obs_expires_seconds"
                            label="OBS 预签名有效期（秒）"
                            style={{ marginBottom: 4 }}
                          >
                            <InputNumber min={300} max={86400} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                      </Row>
                    ),
                  },
                ]}
              />
            </div>

            <Space wrap align="center">
              <Button type="primary" loading={saveMutation.isPending} onClick={() => form.submit()}>
                保存全部配置
              </Button>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                各流水线节点保持地址/凭据留空即可自动继承此处全局配置，轮换 Token 无需逐条修改应用流水线。
              </Typography.Text>
            </Space>
          </>
        )}
      </Form>
    </SettingsSection>
  )
}
