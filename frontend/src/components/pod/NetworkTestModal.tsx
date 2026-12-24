import { useEffect, useState } from 'react'
import { Alert, Button, Form, Input, InputNumber, Modal, Select, Space, Tag, Typography } from 'antd'
import { ThunderboltOutlined } from '@ant-design/icons'
import { runApplicationNetworkTest, runNetworkTest } from '../../api/pods'
import { extractErrorMessage } from '../../api/client'
import type { NetworkTestResult, PodSummary } from '../../types/pod'
import { terminal } from '../../theme/tokens'

interface NetworkTestModalProps {
  applicationId?: string
  pod: PodSummary | null
  onClose: () => void
}

interface FormValues {
  host: string
  port: number
  container?: string
}

/**
 * Pod 网络测试弹窗：在目标 Pod 内执行 nc/curl 探测 目标地址:端口 的 TCP 连通性
 */
export default function NetworkTestModal({ applicationId, pod, onClose }: NetworkTestModalProps) {
  const [form] = Form.useForm<FormValues>()
  const [result, setResult] = useState<NetworkTestResult | null>(null)
  const [running, setRunning] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    if (pod) {
      setResult(null)
      setError('')
      form.setFieldsValue({
        host: '',
        port: 80,
        container: pod.containers[0]?.name,
      })
    }
  }, [pod, form])

  const handleRun = async () => {
    if (!pod) return
    try {
      const values = await form.validateFields()
      setRunning(true)
      setError('')
      setResult(null)
      const payload = {
        host: values.host.trim(),
        port: values.port,
        container: values.container || undefined,
        environment: pod.environment,
      }
      const res = applicationId
        ? await runApplicationNetworkTest(applicationId, pod.namespace, pod.name, payload)
        : await runNetworkTest(pod.namespace, pod.name, payload)
      setResult(res)
    } catch (err) {
      if (err && typeof err === 'object' && 'errorFields' in err) return
      setError(extractErrorMessage(err))
    } finally {
      setRunning(false)
    }
  }

  const containerOptions = pod?.containers.map((c) => ({ value: c.name, label: c.name })) ?? []

  return (
    <Modal
      title={
        <Space size="small" wrap>
          <Typography.Text strong>网络测试</Typography.Text>
          <Typography.Text code>{pod?.name}</Typography.Text>
          {pod && <Typography.Text type="secondary">[{pod.environment}]</Typography.Text>}
        </Space>
      }
      open={!!pod}
      onCancel={onClose}
      footer={
        <Button type="primary" onClick={onClose}>
          关闭
        </Button>
      }
      width="min(620px, 94vw)"
      destroyOnHidden
    >
      <Form form={form} layout="vertical" onFinish={() => void handleRun()}>
        <div
          style={{
            display: 'grid',
            gridTemplateColumns:
              containerOptions.length > 1
                ? 'repeat(auto-fit, minmax(150px, 1fr))'
                : 'minmax(200px, 1fr) 120px',
            gap: 12,
          }}
        >
          <Form.Item
            name="host"
            label="目标地址"
            rules={[
              { required: true, message: '目标地址不能为空' },
              {
                pattern: /^(?:[A-Za-z0-9._-]+|\[?[0-9a-fA-F:]+\]?)$/,
                message: '仅支持 IPv4 / IPv6 / 域名',
              },
            ]}
          >
            <Input placeholder="如 db.internal、10.0.0.5 或 fd00::1" />
          </Form.Item>
          <Form.Item
            name="port"
            label="端口"
            rules={[{ required: true, message: '端口不能为空' }]}
          >
            <InputNumber min={1} max={65535} style={{ width: '100%' }} />
          </Form.Item>
          {containerOptions.length > 1 && (
            <Form.Item name="container" label="容器">
              <Select options={containerOptions} style={{ width: '100%' }} />
            </Form.Item>
          )}
        </div>
        <Form.Item>
          <Button
            type="primary"
            htmlType="submit"
            icon={<ThunderboltOutlined />}
            loading={running}
          >
            开始测试
          </Button>
        </Form.Item>
      </Form>

      {error && <Alert type="error" showIcon message={error} />}
      {result && (
        <Space direction="vertical" size="small" style={{ width: '100%' }}>
          <Space wrap>
            {result.success ? <Tag color="success">成功</Tag> : <Tag color="error">失败</Tag>}
            <Tag color="blue">耗时 {result.latency_ms} ms</Tag>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {result.host}:{result.port} · 环境 {result.environment}
            </Typography.Text>
          </Space>
          <pre
            style={{
              background: terminal.background,
              color: terminal.foreground,
              padding: 12,
              borderRadius: 8,
              maxHeight: 220,
              overflow: 'auto',
              fontSize: 12,
              whiteSpace: 'pre-wrap',
              wordBreak: 'break-all',
              margin: 0,
            }}
          >
            {result.output || result.error || '（无输出）'}
          </pre>
        </Space>
      )}
    </Modal>
  )
}
