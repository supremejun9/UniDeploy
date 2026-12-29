import { useEffect } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { DashboardOutlined, ReloadOutlined } from '@ant-design/icons'
import { Alert, Button, Form, InputNumber, Skeleton, Space, Tag, Typography, message } from 'antd'
import { getPlatformSettings, updatePlatformSettings } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import QueryState from '../../components/ui/QueryState'
import type { PlatformSettings } from '../../types/setting'
import SettingsSection from './SettingsSection'

interface FormValues {
  max_inflight: number | null
  approval_expire_hours: number | null
  build_timeout_minutes: number | null
  stale_active_days: number | null
  health_weight_build: number | null
  health_weight_deploy: number | null
  health_weight_approval: number | null
  health_weight_gitops: number | null
}

export default function PlatformSettingsPage() {
  const [form] = Form.useForm<FormValues>()
  const queryClient = useQueryClient()
  const wBuild = Form.useWatch('health_weight_build', form) ?? 0
  const wDeploy = Form.useWatch('health_weight_deploy', form) ?? 0
  const wApproval = Form.useWatch('health_weight_approval', form) ?? 0
  const wGitops = Form.useWatch('health_weight_gitops', form) ?? 0
  const weightSum = Number(wBuild) + Number(wDeploy) + Number(wApproval) + Number(wGitops)

  const settingsQuery = useQuery({
    queryKey: ['platform-settings'],
    queryFn: getPlatformSettings,
  })

  useEffect(() => {
    if (settingsQuery.data) {
      const { effective } = settingsQuery.data
      form.setFieldsValue({
        max_inflight: effective.max_inflight,
        approval_expire_hours: effective.approval_expire_hours,
        build_timeout_minutes: effective.build_timeout_minutes,
        stale_active_days: effective.stale_active_days,
        health_weight_build: effective.health_weight_build,
        health_weight_deploy: effective.health_weight_deploy,
        health_weight_approval: effective.health_weight_approval,
        health_weight_gitops: effective.health_weight_gitops,
      })
    }
  }, [settingsQuery.data, form])

  const saveMutation = useMutation({
    mutationKey: ['settings-save'],
    mutationFn: (values: FormValues) => {
      const payload: PlatformSettings = {
        max_inflight: values.max_inflight ?? 0,
        approval_expire_hours: values.approval_expire_hours ?? 48,
        build_timeout_minutes: values.build_timeout_minutes ?? 30,
        stale_active_days: values.stale_active_days ?? 7,
        health_weight_build: values.health_weight_build ?? 25,
        health_weight_deploy: values.health_weight_deploy ?? 25,
        health_weight_approval: values.health_weight_approval ?? 25,
        health_weight_gitops: values.health_weight_gitops ?? 25,
      }
      return updatePlatformSettings(payload)
    },
    onSuccess: () => {
      message.success('平台运行参数已保存并即时生效')
      void queryClient.invalidateQueries({ queryKey: ['platform-settings'] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const defaults = settingsQuery.data?.defaults
  const overridden = settingsQuery.data?.overridden ?? false

  const restoreDefaults = () => {
    if (!defaults) return
    form.setFieldsValue({
      max_inflight: defaults.max_inflight,
      approval_expire_hours: defaults.approval_expire_hours,
      build_timeout_minutes: defaults.build_timeout_minutes,
      stale_active_days: defaults.stale_active_days,
      health_weight_build: defaults.health_weight_build,
      health_weight_deploy: defaults.health_weight_deploy,
      health_weight_approval: defaults.health_weight_approval,
      health_weight_gitops: defaults.health_weight_gitops,
    })
    message.info('已回填环境变量引导默认值，点击保存后生效')
  }

  return (
    <SettingsSection
      icon={<DashboardOutlined />}
      title="平台运行参数"
      description="平台级运行参数，保存后立即生效（无需重启）。多副本部署下并发上限按副本各自生效。"
      extra={
        <Button
          icon={<ReloadOutlined />}
          aria-label="刷新平台运行参数"
          onClick={() => void settingsQuery.refetch()}
          loading={settingsQuery.isFetching}
        >
          刷新
        </Button>
      }
    >
      {settingsQuery.isError ? (
        <QueryState
          isError
          error={settingsQuery.error}
          errorTitle="平台运行参数加载失败"
          onRetry={() => void settingsQuery.refetch()}
          retrying={settingsQuery.isFetching}
          compact
        />
      ) : null}

      {overridden && (
        <Alert
          type="warning"
          showIcon
          message="当前为页面覆盖配置（优先于环境变量）；恢复环境变量值请回填默认值后保存"
        />
      )}

      <Form
        form={form}
        layout="vertical"
        onFinish={(values) => saveMutation.mutate(values)}
      >
        {settingsQuery.isLoading ? (
          <Skeleton active paragraph={{ rows: 6 }} title={false} />
        ) : (
          <>
            <Form.Item
              name="max_inflight"
              label="发布并发上限"
              rules={[{ required: true, message: '发布并发上限不能为空' }]}
              extra="同时在执行（非排队）的部署记录数上限，0 = 不限流；超出的发布在后台排队等待空闲槽位。调大即时放行排队任务，调小不中断在途发布"
            >
              <InputNumber min={0} max={100} style={{ width: 160 }} placeholder="10" />
            </Form.Item>
            <Form.Item
              name="approval_expire_hours"
              label="审批超时（小时）"
              rules={[{ required: true, message: '审批超时不能为空' }]}
              extra="生产部署审批单的过期窗口；已创建的审批单按创建时窗口判定，新窗口对新建审批单生效"
            >
              <InputNumber min={1} max={720} style={{ width: 160 }} placeholder="48" />
            </Form.Item>
            <Form.Item
              name="build_timeout_minutes"
              label="构建超时（分钟）"
              rules={[{ required: true, message: '构建超时不能为空' }]}
              extra="Native 构建 Job 的超时上限；在途构建不追溯，调整后对新触发的构建生效"
            >
              <InputNumber min={5} max={480} style={{ width: 160 }} placeholder="30" />
            </Form.Item>
            <Form.Item
              name="stale_active_days"
              label="在途部署清理阈值（天）"
              rules={[{ required: true, message: '清理阈值不能为空' }]}
              extra="超过该天数仍停留在 pending/running/approved 的部署记录由后台扫描强制收敛为 failed，0 = 关闭清理"
            >
              <InputNumber min={0} max={365} style={{ width: 160 }} placeholder="7" />
            </Form.Item>
            <Space align="center" size={10} style={{ margin: '8px 0 4px' }} wrap>
              <Typography.Title level={5} style={{ margin: 0 }}>
                交付健康分权重（%）
              </Typography.Title>
              <Tag
                color={weightSum === 100 ? 'success' : 'warning'}
                style={{ marginInlineEnd: 0, fontVariantNumeric: 'tabular-nums' }}
              >
                合计 {weightSum}%{weightSum === 100 ? '（已达 100%）' : '（建议配平 100%）'}
              </Tag>
            </Space>
            <Typography.Paragraph type="secondary" style={{ marginTop: 0, fontSize: 12 }}>
              仪表盘「交付健康度」按 4 个维度加权合成 0-100 分，无样本维度自动剔除；全 0 保存按各 25 生效
            </Typography.Paragraph>
            <div
              style={{
                display: 'grid',
                gridTemplateColumns: 'repeat(2, minmax(0, 1fr))',
                gap: '0 20px',
                maxWidth: 680,
              }}
            >
              <Form.Item
                name="health_weight_build"
                label="构建稳定性权重"
                rules={[{ required: true, message: '权重不能为空' }]}
              >
                <InputNumber min={0} max={100} style={{ width: '100%' }} placeholder="25" />
              </Form.Item>
              <Form.Item
                name="health_weight_deploy"
                label="部署成功率权重"
                rules={[{ required: true, message: '权重不能为空' }]}
              >
                <InputNumber min={0} max={100} style={{ width: '100%' }} placeholder="25" />
              </Form.Item>
              <Form.Item
                name="health_weight_approval"
                label="审批时效权重"
                rules={[{ required: true, message: '权重不能为空' }]}
                extra="口径：审批单在 4 小时 SLA 内完成裁决的比例"
              >
                <InputNumber min={0} max={100} style={{ width: '100%' }} placeholder="25" />
              </Form.Item>
              <Form.Item
                name="health_weight_gitops"
                label="GitOps 一致性权重"
                rules={[{ required: true, message: '权重不能为空' }]}
                extra="口径：100% ×（1 − 漂移应用数 / 应用总数），数据源为 drift 检测"
              >
                <InputNumber min={0} max={100} style={{ width: '100%' }} placeholder="25" />
              </Form.Item>
            </div>
            <Space>
              <Button type="primary" loading={saveMutation.isPending} onClick={() => form.submit()}>
                保存
              </Button>
              <Button onClick={restoreDefaults} disabled={!defaults}>
                恢复默认
              </Button>
            </Space>
            <Typography.Paragraph type="secondary" style={{ marginTop: 12, fontSize: 12 }}>
              页面配置持久于数据库且优先于环境变量；「恢复默认」仅回填表单，需点击保存才生效
            </Typography.Paragraph>
          </>
        )}
      </Form>
    </SettingsSection>
  )
}
