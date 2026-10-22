import { Card, Form, Input, InputNumber, Typography } from 'antd'
import { NODE_TYPE_META } from '../dagMeta'
import type { DagFlowNode, DagNodeData } from './types'

interface PropertiesPanelProps {
  selected: DagFlowNode | null
  /** 属性变更即回写画布节点 data（保存时统一转换提交） */
  onChange: (patch: Partial<DagNodeData>) => void
}

const stringConfig = (config: Record<string, unknown>, key: string): string => {
  const v = config[key]
  return typeof v === 'string' ? v : ''
}

/** 右侧属性面板：按节点类型渲染对应 config 表单，变更实时同步画布 */
export default function PropertiesPanel({ selected, onChange }: PropertiesPanelProps) {
  if (!selected) {
    return (
      <Card size="small" title="属性" style={{ width: 280, flexShrink: 0 }}>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          选中画布上的节点后可编辑其配置
        </Typography.Text>
      </Card>
    )
  }
  const meta = NODE_TYPE_META[selected.data.nodeType]
  const config = selected.data.config
  const setConfig = (key: string, value: unknown) =>
    onChange({ config: { ...config, [key]: value } })

  return (
    <Card size="small" title={`属性 · ${selected.data.nodeName}`} style={{ width: 280, flexShrink: 0 }}>
      <Typography.Paragraph type="secondary" style={{ fontSize: 11, marginBottom: 12 }}>
        {meta.hint}
      </Typography.Paragraph>
      <Form layout="vertical" size="small" component={false}>
        {selected.data.nodeType === 'shell' && (
          <>
            <Form.Item label="镜像" style={{ marginBottom: 10 }}>
              <Input
                data-testid="prop-shell-image"
                placeholder="alpine:3.20"
                value={stringConfig(config, 'image')}
                onChange={(e) => setConfig('image', e.target.value)}
              />
            </Form.Item>
            <Form.Item label="脚本（sh）" required style={{ marginBottom: 10 }}>
              <Input.TextArea
                data-testid="prop-shell-script"
                rows={8}
                placeholder={'set -e\necho hello'}
                value={stringConfig(config, 'script')}
                onChange={(e) => setConfig('script', e.target.value)}
              />
            </Form.Item>
          </>
        )}
        {selected.data.nodeType === 'buildkit' && (
          <Form.Item label="镜像 Tag" style={{ marginBottom: 10 }}>
            <Input
              data-testid="prop-buildkit-tag"
              placeholder="留空则由触发参数 TAG 推导"
              value={stringConfig(config, 'image_tag')}
              onChange={(e) => setConfig('image_tag', e.target.value)}
            />
          </Form.Item>
        )}
        {selected.data.nodeType === 'argocd_deploy' && (
          <>
            <Form.Item label="目标应用" required style={{ marginBottom: 10 }}>
              <Input
                data-testid="prop-deploy-app"
                placeholder="应用名（平台内注册名）"
                value={stringConfig(config, 'app_name')}
                onChange={(e) => setConfig('app_name', e.target.value)}
              />
            </Form.Item>
            <Form.Item label="目标环境" required style={{ marginBottom: 10 }}>
              <Input
                data-testid="prop-deploy-env"
                placeholder="环境名（如 prod）"
                value={stringConfig(config, 'env_name')}
                onChange={(e) => setConfig('env_name', e.target.value)}
              />
            </Form.Item>
          </>
        )}
        <Form.Item label="超时（秒，留空用引擎默认 30min）" style={{ marginBottom: 0 }}>
          <InputNumber
            data-testid="prop-timeout"
            min={1}
            style={{ width: '100%' }}
            value={selected.data.timeoutSeconds ?? undefined}
            onChange={(v) => onChange({ timeoutSeconds: typeof v === 'number' ? v : null })}
          />
        </Form.Item>
      </Form>
    </Card>
  )
}
