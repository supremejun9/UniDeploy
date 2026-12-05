import { useEffect } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiOutlined, LinkOutlined, ReloadOutlined } from '@ant-design/icons'
import { Alert, Button, Card, Form, Input, Space, Typography, message, Skeleton } from 'antd'
import { getJenkinsConfig, testJenkinsConnection, updateJenkinsConfig } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'

interface FormValues {
  url: string
  username: string
  api_token: string
}

export default function JenkinsSettingsPage() {
  const [form] = Form.useForm<FormValues>()
  const queryClient = useQueryClient()

  const configQuery = useQuery({
    queryKey: ['jenkins-config'],
    queryFn: getJenkinsConfig,
  })

  useEffect(() => {
    if (configQuery.data) {
      form.setFieldsValue({
        url: configQuery.data.url,
        username: configQuery.data.username,
        api_token: '',
      })
    }
  }, [configQuery.data, form])

  const saveMutation = useMutation({
    mutationKey: ['settings-save'],
    mutationFn: (values: FormValues) =>
      updateJenkinsConfig({
        url: values.url.trim(),
        username: values.username.trim(),
        api_token: values.api_token,
        token_set: false,
      }),
    onSuccess: () => {
      message.success('Jenkins 配置已保存并即时生效')
      queryClient.invalidateQueries({ queryKey: ['jenkins-config'] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const testMutation = useMutation({
    mutationFn: async () => {
      const values = await form.validateFields()
      return testJenkinsConnection({
        url: values.url.trim(),
        username: values.username.trim(),
        api_token: values.api_token || undefined,
      })
    },
    onSuccess: (data) => message.success(data.message || 'Jenkins 连接成功'),
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const tokenSet = configQuery.data?.token_set ?? false

  return (
    <Card
      title={
        <Space>
          <ApiOutlined />
          <span>Jenkins 配置</span>
        </Space>
      }
      extra={
        <Button
          icon={<ReloadOutlined />}
          onClick={() => configQuery.refetch()}
          loading={configQuery.isFetching}
        />
      }
    >
      {/* Form 始终挂载：useForm 实例须连接到已挂载 Form，Skeleton 门控会触发未连接告警 */}
      <Alert
        type="info"
        showIcon
        style={{ marginBottom: 16 }}
        message="用于流水线构建（触发 Job、拉取日志、接收构建回调）。保存后立即生效（热更新），无需重启服务"
      />
      <Form
        form={form}
        layout="vertical"
        style={{ maxWidth: 640 }}
        onFinish={(values) => saveMutation.mutate(values)}
      >
        {configQuery.isLoading ? (
          <Skeleton active paragraph={{ rows: 5 }} title={false} />
        ) : (
          <>
            <Form.Item
              name="url"
              label="Jenkins URL"
              rules={[
                { required: true, message: 'Jenkins URL 不能为空' },
                {
                  pattern: /^https?:\/\//,
                  message: '必须以 http:// 或 https:// 开头',
                },
              ]}
            >
              <Input placeholder="https://jenkins.example.com" />
            </Form.Item>
            <Form.Item name="username" label="用户名">
              <Input placeholder="Jenkins 用户名" autoComplete="off" />
            </Form.Item>
            <Form.Item
              name="api_token"
              label="API Token"
              extra={
                tokenSet
                  ? '已配置（加密存储）。留空表示沿用已保存的 Token，输入新值则覆盖'
                  : '在 Jenkins「用户 → 安全 → API Token」中生成'
              }
            >
              <Input.Password
                placeholder={tokenSet ? '••••••••（留空沿用已保存 Token）' : 'Jenkins API Token'}
                autoComplete="new-password"
              />
            </Form.Item>
            <Space>
              <Button type="primary" loading={saveMutation.isPending} onClick={() => form.submit()}>
                保存
              </Button>
              <Button
                icon={<LinkOutlined />}
                loading={testMutation.isPending}
                onClick={() => testMutation.mutate()}
              >
                测试连接
              </Button>
            </Space>
            <Typography.Paragraph type="secondary" style={{ marginTop: 12, fontSize: 12 }}>
              测试连接：未填写 Token 时使用已保存的凭证验证；保存后 Token 加密存储并热更新生效
            </Typography.Paragraph>
          </>
        )}
      </Form>
    </Card>
  )
}
