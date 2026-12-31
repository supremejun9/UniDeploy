import { DownOutlined, SafetyCertificateOutlined, ThunderboltOutlined } from '@ant-design/icons'
import { Alert, Button, Form, Input, Modal, Select, Space, Switch, Tag, Tooltip } from 'antd'
import type { FormInstance } from 'antd'
import type { ApplicationGitRefs } from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import { isOpsOrAdminUser } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import { radius, ui } from '../../theme/tokens'
import type { Pipeline, PipelineNodeDef } from '../../types/pipeline'
import type { ParamPair } from './panelParamUtils'

export interface TriggerFormValues {
  /** 分支 / Tag 选择：非空时自动以 TAG 参数传给 Jenkins / DAG */
  branch_tag?: string
  params: ParamPair[]
  skip_security_scan?: boolean
  run_component_scan?: boolean
  enable_codeql_scan?: 'auto' | 'true' | 'false'
  run_sonarqube_scan?: boolean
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

interface TriggerBuildModalProps {
  open: boolean
  /** Form 实例由 Panel 持有：打开前 setFieldsValue、失败时读取 params 回填 run */
  form: FormInstance<TriggerFormValues>
  pipeline?: Pipeline
  dagNodes?: PipelineNodeDef[]
  gitRefs: ApplicationGitRefs | undefined
  gitRefsFetching: boolean
  gitRefsError: unknown
  submitting: boolean
  /** 是否已沿用本应用当前环境上一次触发的扫描开关选择 */
  restoredScanPrefs?: boolean
  onResetScanPrefs?: () => void
  onCancel: () => void
  onSubmit: (values: TriggerFormValues) => void
}

export default function TriggerBuildModal({
  open,
  form,
  pipeline,
  dagNodes,
  gitRefs,
  gitRefsFetching,
  gitRefsError,
  submitting,
  restoredScanPrefs,
  onResetScanPrefs,
  onCancel,
  onSubmit,
}: TriggerBuildModalProps) {
  const user = useAuthStore((s) => s.user)
  const canBypassEnforcing = isOpsOrAdminUser(user)
  const gitRefGroups = buildGitRefGroups(gitRefs)
  const skipAllWatch = Form.useWatch('skip_security_scan', form)
  const isEnforcingNode = (n: PipelineNodeDef) =>
    typeof n.config?.policy === 'string' && n.config.policy.trim().toLowerCase() === 'enforcing'
  const hasMurphySec = Boolean(dagNodes?.some((n) => n.node_type === 'murphysec_scan'))
  const hasCodeQL = Boolean(dagNodes?.some((n) => n.node_type === 'codeql_scan' || n.node_type === 'java_compile'))
  const hasSonarQube = Boolean(dagNodes?.some((n) => n.node_type === 'sonarqube_scan'))
  const enforcingMurphySec = Boolean(
    dagNodes?.some((n) => n.node_type === 'murphysec_scan' && isEnforcingNode(n)),
  )
  const enforcingCodeQL = Boolean(
    dagNodes?.some((n) => n.node_type === 'codeql_scan' && isEnforcingNode(n)),
  )
  const enforcingSonarQube = Boolean(
    dagNodes?.some((n) => n.node_type === 'sonarqube_scan' && isEnforcingNode(n)),
  )
  const hasEnforcingScan = enforcingMurphySec || enforcingCodeQL || enforcingSonarQube
  const hasAnySecurityNode = pipeline?.provider === 'dag' && (hasMurphySec || hasCodeQL || hasSonarQube)
  const codeqlAutoBranches = dagNodes
    ?.map((n) => (typeof n.config?.auto_enable_branches === 'string' ? n.config.auto_enable_branches.trim() : ''))
    .find(Boolean)

  return (
    <Modal
      title="触发构建"
      open={open}
      onCancel={onCancel}
      onOk={() => form.submit()}
      confirmLoading={submitting}
      okText="触发"
      cancelText="取消"
      destroyOnHidden
      width={580}
    >
      <p style={{ color: ui.textTertiary }}>
        {pipeline?.provider === 'dag'
          ? '选择分支/Tag 后自动以 TAG 参数传递（DAG 编排内按 TAG → BRANCH → 默认分支依次回退）。'
          : '选择分支/Tag 后自动以 TAG 参数传给 Jenkins；未覆盖的参数将沿用流水线默认值。'}
        {(() => {
          const entries = Object.entries(pipeline?.jenkins_params ?? {}).filter(
            ([k, v]) => k.trim() !== '' && String(v ?? '').trim() !== '',
          )
          if (entries.length === 0) return null
          return ` 当前默认参数：${entries.map(([k, v]) => `${k}=${v}`).join('、')}`
        })()}
      </p>
      <Form<TriggerFormValues>
        form={form}
        layout="vertical"
        initialValues={{
          skip_security_scan: false,
          run_component_scan: true,
          enable_codeql_scan: 'auto',
          run_sonarqube_scan: true,
        }}
        onFinish={onSubmit}
      >
        <Form.Item
          name="branch_tag"
          label="分支 / Tag"
          extra={
            gitRefsError
              ? `分支/Tag 列表读取失败：${extractErrorMessage(gitRefsError)}；可在下方手动添加 TAG 参数`
              : '从源码仓库分支与 Tag 中选择，选中值自动作为 TAG 构建参数'
          }
        >
          <Select
            showSearch
            allowClear
            optionFilterProp="label"
            loading={gitRefsFetching}
            placeholder={gitRefsFetching ? '正在读取分支/Tag 列表' : '选择分支或 Tag（可选）'}
            options={gitRefGroups}
            notFoundContent={gitRefsFetching ? '加载中' : '暂无可选分支/Tag'}
          />
        </Form.Item>
        {hasAnySecurityNode && (
          <div
            style={{
              padding: '12px 14px',
              marginBottom: 16,
              borderRadius: radius.control,
              border: ui.border,
              background: 'var(--ud-bg-faint)',
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 10, gap: 8, flexWrap: 'wrap' }}>
              <Space size={6} wrap>
                <SafetyCertificateOutlined style={{ color: 'var(--ud-primary)' }} />
                <strong style={{ fontSize: 13 }}>安全与代码质量扫描选项</strong>
                <Tag color="blue" style={{ marginInlineEnd: 0 }}>DevSecOps</Tag>
                {restoredScanPrefs && !skipAllWatch && (
                  <>
                    <Tag color="geekblue" style={{ marginInlineEnd: 0 }} data-testid="restored-scan-prefs-tag">
                      已沿用本应用上次选择
                    </Tag>
                    {onResetScanPrefs && (
                      <Button
                        type="link"
                        size="small"
                        style={{ padding: 0, height: 'auto', fontSize: 12 }}
                        onClick={onResetScanPrefs}
                      >
                        恢复默认
                      </Button>
                    )}
                  </>
                )}
              </Space>
              <Space size={6}>
                <ThunderboltOutlined style={{ color: 'var(--ud-warning)' }} />
                <span style={{ fontSize: 12, color: ui.textSecondary }}>紧急发布跳过扫描</span>
                <Tooltip
                  title={
                    hasEnforcingScan && !canBypassEnforcing
                      ? '流水线包含严格阻断（enforcing）安全门禁，仅运维或管理员可紧急豁免跳过'
                      : undefined
                  }
                >
                  <Form.Item name="skip_security_scan" valuePropName="checked" noStyle>
                    <Switch size="small" disabled={hasEnforcingScan && !canBypassEnforcing} />
                  </Form.Item>
                </Tooltip>
              </Space>
            </div>
            {skipAllWatch ? (
              <Alert
                type={hasEnforcingScan ? 'error' : 'warning'}
                showIcon
                message={
                  hasEnforcingScan
                    ? '已开启紧急发布通道：本次将豁免严格阻断（enforcing）安全扫描门禁并跳过全部扫描节点，豁免操作将写入安全审计日志。'
                    : '已开启紧急发布通道：本次运行将自动直通跳过全部安全与代码质量扫描节点，仅执行编译、构建与部署。'
                }
              />
            ) : (
              <div style={{ display: 'grid', gap: 8 }}>
                {hasMurphySec && (
                  <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', fontSize: 13 }}>
                    <Space size={6}>
                      <span>墨菲安全开源依赖扫描 (SCA)</span>
                      {enforcingMurphySec && <Tag color="red" style={{ marginInlineEnd: 0 }}>enforcing</Tag>}
                    </Space>
                    <Tooltip
                      title={
                        enforcingMurphySec && !canBypassEnforcing
                          ? '严格阻断门禁，仅运维或管理员可跳过'
                          : undefined
                      }
                    >
                      <Form.Item name="run_component_scan" valuePropName="checked" noStyle>
                        <Switch
                          size="small"
                          checkedChildren="开启"
                          unCheckedChildren="跳过"
                          disabled={enforcingMurphySec && !canBypassEnforcing}
                        />
                      </Form.Item>
                    </Tooltip>
                  </div>
                )}
                {hasCodeQL && (
                  <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 12, fontSize: 13 }}>
                    <span>
                      <Space size={6}>
                        <span>CodeQL 深度安全审计</span>
                        {enforcingCodeQL && <Tag color="red" style={{ marginInlineEnd: 0 }}>enforcing</Tag>}
                      </Space>
                      {codeqlAutoBranches && (
                        <small style={{ display: 'block', fontSize: 11, color: ui.textTertiary }}>
                          自动分支规则：{codeqlAutoBranches}
                        </small>
                      )}
                    </span>
                    <Form.Item name="enable_codeql_scan" noStyle>
                      <Select
                        size="small"
                        style={{ width: 176 }}
                        options={[
                          { value: 'auto', label: '按分支策略自动决定' },
                          { value: 'true', label: '本次强制开启' },
                          {
                            value: 'false',
                            label: '本次跳过（快速构建）',
                            disabled: enforcingCodeQL && !canBypassEnforcing,
                          },
                        ]}
                      />
                    </Form.Item>
                  </div>
                )}
                {hasSonarQube && (
                  <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', fontSize: 13 }}>
                    <Space size={6}>
                      <span>SonarQube 代码质量分析</span>
                      {enforcingSonarQube && <Tag color="red" style={{ marginInlineEnd: 0 }}>enforcing</Tag>}
                    </Space>
                    <Tooltip
                      title={
                        enforcingSonarQube && !canBypassEnforcing
                          ? '严格阻断门禁，仅运维或管理员可跳过'
                          : undefined
                      }
                    >
                      <Form.Item name="run_sonarqube_scan" valuePropName="checked" noStyle>
                        <Switch
                          size="small"
                          checkedChildren="开启"
                          unCheckedChildren="跳过"
                          disabled={enforcingSonarQube && !canBypassEnforcing}
                        />
                      </Form.Item>
                    </Tooltip>
                  </div>
                )}
              </div>
            )}
          </div>
        )}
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
  )
}
