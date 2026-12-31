import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  BranchesOutlined,
  CloudUploadOutlined,
  LockOutlined,
  RocketOutlined,
  TagOutlined,
} from '@ant-design/icons'
import {
  Alert,
  AutoComplete,
  Button,
  Checkbox,
  Form,
  Input,
  Modal,
  Segmented,
  Skeleton,
  Space,
  Switch,
  Tag,
  Typography,
  message,
} from 'antd'
import type { AutoCompleteProps } from 'antd'
import dayjs from 'dayjs'
import { listApplicationImages } from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import { createDeployment, extractWorkloadChangeDetail } from '../../api/deployments'
import { getApplicationPipeline, triggerPipelineBuild } from '../../api/pipelines'
import { isAdminUser } from '../../auth/permissions'
import WorkloadChangeConfirmModal from '../../components/deployment/WorkloadChangeConfirmModal'
import GitRefSelect from '../../components/pipeline/editor/GitRefSelect'
import { useAuthStore } from '../../stores/authStore'
import type { Application, ImageTagInfo } from '../../types/application'
import type { WorkloadChangeDetail } from '../../types/deployment'
import type { Environment } from '../../types/environment'

type PublishMode = 'image' | 'build'

interface UnifiedPublishModalProps {
  open: boolean
  app: Application
  env?: Environment
  workloadKind?: string
  currentImageTag?: string
  onClose: () => void
  onOpenPipeline: () => void
}

interface ImagePublishFormValues {
  image_tag: string
  description?: string
}

interface BuildPublishFormValues {
  git_ref?: string
  image_tag: string
}

function defaultBuildTag(): string {
  return `v${dayjs().format('YYYYMMDD-HHmm')}`
}

function isLatestImageTag(tag?: string): boolean {
  const t = (tag ?? '').trim().toLowerCase()
  return t === 'latest' || t.endsWith(':latest')
}

function renderImageCandidateOption(item: ImageTagInfo) {
  const isArtifact =
    item.source === 'artifact' || item.source === 'both' || Boolean(item.git_commit)
  const isRegistry =
    item.source === 'registry' || item.source === 'both' || Boolean(item.digest || item.pushed_at)
  const timeStr = item.pushed_at || item.created_at
  const formattedTime = timeStr && dayjs(timeStr).isValid() ? dayjs(timeStr).format('MM-DD HH:mm') : ''
  return {
    value: item.tag,
    label: (
      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
        <Space size={6} wrap>
          <Typography.Text strong className="ud-mono" style={{ fontSize: 12.5 }}>
            {item.tag}
          </Typography.Text>
          {isArtifact && (
            <Tag color="blue" style={{ marginInlineEnd: 0, fontSize: 12 }}>
              平台制品{item.git_commit ? ` · ${item.git_commit.slice(0, 7)}` : ''}
            </Tag>
          )}
          {isRegistry && (
            <Tag color="cyan" style={{ marginInlineEnd: 0, fontSize: 12 }}>
              远端仓库{item.digest ? ` · ${item.digest.replace(/^sha256:/, '').slice(0, 10)}` : ''}
            </Tag>
          )}
        </Space>
        {formattedTime && (
          <Typography.Text type="secondary" style={{ fontSize: 12, whiteSpace: 'nowrap', fontVariantNumeric: 'tabular-nums' }}>
            {formattedTime}
          </Typography.Text>
        )}
      </div>
    ),
  }
}

