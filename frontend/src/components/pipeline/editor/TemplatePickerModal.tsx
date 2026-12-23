import { useMutation, useQuery } from '@tanstack/react-query'
import { Alert, Button, Card, Empty, Modal, Popconfirm, Skeleton, Space, Tag, Typography, message } from 'antd'
import { listPipelineTemplateOptions } from '../../../api/settings'
import { applyPipelineTemplate, type SavePipelineNodesResult } from '../../../api/pipelines'
import { extractErrorMessage } from '../../../api/client'
import { TemplateTopologyStrip } from '../../../pages/settings/PipelineTemplateSettings'
import type { PipelineTemplate } from '../../../types/setting'

interface TemplatePickerModalProps {
  open: boolean
  pipelineId: string
  envType?: 'gitops' | 'host'
  defaultTemplateId?: string
  hasExistingNodes: boolean
  onClose: () => void
  onApplied: (result: SavePipelineNodesResult, templateName: string) => void
}

export default function TemplatePickerModal({
  open,
  pipelineId,
  envType,
  defaultTemplateId,
  hasExistingNodes,
  onClose,
  onApplied,
}: TemplatePickerModalProps) {
  const query = useQuery({
    queryKey: ['pipeline-template-options', envType ?? ''],
    queryFn: () => listPipelineTemplateOptions(envType),
    enabled: open,
    staleTime: 30_000,
  })

  const applyMutation = useMutation({
    mutationFn: async (tmpl: PipelineTemplate) => {
      const res = await applyPipelineTemplate(pipelineId, tmpl.id)
      return { res, name: tmpl.name }
    },
    onSuccess: ({ res, name }) => {
      message.success(`已套用模板「${name}」并自动填充应用/环境参数`)
      onApplied(res, name)
      onClose()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  return (
    <Modal
      title="按场景选择 DAG 流水线模板"
      open={open}
      onCancel={onClose}
      footer={<Button onClick={onClose}>关闭</Button>}
      width={760}
      destroyOnHidden
    >
      {hasExistingNodes && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 14 }}
          message="当前画布已有节点，套用模板将替换为模板节点"
          description="旧节点会被安全归档，历史运行记录与日志完整保留。"
        />
      )}
      {query.isLoading ? (
        <Skeleton active paragraph={{ rows: 5 }} />
      ) : query.isError ? (
        <Alert type="error" showIcon message={extractErrorMessage(query.error)} />
      ) : (query.data ?? []).length === 0 ? (
        <Empty description="暂无可用的流水线模板" />
      ) : (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 12, maxHeight: 480, overflowY: 'auto' }}>
          {[...(query.data ?? [])]
            .sort((a, b) => {
              if (defaultTemplateId) {
                if (a.id === defaultTemplateId && b.id !== defaultTemplateId) return -1
                if (b.id === defaultTemplateId && a.id !== defaultTemplateId) return 1
              }
              return 0
            })
            .map((tmpl) => {
            const isEnvDefault = Boolean(defaultTemplateId && tmpl.id === defaultTemplateId)
            const recommended = isEnvDefault || Boolean(envType && tmpl.target_env_type === envType)
            const applyBtn = (
              <Button
                type={recommended ? 'primary' : 'default'}
                size="small"
                loading={applyMutation.isPending && applyMutation.variables?.id === tmpl.id}
                onClick={hasExistingNodes ? undefined : () => applyMutation.mutate(tmpl)}
              >
                套用模板
              </Button>
            )
            return (
              <Card
                key={tmpl.id}
                size="small"
                title={
                  <Space size={6} wrap>
                    <span>{tmpl.name}</span>
                    {isEnvDefault ? <Tag color="purple">环境默认</Tag> : recommended ? <Tag color="green">推荐</Tag> : null}
                    {tmpl.is_builtin ? <Tag color="blue">内置</Tag> : null}
                    <Tag>v{tmpl.version}</Tag>
                  </Space>
                }
                extra={
                  hasExistingNodes ? (
                    <Popconfirm
                      title={`确认套用「${tmpl.name}」覆盖当前画布？`}
                      onConfirm={() => applyMutation.mutate(tmpl)}
                    >
                      {applyBtn}
                    </Popconfirm>
                  ) : (
                    applyBtn
                  )
                }
              >
                {tmpl.description ? (
                  <Typography.Paragraph type="secondary" style={{ fontSize: 12, marginBottom: 8 }}>
                    {tmpl.description}
                  </Typography.Paragraph>
                ) : null}
                <TemplateTopologyStrip nodes={tmpl.nodes ?? []} />
              </Card>
            )
          })}
        </div>
      )}
    </Modal>
  )
}
