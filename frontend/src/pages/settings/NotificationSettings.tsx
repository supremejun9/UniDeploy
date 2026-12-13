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
  Alert,
  Button,
  Card,
  Form,
  Input,
  Space,
  Switch,
  Tag,
  Typography,
  message,
  Skeleton,
} from 'antd'
import { getNotificationSettings, updateNotificationSettings } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import { ui } from '../../theme/tokens'
import type { NotificationSettings } from '../../types/setting'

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
  // 渠道用 useWatch 派生：渲染期直接 getFieldsValue 会在 Form 挂接前排进 setTimeout 触发未连接告警
  const dingtalkUrl = Form.useWatch('dingtalk_webhook_url', form)
  const feishuUrl = Form.useWatch('feishu_webhook_url', form)
  const wecomUrl = Form.useWatch('wecom_webhook_url', form)
  const configuredChannel = dingtalkUrl ? '钉钉' : feishuUrl ? '飞书' : wecomUrl ? '企业微信' : null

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
    // 设置页「未保存改动静止」依赖此 key 识别保存成功
    mutationKey: ['settings-save'],
    mutationFn: (values: NotificationSettings) => updateNotificationSettings(values),
    onSuccess: () => message.success('通知配置已保存并即时生效'),
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  return (
    <Card
      title={
        <Space>
          <BellOutlined />
          <span>通知配置</span>
          {enabled && configuredChannel && <Tag color="success">已启用 · {configuredChannel}</Tag>}
        </Space>
      }
      extra={
        <Button
          icon={<ReloadOutlined />}
          onClick={() => settingsQuery.refetch()}
          loading={settingsQuery.isFetching}
        />
      }
    >
      {/* Form 始终挂载：useWatch 的 form 实例须连接到已挂载 Form，Skeleton 门控会导致 useForm 未连接告警 */}
      <Alert
        type="info"
        showIcon
        style={{ marginBottom: 16 }}
        message="配置保存后立即生效（热更新），无需重启服务；用于审批申请、审批结果与部署状态推送到 IM 群机器人"
      />
      <Form
        form={form}
        layout="vertical"
        style={{ maxWidth: 660 }}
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
              <span className="ud-notify-hint">关闭后所有渠道都不推送</span>
            </div>

            <Card
              size="small"
              className="ud-notify-card"
              title={
                <Space>
                  <DingdingOutlined style={{ color: ui.primaryText }} />
                  钉钉机器人
                </Space>
              }
              extra={<Tag color={dingtalkUrl ? 'success' : undefined}>{dingtalkUrl ? '已配置' : '未配置'}</Tag>}
            >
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
              <Form.Item name="dingtalk_secret" label="加签密钥（可选）" extra="Webhook URL 清空保存即移除该渠道（掩码值原样提交=保持不变）" style={{ marginBottom: 0 }}>
                <Input.Password
                  placeholder="安全设置选择「加签」时的密钥"
                  autoComplete="new-password"
                />
              </Form.Item>
            </Card>

            <Card
              size="small"
              className="ud-notify-card"
              title={
                <Space>
                  <SendOutlined style={{ color: ui.primaryText }} />
                  飞书机器人
                </Space>
              }
              extra={<Tag color={feishuUrl ? 'success' : undefined}>{feishuUrl ? '已配置' : '未配置'}</Tag>}
            >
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
              <Form.Item name="feishu_secret" label="签名校验密钥（可选）" extra="Webhook URL 清空保存即移除该渠道（掩码值原样提交=保持不变）" style={{ marginBottom: 0 }}>
                <Input.Password placeholder="开启签名校验时的密钥" autoComplete="new-password" />
              </Form.Item>
            </Card>

            <Card
              size="small"
              className="ud-notify-card"
              title={
                <Space>
                  <WechatOutlined style={{ color: '#00b578' }} />
                  企业微信群机器人
                </Space>
              }
              extra={<Tag color={wecomUrl ? 'success' : undefined}>{wecomUrl ? '已配置' : '未配置'}</Tag>}
            >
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
                Markdown 消息推送，审批申请会自动 @ 审批人（用户名需与企微 userid 一致）
              </Typography.Text>
            </Card>

            <Space>
              <Button
                type="primary"
                icon={<SendOutlined />}
                loading={saveMutation.isPending}
                onClick={() => form.submit()}
                disabled={!enabled}
              >
                保存
              </Button>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                {enabled ? '启用时至少填写一个渠道的 Webhook URL' : '开启「启用通知」后可保存配置'}
              </Typography.Text>
            </Space>
          </>
        )}
      </Form>
    </Card>
  )
}
