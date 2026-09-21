import { useEffect } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { CloudUploadOutlined, ReloadOutlined } from '@ant-design/icons'
import { Alert, Button, Card, Form, Input, Space, Spin, Typography, message } from 'antd'
import { getSWRConfig, updateSWRConfig } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import type { SWRConfig } from '../../types/setting'

interface FormValues {
  region: string
  access_key: string
  secret_key: string
  project_id: string
}

export default function SWRSettingsPage() {
  const [form] = Form.useForm<FormValues>()

  const configQuery = useQuery({
    queryKey: ['swr-config'],
    queryFn: getSWRConfig,
  })

  useEffect(() => {
    if (configQuery.data) {
      form.setFieldsValue(configQuery.data)
    }
  }, [configQuery.data, form])

  const saveMutation = useMutation({
    mutationFn: (values: SWRConfig) => updateSWRConfig(values),
    onSuccess: () => message.success('SWR 配置已保存并即时生效'),
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  return (
    <Card
      title={
        <Space>
          <CloudUploadOutlined />
          <span>华为云 SWR 镜像仓库</span>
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
      {configQuery.isLoading ? (
        <Spin style={{ display: 'block', margin: '48px auto' }} />
      ) : (
        <>
          <Alert
            type="info"
            showIcon
            style={{ marginBottom: 16 }}
            message="配置后可在应用中选择「华为云 SWR」镜像仓库类型，系统通过 AK/SK 换取 IAM 临时 Token 拉取镜像 Tag 列表；保存后立即生效"
          />
          <Form
            form={form}
            layout="vertical"
            style={{ maxWidth: 640 }}
            onFinish={(values) => saveMutation.mutate(values)}
          >
            <Form.Item
              name="region"
              label="区域"
              rules={[{ required: true, message: '区域不能为空' }]}
            >
              <Input placeholder="cn-north-4" />
            </Form.Item>
            <Form.Item
              name="access_key"
              label="Access Key（AK）"
              rules={[{ required: true, message: 'AK 不能为空' }]}
            >
              <Input placeholder="华为云 IAM Access Key" />
            </Form.Item>
            <Form.Item
              name="secret_key"
              label="Secret Key（SK）"
              rules={[{ required: true, message: 'SK 不能为空' }]}
            >
              <Input.Password placeholder="华为云 IAM Secret Key" autoComplete="new-password" />
            </Form.Item>
            <Form.Item
              name="project_id"
              label="项目 ID"
              rules={[{ required: true, message: '项目 ID 不能为空' }]}
            >
              <Input placeholder="IAM 项目 ID（可在「我的凭证」查看）" />
            </Form.Item>
            <Space>
              <Button
                type="primary"
                loading={saveMutation.isPending}
                onClick={() => form.submit()}
              >
                保存
              </Button>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                保存后立即生效（热更新），无需重启服务
              </Typography.Text>
            </Space>
          </Form>
        </>
      )}
    </Card>
  )
}
