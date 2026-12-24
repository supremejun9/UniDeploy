import { useEffect } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  BellOutlined,
  DingdingOutlined,
  ReloadOutlined,
  SendOutlined,
  WechatOutlined,
} from '@ant-design/icons'
import {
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
import { getNotificationSettings, updateNotificationSettings } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import QueryState from '../../components/ui/QueryState'
import { ui } from '../../theme/tokens'
import type { NotificationSettings } from '../../types/setting'
import SettingsSection from './SettingsSection'

interface FormValues {
  enabled: boolean
  dingtalk_webhook_url?: string
  dingtalk_secret?: string
  feishu_webhook_url?: string
  feishu_secret?: string
  wecom_webhook_url?: string
}

export default function NotificationSettingsPage() {
  const [form] = Form.useForm<FormValues>()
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
    onSuccess: () => message.success('通知配置已保存并即时生效'),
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

            <Space>
              <Button
                type="primary"
                icon={<SendOutlined />}
                loading={saveMutation.isPending}
                onClick={() => form.submit()}
              >
                保存
              </Button>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                {enabled
                  ? '启用时请至少填写一个渠道的 Webhook URL'
                  : '当前为停用状态，点击保存即可使停用生效'}
              </Typography.Text>
            </Space>
          </>
        )}
      </Form>
    </SettingsSection>
  )
}