export default function UnifiedPublishModal({
  open,
  app,
  env,
  workloadKind,
  currentImageTag,
  onClose,
  onOpenPipeline,
}: UnifiedPublishModalProps) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const isAdmin = isAdminUser(user)
  const [mode, setMode] = useState<PublishMode>('build')
  const [prodConfirmed, setProdConfirmed] = useState(false)
  const [freezeOverrideConfirmed, setFreezeOverrideConfirmed] = useState(false)
  const [forceRepull, setForceRepull] = useState(false)
  const [canaryEnabled, setCanaryEnabled] = useState(false)
  const [workloadDetail, setWorkloadDetail] = useState<WorkloadChangeDetail | null>(null)
  const [pendingValues, setPendingValues] = useState<ImagePublishFormValues | null>(null)
  const [imageForm] = Form.useForm<ImagePublishFormValues>()
  const [buildForm] = Form.useForm<BuildPublishFormValues>()

  const isProd = !!env?.is_production
  const isFrozen = !!env?.is_frozen
  const canUseCanary =
    mode === 'image' &&
    env?.env_type !== 'host' &&
    (!workloadKind || workloadKind === 'Deployment')
  const watchedImageTag = Form.useWatch('image_tag', imageForm) ?? ''
  const watchedBuildTag = Form.useWatch('image_tag', buildForm) ?? ''
  const activeTag = mode === 'image' ? watchedImageTag : watchedBuildTag
  const prodLatestBlocked = isProd && isLatestImageTag(activeTag)
  const isSameOrFloatingNonProdTag =
    !isProd &&
    mode === 'image' &&
    Boolean(watchedImageTag.trim()) &&
    (watchedImageTag.trim() === currentImageTag?.trim() ||
      isLatestImageTag(watchedImageTag) ||
      /snapshot/i.test(watchedImageTag))

  const imagesQuery = useQuery({
    queryKey: ['unified-publish-images', app.id, env?.id ?? ''],
    queryFn: () => listApplicationImages(app.id, 30, env?.id),
    enabled: open && mode === 'image',
    retry: false,
  })

  const pipelineQuery = useQuery({
    queryKey: ['pipeline', app.id, env?.id ?? ''],
    queryFn: () => getApplicationPipeline(app.id, env?.id),
    enabled: open && mode === 'build' && !!env?.id,
    retry: false,
  })

  const imageTags = useMemo(() => (imagesQuery.data ?? []).map((item) => item.tag), [imagesQuery.data])
  const groupedImageOptions = useMemo<AutoCompleteProps['options']>(() => {
    const list = imagesQuery.data ?? []
    const artifactItems = list.filter(
      (i) => i.source === 'artifact' || i.source === 'both' || Boolean(i.git_commit),
    )
    const registryOnlyItems = list.filter(
      (i) => !(i.source === 'artifact' || i.source === 'both' || Boolean(i.git_commit)),
    )
    if (artifactItems.length > 0 && registryOnlyItems.length > 0) {
      return [
        {
          label: '平台构建制品（含 Git Commit 溯源）',
          options: artifactItems.map(renderImageCandidateOption),
        },
        {
          label: '远端镜像仓库实时 Tag（含 Digest 与推送时间）',
          options: registryOnlyItems.map(renderImageCandidateOption),
        },
      ]
    }
    return list.map(renderImageCandidateOption)
  }, [imagesQuery.data])

  useEffect(() => {
    if (!open) return
    setMode('build')
    setProdConfirmed(false)
    setFreezeOverrideConfirmed(false)
    setForceRepull(false)
    setCanaryEnabled(false)
    setWorkloadDetail(null)
    setPendingValues(null)
    imageForm.resetFields()
    buildForm.setFieldsValue({
      git_ref: '',
      image_tag: defaultBuildTag(),
    })
  }, [open, env?.id, imageForm, buildForm])

  const submitImageDeploy = async (values: ImagePublishFormValues, force = false) => {
    if (!env?.id) {
      message.warning('请先选择要发布的目标环境')
      return
    }
    const tag = String(values.image_tag ?? '').trim()
    if (!tag) {
      message.warning('请选择或输入镜像 Tag')
      return
    }
    const rec = await createDeployment({
      application_id: app.id,
      environment_id: env.id,
      image_tag: tag,
      description: values.description?.trim() || undefined,
      ...(force ? { force: true } : {}),
      ...(canUseCanary && canaryEnabled ? { canary: true } : {}),
    })
    message.success(
      rec.status === 'pending_approval'
        ? '已提交发布审批，可在部署详情或待审批页查看进度'
        : '已发起发布，正在跳转至发布详情',
    )
    void queryClient.invalidateQueries({ queryKey: ['application-detail-deployments', app.id] })
    void queryClient.invalidateQueries({ queryKey: ['application-runtime-config', app.id] })
    onClose()
    navigate(`/deployments/${rec.id}`)
  }

  const imageDeployMutation = useMutation({
    mutationFn: ({ values, force = false }: { values: ImagePublishFormValues; force?: boolean }) =>
      submitImageDeploy(values, force),
    onError: (err, vars) => {
      const detail = extractWorkloadChangeDetail(err)
      if (detail) {
        setPendingValues(vars.values)
        setWorkloadDetail(detail)
        return
      }
      message.error(extractErrorMessage(err))
    },
  })

  const buildPublishMutation = useMutation({
    mutationFn: async (values: BuildPublishFormValues) => {
      const pipeline = pipelineQuery.data
      if (!pipeline) {
        throw new Error('当前环境尚未配置构建流程')
      }
      const params: Record<string, string> = {}
      if (values.git_ref?.trim()) params.GIT_REF = values.git_ref.trim()
      if (values.image_tag?.trim()) params.TAG = values.image_tag.trim()
      return triggerPipelineBuild(pipeline.id, Object.keys(params).length > 0 ? params : undefined)
    },
    onSuccess: (run) => {
      message.success('已触发构建并发布流程，正在跳转查看实时日志')
      void Promise.all([
        queryClient.invalidateQueries({ queryKey: ['application-detail-deployments', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['pipeline-runs'] }),
        queryClient.invalidateQueries({ queryKey: ['pipeline-runs-all'] }),
      ])
      onClose()
      if (pipelineQuery.data?.provider === 'dag') {
        navigate(`/pipelines/dag-runs/${run.id}`)
      } else {
        onOpenPipeline()
      }
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const isSubmitting = imageDeployMutation.isPending || buildPublishMutation.isPending
  const canOverrideFreezeInCurrentMode = mode === 'image' && isAdmin
  const freezeBlocked = isFrozen && !(canOverrideFreezeInCurrentMode && freezeOverrideConfirmed)
  const canSubmit =
    !!env?.id &&
    !freezeBlocked &&
    !prodLatestBlocked &&
    (!isProd || prodConfirmed) &&
    (mode === 'image' || (!!pipelineQuery.data && !pipelineQuery.isLoading))

  const handleOk = () => {
    if (mode === 'image') {
      const effectiveForce = forceRepull || (isFrozen && isAdmin && freezeOverrideConfirmed)
      void imageForm
        .validateFields()
        .then((vals) => imageDeployMutation.mutate({ values: vals, force: effectiveForce }))
        .catch(() => undefined)
    } else {
      void buildForm
        .validateFields()
        .then((vals) => buildPublishMutation.mutate(vals))
        .catch(() => undefined)
    }
  }

  return (
    <>
    <Modal
      open={open}
      title={
        <Space>
          <RocketOutlined style={{ color: 'var(--ud-primary)' }} />
          <span>
            发布 {app.name}
            {env ? ` → ${env.name}` : ''}
          </span>
          {isProd && <Tag color="red">生产环境</Tag>}
        </Space>
      }
      onCancel={() => {
        if (!isSubmitting) onClose()
      }}
      onOk={handleOk}
      okText={mode === 'image' ? '确认发布' : '开始构建并发布'}
      cancelText="取消"
      confirmLoading={isSubmitting}
      okButtonProps={{ disabled: !canSubmit }}
      width="min(560px, 94vw)"
      destroyOnHidden
    >
      <Space direction="vertical" size={14} style={{ width: '100%' }}>
        <Segmented
          block
          value={mode}
          onChange={(v) => {
            setMode(v as PublishMode)
            setProdConfirmed(false)
            setFreezeOverrideConfirmed(false)
          }}
          options={[
            {
              value: 'build',
              label: (
                <Space size={6}>
                  <BranchesOutlined />
                  <span>从代码构建并发布</span>
                </Space>
              ),
            },
            {
              value: 'image',
              label: (
                <Space size={6}>
                  <CloudUploadOutlined />
                  <span>选择已有镜像版本</span>
                </Space>
              ),
            },
          ]}
        />

        {currentImageTag && (
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              gap: 8,
              padding: '8px 12px',
              borderRadius: 8,
              background: 'var(--ud-bg-faint)',
              border: '1px solid var(--ud-border-soft)',
              fontSize: 12,
            }}
          >
            <Typography.Text type="secondary">当前环境线上版本</Typography.Text>
            <Typography.Text code style={{ fontSize: 12 }}>{currentImageTag}</Typography.Text>
          </div>
        )}

        {!env?.id && (
          <Alert
            type="warning"
            showIcon
            message="请先在应用详情页顶部接入并选择一个目标环境"
          />
        )}

        {isFrozen && (
          <Alert
            type="error"
            showIcon
            icon={<LockOutlined />}
            data-testid="publish-freeze-banner"
            message={`目标环境「${env?.name ?? ''}」处于变更封网期`}
            description={
              <div>
                <div>封网原因：{env?.freeze_reason || '运维变更封网期间暂停常规发布，保障线上稳定'}</div>
                {isAdmin ? (
                  mode === 'image' ? (
                    <Checkbox
                      style={{ marginTop: 8 }}
                      checked={freezeOverrideConfirmed}
                      onChange={(e) => setFreezeOverrideConfirmed(e.target.checked)}
                    >
                      管理员紧急放行：我确认本次发布属于授权紧急热修（将携带 force: true 强推跳过封网）
                    </Checkbox>
                  ) : (
                    <div style={{ marginTop: 6 }}>
                      从代码构建并发布流水线不支持封网强推；如需管理员紧急热修，请
                      <Button
                        type="link"
                        size="small"
                        style={{ padding: '0 4px', height: 'auto' }}
                        onClick={() => {
                          setMode('image')
                          setProdConfirmed(false)
                          setFreezeOverrideConfirmed(false)
                        }}
                      >
                        切换至「选择已有镜像版本」
                      </Button>
                      并勾选管理员紧急放行。
                    </div>
                  )
                ) : (
                  <div style={{ marginTop: 4 }}>如需紧急热修上线，请联系平台管理员放行。</div>
                )}
              </div>
            }
          />
        )}

        {isProd && (
          <Alert
            type="warning"
            showIcon
            message="即将发布到生产环境"
            description="生产环境严禁使用可变 :latest 浮动 Tag，写 GitLab 前平台将对目标镜像执行真实 HEAD Manifest 存在性预检；若已开启审批，提交后将进入审批流。"
          />
        )}

        {prodLatestBlocked && (
          <Alert
            type="error"
            showIcon
            data-testid="prod-latest-blocked"
            message="生产环境禁止发布 :latest 浮动镜像 Tag"
            description="可变 :latest 标签无法保证回滚一致性与审计可追溯性，请改用明确语义版本号（如 v1.4.2）或不可变 Digest。"
          />
        )}

        {mode === 'image' ? (
          <Form key="image-form" form={imageForm} layout="vertical">
            <Form.Item
              name="image_tag"
              label="镜像版本号（融合平台构建制品与远端仓库实时 Tag）"
              rules={[
                { required: true, message: '请选择或输入镜像 Tag' },
                {
                  validator: async (_, val: string | undefined) => {
                    if (isProd && isLatestImageTag(val)) {
                      throw new Error('生产环境禁止使用 :latest 浮动 Tag')
                    }
                  },
                },
              ]}
              extra={
                imageTags.length > 0 ? (
                  <Space wrap size={[4, 4]} style={{ marginTop: 6 }}>
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      最近可用：
                    </Typography.Text>
                    {imageTags
                      .filter((t) => !(isProd && isLatestImageTag(t)))
                      .slice(0, 5)
                      .map((t) => (
                        <Tag
                          key={t}
                          style={{ cursor: 'pointer', margin: 0 }}
                          onClick={() => imageForm.setFieldValue('image_tag', t)}
                        >
                          {t}
                        </Tag>
                      ))}
                  </Space>
                ) : imagesQuery.isLoading ? (
                  '正在融合查询平台构建制品与远端镜像仓库实时 Tag...'
                ) : (
                  '可直接手动输入要发布的镜像 Tag（如 v1.2.3）'
                )
              }
            >
              <AutoComplete
                options={groupedImageOptions}
                filterOption={(input, option) =>
                  String(option?.value ?? '').toLowerCase().includes(input.toLowerCase())
                }
                placeholder="选择平台制品 / 远端实时 Tag，或输入如 v1.2.3"
              />
            </Form.Item>
            {isSameOrFloatingNonProdTag && (
              <div style={{ marginBottom: 12 }}>
                <Checkbox
                  checked={forceRepull}
                  onChange={(e) => setForceRepull(e.target.checked)}
                >
                  强制滚动重拉最新镜像（<Typography.Text code>force: true</Typography.Text>，更新{' '}
                  <Typography.Text code>restartedAt</Typography.Text> 重新拉取同名浮动 Tag）
                </Checkbox>
              </div>
            )}
            {canUseCanary && (
              <div
                data-testid="publish-canary-option"
                style={{
                  padding: '10px 12px',
                  borderRadius: 8,
                  border: '1px solid var(--ud-border-soft)',
                  background: 'var(--ud-bg-faint)',
                  marginBottom: 14,
                }}
              >
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 10 }}>
                  <Typography.Text strong style={{ fontSize: 13 }}>
                    先发 1 台金丝雀验证
                  </Typography.Text>
                  <Switch
                    checked={canaryEnabled}
                    onChange={setCanaryEnabled}
                    aria-label="先发 1 台金丝雀验证"
                  />
                </div>
                <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 4 }}>
                  先在集群拉起 1 副本金丝雀实例验证新镜像，确认健康后再一键全量放行或中止回退。
                </Typography.Text>
              </div>
            )}
            <Form.Item name="description" label="本次发布说明（可选）" style={{ marginBottom: 4 }}>
              <Input.TextArea
                rows={2}
                maxLength={200}
                placeholder="简要说明本次变更内容，便于回溯与审批"
              />
            </Form.Item>
          </Form>
        ) : pipelineQuery.isLoading ? (
          <Skeleton active paragraph={{ rows: 3 }} />
        ) : !pipelineQuery.data ? (
          <Alert
            type="info"
            showIcon
            message="当前环境尚未配置构建流程"
            description="配置一次「拉取代码 → 构建镜像 → 发布」流程后，即可在此直接一键从代码构建并发布。"
            action={
              <Button
                size="small"
                type="primary"
                onClick={() => {
                  onClose()
                  onOpenPipeline()
                }}
              >
                去配置构建流程
              </Button>
            }
          />
        ) : (
          <Form key="build-form" form={buildForm} layout="vertical">
            <Form.Item
              name="git_ref"
              label="Git 分支 / Tag（可选）"
              extra="留空默认使用代码仓主分支最新提交；支持下拉搜索或手动输入任意分支/Tag"
              style={{ marginBottom: 14 }}
            >
              <GitRefSelect
                pipelineId={pipelineQuery.data.id}
                placeholder="选择或输入分支 / Tag（如 main / master / release/v1.0）"
              />
            </Form.Item>
            <Form.Item
              name="image_tag"
              label="构建镜像版本号（Tag）"
              rules={[{ required: true, message: '请填写构建镜像 Tag' }]}
              style={{ marginBottom: 4 }}
            >
              <Input prefix={<TagOutlined />} placeholder="如 v20261222-1200" />
            </Form.Item>
            {env?.env_type !== 'host' && (!workloadKind || workloadKind === 'Deployment') && (
              <div style={{ marginTop: 8, fontSize: 12, color: 'var(--ud-text-secondary)' }}>
                如需先发 1 台金丝雀验证已有镜像？
                <Button
                  type="link"
                  size="small"
                  style={{ padding: '0 4px', fontSize: 12, height: 'auto' }}
                  onClick={() => setMode('image')}
                >
                  切换至「已有镜像」开启金丝雀 →
                </Button>
              </div>
            )}
          </Form>
        )}

        {isProd && (
          <Checkbox checked={prodConfirmed} onChange={(e) => setProdConfirmed(e.target.checked)}>
            我已确认目标环境为生产环境（{env?.name}）并核对版本无误
          </Checkbox>
        )}

        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            需要批量发布或高级参数？
          </Typography.Text>
          <Button
            type="link"
            size="small"
            style={{ padding: 0 }}
            onClick={() => {
              const sp = new URLSearchParams({ application: app.id })
              if (env?.id) sp.set('env', env.id)
              onClose()
              navigate(`/deployments?${sp.toString()}`)
            }}
          >
            打开高级部署控制台 →
          </Button>
        </div>
      </Space>
    </Modal>
    <WorkloadChangeConfirmModal
      open={!!workloadDetail}
      detail={workloadDetail}
      loading={imageDeployMutation.isPending}
      onCancel={() => {
        setWorkloadDetail(null)
        setPendingValues(null)
      }}
      onConfirm={() => {
        if (!pendingValues) return
        imageDeployMutation.mutate(
          { values: pendingValues, force: true },
          {
            onSettled: () => {
              setWorkloadDetail(null)
              setPendingValues(null)
            },
          },
        )
      }}
    />
    </>
  )
}
