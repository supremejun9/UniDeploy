import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  BranchesOutlined,
  CloudUploadOutlined,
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
  Tag,
  Typography,
  message,
} from 'antd'
import dayjs from 'dayjs'
import { listApplicationImages } from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import { createDeployment, extractWorkloadChangeDetail } from '../../api/deployments'
import { getApplicationPipeline, triggerPipelineBuild } from '../../api/pipelines'
import WorkloadChangeConfirmModal from '../../components/deployment/WorkloadChangeConfirmModal'
import type { Application } from '../../types/application'
import type { WorkloadChangeDetail } from '../../types/deployment'
import type { Environment } from '../../types/environment'

type PublishMode = 'image' | 'build'

interface UnifiedPublishModalProps {
  open: boolean
  app: Application
  env?: Environment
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

export default function UnifiedPublishModal({
  open,
  app,
  env,
  currentImageTag,
  onClose,
  onOpenPipeline,
}: UnifiedPublishModalProps) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [mode, setMode] = useState<PublishMode>('image')
  const [prodConfirmed, setProdConfirmed] = useState(false)
  const [workloadDetail, setWorkloadDetail] = useState<WorkloadChangeDetail | null>(null)
  const [pendingValues, setPendingValues] = useState<ImagePublishFormValues | null>(null)
  const [imageForm] = Form.useForm<ImagePublishFormValues>()
  const [buildForm] = Form.useForm<BuildPublishFormValues>()

  const isProd = !!env?.is_production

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

  useEffect(() => {
    if (!open) return
    setProdConfirmed(false)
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
    const rec = await createDeployment({
      application_id: app.id,
      environment_id: env.id,
      image_tag: values.image_tag.trim(),
      description: values.description?.trim() || undefined,
      ...(force ? { force: true } : {}),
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
      void queryClient.invalidateQueries({ queryKey: ['application-detail-deployments', app.id] })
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
  const canSubmit =
    !!env?.id &&
    (!isProd || prodConfirmed) &&
    (mode === 'image' || (!!pipelineQuery.data && !pipelineQuery.isLoading))

  const handleOk = () => {
    if (mode === 'image') {
      void imageForm.validateFields().then((vals) => imageDeployMutation.mutate({ values: vals }))
    } else {
      void buildForm.validateFields().then((vals) => buildPublishMutation.mutate(vals))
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
          }}
          options={[
            {
              value: 'image',
              label: (
                <Space size={6}>
                  <CloudUploadOutlined />
                  <span>选择已有镜像版本</span>
                </Space>
              ),
            },
            {
              value: 'build',
              label: (
                <Space size={6}>
                  <BranchesOutlined />
                  <span>从代码构建并发布</span>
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

        {isProd && (
          <Alert
            type="warning"
            showIcon
            message="即将发布到生产环境"
            description="请核对目标镜像版本号与变更内容；若该环境开启了发布审批，提交后将进入审批流。"
          />
        )}

        {mode === 'image' ? (
          <Form form={imageForm} layout="vertical">
            <Form.Item
              name="image_tag"
              label="镜像版本号（Tag）"
              rules={[{ required: true, message: '请选择或输入镜像 Tag' }]}
              extra={
                imageTags.length > 0 ? (
                  <Space wrap size={[4, 4]} style={{ marginTop: 6 }}>
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      最近可用：
                    </Typography.Text>
                    {imageTags.slice(0, 5).map((t) => (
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
                  '正在查询镜像仓库最近版本...'
                ) : (
                  '可直接手动输入要发布的镜像 Tag（如 v1.2.3）'
                )
              }
            >
              <AutoComplete
                options={imageTags.map((t) => ({ value: t }))}
                filterOption={(input, option) =>
                  (option?.value ?? '').toLowerCase().includes(input.toLowerCase())
                }
                placeholder="选择或输入镜像 Tag，如 v1.2.3"
              />
            </Form.Item>
            <Form.Item name="description" label="本次发布说明（可选）">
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
          <Form form={buildForm} layout="vertical">
            <Form.Item
              name="git_ref"
              label="Git 分支 / Tag（可选）"
              extra="留空默认使用代码仓主分支最新提交"
            >
              <Input prefix={<BranchesOutlined />} placeholder="如 main / master / release/v1.0" />
            </Form.Item>
            <Form.Item
              name="image_tag"
              label="构建镜像版本号（Tag）"
              rules={[{ required: true, message: '请填写构建镜像 Tag' }]}
            >
              <Input prefix={<TagOutlined />} placeholder="如 v20261222-1200" />
            </Form.Item>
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
