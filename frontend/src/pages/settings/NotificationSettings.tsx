import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  BellOutlined,
  DingdingOutlined,
  GlobalOutlined,
  ReloadOutlined,
  SendOutlined,
  WechatOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Form,
  Input,
  Skeleton,
  Space,
  Switch,
  Tag,
  Typography,
  message,
} from 'antd'
import {
  getNotificationSettings,
  testNotificationSettings,
  updateNotificationSettings,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import QueryState from '../../components/ui/QueryState'
import { ui } from '../../theme/tokens'
import type {
  NotificationSettings,
  NotificationTestChannelResult,
  NotificationTestResult,
} from '../../types/setting'
import SettingsSection from './SettingsSection'

const channelLabels: Record<string, string> = {
  dingtalk: '钉钉机器人',
  feishu: '飞书机器人',
  wecom: '企业微信群机器人',
}

interface FormValues {
  enabled: boolean
  external_url?: string
  dingtalk_webhook_url?: string
  dingtalk_secret?: string
  feishu_webhook_url?: string
  feishu_secret?: string
  wecom_webhook_url?: string
}

export default function NotificationSettingsPage() {
  const queryClient = useQueryClient()
  const [form] = Form.useForm<FormValues>()
  const [testResult, setTestResult] = useState<NotificationTestResult | null>(null)
  const enabled = Form.useWatch('enabled', form) ?? false
  const dingtalkUrl = Form.useWatch('dingtalk_webhook_url', form)
  const feishuUrl = Form.useWatch('feishu_webhook_url', form)
  const wecomUrl = Form.useWatch('wecom_webhook_url', form)
  const configuredChannels = [
    dingtalkUrl ? '钉钉' : null,
    feishuUrl ? '飞书' : null,
    wecomUrl ? '企业微信' : null,
  ].filter(Boolean)

  const settingsQuery = useQuery({
    queryKey: ['notification-settings'],
    queryFn: getNotificationSettings,
  })

  useEffect(() => {
    if (settingsQuery.data) {
      form.setFieldsValue(settingsQuery.data)
    }
  }, [settingsQuery.data, form])

  const saveMutation = useMutation({
    mutationKey: ['settings-save'],
    mutationFn: (values: NotificationSettings) => updateNotificationSettings(values),
    onSuccess: () => {
      message.success('通知配置已保存并即时生效')
      void queryClient.invalidateQueries({ queryKey: ['notification-settings'] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const testMutation = useMutation({
    mutationFn: () => testNotificationSettings(),
    onSuccess: (res) => {
      setTestResult(res)
      const list = res.results ?? res.channels ?? []
      const hasFail = list.some((c) => !(c.ok ?? c.success))
      if (hasFail || res.ok === false) {
        message.warning(res.message || '部分通知渠道发送失败，请查看下方明细')
      } else {
        message.success(res.message || '测试通知发送成功')
      }
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  return (
    <SettingsSection
      icon={<BellOutlined />}
      title="通知配置"
      badge={
        enabled && configuredChannels.length > 0 ? (
          <Tag color="success">已启用 · {configuredChannels.join(' + ')}</Tag>
        ) : (
          <Tag>{enabled ? '待配置渠道' : '未启用'}</Tag>
        )
      }
      description="配置保存后立即生效（热更新），无需重启服务；用于审批申请、审批结果与部署状态推送到 IM 群机器人。"
      extra={
        <Button
          icon={<ReloadOutlined />}
          aria-label="刷新通知配置"
          onClick={() => void settingsQuery.refetch()}
          loading={settingsQuery.isFetching}
        >
          刷新
        </Button>
      }
    >
      {settingsQuery.isError ? (
        <div style={{ marginBottom: 14 }}>
          <QueryState
            isError
            error={settingsQuery.error}
            errorTitle="通知配置加载失败"
            onRetry={() => void settingsQuery.refetch()}
            retrying={settingsQuery.isFetching}
            compact
          />
        </div>
      ) : null}

      <Form
        form={form}
        layout="vertical"
        initialValues={{ enabled: false }}
        onFinish={(values) =>
          saveMutation.mutate({
            enabled: values.enabled,
            external_url: values.external_url?.trim() ?? '',
            dingtalk_webhook_url: values.dingtalk_webhook_url ?? '',
            dingtalk_secret: values.dingtalk_secret ?? '',
            feishu_webhook_url: values.feishu_webhook_url ?? '',
            feishu_secret: values.feishu_secret ?? '',
            wecom_webhook_url: values.wecom_webhook_url ?? '',
          })
        }
      >
        {settingsQuery.isLoading ? (
          <Skeleton active paragraph={{ rows: 5 }} title={false} />
        ) : (
          <>
            <div className="ud-notify-enable">
              <span>启用通知</span>
              <Form.Item name="enabled" noStyle valuePropName="checked">
                <Switch checkedChildren="开" unCheckedChildren="关" />
              </Form.Item>
              <span className="ud-notify-hint">
                关闭并保存后所有渠道暂停推送，已填写的 Webhook 与密钥仍保留
              </span>
            </div>

            <div className="ud-settings-subpanel">
              <div className="ud-settings-subpanel-head">
                <Space className="ud-settings-subpanel-title">
                  <GlobalOutlined style={{ color: ui.primaryText }} />
                  <span>平台访问地址（深链直达）</span>
                </Space>
              </div>
              <Form.Item
                name="external_url"
                label="平台对外访问地址（External URL）"
                rules={[
                  {
                    validator: (_, value) =>
                      !value || /^https?:\/\//.test(value)
                        ? Promise.resolve()
                        : Promise.reject(new Error('必须以 http:// 或 https:// 开头')),
                  },
                ]}
                extra="用于生成审批卡片、部署失败诊断与一键回滚深链（如 https://unideploy.example.com），末尾无需斜杠。"
                style={{ marginBottom: 0 }}
              >
                <Input placeholder="https://unideploy.example.com" />
              </Form.Item>
            </div>

            <div className="ud-settings-subpanel">
              <div className="ud-settings-subpanel-head">
                <Space className="ud-settings-subpanel-title">
                  <DingdingOutlined style={{ color: ui.primaryText }} />
                  <span>钉钉机器人</span>
                </Space>
                <Tag color={dingtalkUrl ? 'success' : undefined}>
                  {dingtalkUrl ? '已配置' : '未配置'}
                </Tag>
              </div>
              <Form.Item
                name="dingtalk_webhook_url"
                label="Webhook URL"
                rules={[
                  {
                    validator: (_, value) =>
                      !value || /^https?:\/\//.test(value)
                        ? Promise.resolve()
                        : Promise.reject(new Error('必须以 http:// 或 https:// 开头')),
                  },
                ]}
              >
                <Input placeholder="https://oapi.dingtalk.com/robot/send?access_token=xxx" />
              </Form.Item>
              <Form.Item
                name="dingtalk_secret"
                label="加签密钥（可选）"
                extra="Webhook URL 清空保存即移除该渠道（掩码值原样提交=保持不变）"
                style={{ marginBottom: 0 }}
              >
                <Input.Password
                  placeholder="安全设置选择「加签」时的密钥"
                  autoComplete="new-password"
                />
              </Form.Item>
            </div>

            <div className="ud-settings-subpanel">
              <div className="ud-settings-subpanel-head">
                <Space className="ud-settings-subpanel-title">
                  <SendOutlined style={{ color: ui.primaryText }} />
                  <span>飞书机器人</span>
                </Space>
                <Tag color={feishuUrl ? 'success' : undefined}>
                  {feishuUrl ? '已配置' : '未配置'}
                </Tag>
              </div>
              <Form.Item
                name="feishu_webhook_url"
                label="Webhook URL"
                rules={[
                  {
                    validator: (_, value) =>
                      !value || /^https?:\/\//.test(value)
                        ? Promise.resolve()
                        : Promise.reject(new Error('必须以 http:// 或 https:// 开头')),
                  },
                ]}
              >
                <Input placeholder="https://open.feishu.cn/open-apis/bot/v2/hook/xxx" />
              </Form.Item>
              <Form.Item
                name="feishu_secret"
                label="签名校验密钥（可选）"
                extra="Webhook URL 清空保存即移除该渠道（掩码值原样提交=保持不变）"
                style={{ marginBottom: 0 }}
              >
                <Input.Password placeholder="开启签名校验时的密钥" autoComplete="new-password" />
              </Form.Item>
            </div>

            <div className="ud-settings-subpanel" style={{ marginBlockEnd: 16 }}>
              <div className="ud-settings-subpanel-head">
                <Space className="ud-settings-subpanel-title">
                  <WechatOutlined style={{ color: '#00b578' }} />
                  <span>企业微信群机器人</span>
                </Space>
                <Tag color={wecomUrl ? 'success' : undefined}>
                  {wecomUrl ? '已配置' : '未配置'}
                </Tag>
              </div>
              <Form.Item
                name="wecom_webhook_url"
                label="Webhook URL"
                rules={[
                  {
                    validator: (_, value) =>
                      !value || /^https?:\/\//.test(value)
                        ? Promise.resolve()
                        : Promise.reject(new Error('必须以 http:// 或 https:// 开头')),
                  },
                ]}
              >
                <Input placeholder="https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=xxx" />
              </Form.Item>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                Webhook URL 清空保存即移除该渠道（掩码值原样提交=保持不变）；企业微信渠道使用
                Markdown 消息推送，审批申请会自动 @ 审批人（用户名需与企微 userid 一致）。
              </Typography.Text>
            </div>

            {testResult && (() => {
              const items: NotificationTestChannelResult[] =
                testResult.results ?? testResult.channels ?? []
              const hasFail = items.some((i) => !(i.ok ?? i.success)) || testResult.ok === false
              return (
                <Alert
                  type={hasFail ? 'warning' : 'success'}
                  showIcon
                  closable
                  onClose={() => setTestResult(null)}
                  style={{ marginBottom: 14 }}
                  data-testid="notification-test-result"
                  message={testResult.message || (hasFail ? '部分渠道测试发送失败' : '测试通知已发送')}
                  description={
                    items.length > 0 ? (
                      <Space direction="vertical" size={4} style={{ width: '100%' }}>
                        {items.map((item) => {
                          const ok = Boolean(item.ok ?? item.success)
                          return (
                            <Space key={item.channel} size={8} wrap>
                              <Tag color={ok ? 'success' : 'error'} style={{ marginInlineEnd: 0 }}>
                                {channelLabels[item.channel] ?? item.channel} · {ok ? '成功' : '失败'}
                              </Tag>
                              <Typography.Text type={ok ? 'secondary' : 'danger'} style={{ fontSize: 12 }}>
                                {item.error || item.message || (ok ? '已投递' : '发送失败')}
                              </Typography.Text>
                            </Space>
                          )
                        })}
                      </Space>
                    ) : undefined
                  }
                />
              )
            })()}

            <Space wrap>
              <Button
                type="primary"
                icon={<SendOutlined />}
                loading={saveMutation.isPending}
                onClick={() => form.submit()}
              >
                保存
              </Button>
              <Button
                icon={<BellOutlined />}
                loading={testMutation.isPending}
                onClick={() => testMutation.mutate()}
              >
                发送测试通知
              </Button>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                {enabled
                  ? '保存后可点击「发送测试通知」逐渠道校验群机器人连通性'
                  : '当前为停用状态，点击保存即可使停用生效'}
              </Typography.Text>
            </Space>
          </>
        )}
      </Form>
    </SettingsSection>
  )
}
