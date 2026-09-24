import { useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  Alert,
  Button,
  Card,
  Checkbox,
  Form,
  Modal,
  Space,
  Spin,
  Tabs,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import { executeTakeover, previewTakeover } from '../../api/takeover'
import { extractErrorMessage } from '../../api/client'
import DiffView from '../../components/takeover/DiffView'
import YamlBlock from '../../components/takeover/YamlBlock'
import type { TakeoverPreviewItem } from '../../types/takeover'

/** 一致性 Tag：一致/轻微差异/重大差异/未验证 */
function ConsistencyTag({ item }: { item: TakeoverPreviewItem }) {
  if (item.render_consistent === true) {
    return <Tag color="success">渲染一致</Tag>
  }
  if (item.render_consistent === null) {
    return <Tag>未验证</Tag>
  }
  if (item.severity === 'major') {
    return <Tag color="error">有重大差异</Tag>
  }
  return <Tag color="warning">有轻微差异</Tag>
}

interface ExecuteFormValues {
  auto_sync: boolean
  overwrite: boolean
  create_mr: boolean
}

export default function TakeoverPreviewPage() {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const envId = searchParams.get('env_id') ?? ''
  const apps = useMemo(
    () => (searchParams.get('apps') ?? '').split(',').filter(Boolean),
    [searchParams],
  )
  const [executeTarget, setExecuteTarget] = useState<string[]>()
  const [executeForm] = Form.useForm<ExecuteFormValues>()

  const { data, isLoading, error } = useQuery({
    queryKey: ['takeover-preview', envId, apps.join(',')],
    queryFn: () => previewTakeover(envId, apps),
    enabled: !!envId && apps.length > 0,
  })

  const executeMutation = useMutation({
    mutationFn: ({ names, opts }: { names: string[]; opts: ExecuteFormValues }) =>
      executeTakeover(envId, names, {
        auto_sync: opts.auto_sync,
        create_mr: opts.create_mr,
        commit_message: '',
        overwrite: opts.overwrite,
      }),
    onSuccess: (result) => {
      message.success(`接管任务已创建（共 ${result.total} 个应用）`)
      navigate(`/takeover/tasks/${result.task_id}`)
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const previews = data?.previews ?? []

  const openExecute = (names: string[]) => {
    if (names.length === 0) return
    executeForm.resetFields()
    setExecuteTarget(names)
  }

  const appTabs = (item: TakeoverPreviewItem) => [
    { key: 'values', label: 'values.yaml', children: <YamlBlock value={item.values_yaml} /> },
    { key: 'chart', label: 'Chart.yaml', children: <YamlBlock value={item.chart_yaml} maxHeight={260} /> },
    { key: 'meta', label: 'meta.yaml', children: <YamlBlock value={item.meta_yaml} maxHeight={260} /> },
  ]

  if (!envId || apps.length === 0) {
    return (
      <Alert
        type="warning"
        showIcon
        message="缺少扫描参数"
        description="请从接管页选择 Deployment 后再进入预览。"
        action={
          <Button size="small" onClick={() => navigate('/takeover')}>
            返回接管页
          </Button>
        }
      />
    )
  }

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Space style={{ width: '100%', justifyContent: 'space-between' }}>
        <Typography.Title level={4} style={{ marginBottom: 0 }}>
          反推结果预览
        </Typography.Title>
        <Space>
          <Button onClick={() => navigate('/takeover')}>取消</Button>
          <Button
            type="primary"
            disabled={previews.length === 0}
            onClick={() => openExecute(previews.map((p) => `${p.namespace}/${p.app}`))}
          >
            全部接管（{previews.length}）
          </Button>
        </Space>
      </Space>

      {error ? (
        <Alert
          type="error"
          showIcon
          message="预览失败"
          description={extractErrorMessage(error)}
          action={
            <Button size="small" onClick={() => navigate('/takeover')}>
              返回接管页
            </Button>
          }
        />
      ) : null}

      {isLoading ? (
        <Card>
          <div style={{ textAlign: 'center', padding: 32 }}>
            <Spin tip="正在反推并渲染验证，可能需要数十秒…" size="large">
              <div style={{ minHeight: 60 }} />
            </Spin>
          </div>
        </Card>
      ) : null}

      {previews.map((item) => {
        return (
          <Card
            key={`${item.namespace}/${item.app}`}
            title={
              <Space wrap>
                <span>{item.app}</span>
                <Typography.Text type="secondary" style={{ fontSize: 13, fontWeight: 400 }}>
                  {item.namespace}
                </Typography.Text>
                <Tag color="blue">{item.template || '未匹配模板'}</Tag>
                {item.template ? (
                  <Tag>置信度 {Math.round(item.confidence * 100)}%</Tag>
                ) : null}
                <ConsistencyTag item={item} />
              </Space>
            }
            extra={
              <Space>
                {item.render_consistent === false && item.severity === 'major' ? (
                  <Tooltip title="渲染差异重大，执行接管时将被自动跳过">
                    <Button size="small" onClick={() => openExecute([`${item.namespace}/${item.app}`])}>
                      接管
                    </Button>
                  </Tooltip>
                ) : (
                  <Button size="small" type="primary" onClick={() => openExecute([`${item.namespace}/${item.app}`])}>
                    接管
                  </Button>
                )}
              </Space>
            }
          >
            <Tabs items={appTabs(item)} size="small" />
            {item.render_consistent === false ? (
              <Card
                type="inner"
                size="small"
                title={
                  item.severity === 'major' ? (
                    <Typography.Text type="danger">渲染差异（重大）</Typography.Text>
                  ) : (
                    <Typography.Text type="warning">渲染差异（轻微）</Typography.Text>
                  )
                }
              >
                <DiffView diff={item.diff} details={item.diff_details} />
              </Card>
            ) : null}
          </Card>
        )
      })}

      <Modal
        title={`确认接管（${executeTarget?.length ?? 0} 个应用）`}
        open={!!executeTarget}
        confirmLoading={executeMutation.isPending}
        okText="开始接管"
        cancelText="取消"
        onOk={() =>
          executeForm
            .validateFields()
            .then((opts) => executeMutation.mutate({ names: executeTarget!, opts }))
            .catch(() => undefined)
        }
        onCancel={() => setExecuteTarget(undefined)}
      >
        <Typography.Paragraph type="secondary" style={{ fontSize: 13 }}>
          有重大差异（major）的应用会被后端自动跳过；轻微差异与渲染一致的应用将写入模板仓并创建
          ArgoCD Application。
        </Typography.Paragraph>
        <Typography.Paragraph style={{ fontSize: 13 }}>
          <Typography.Text strong>接管列表：</Typography.Text>
          <Typography.Paragraph code style={{ marginTop: 4, marginBottom: 0 }}>
            {(executeTarget ?? []).join('、')}
          </Typography.Paragraph>
        </Typography.Paragraph>
        <Form form={executeForm} layout="vertical" initialValues={{ auto_sync: false, overwrite: false, create_mr: false }}>
          <Form.Item name="auto_sync" valuePropName="checked" extra="接管过程仍会执行一次首次同步；不勾选时，后续 Git 变更需要手动同步。" style={{ marginBottom: 8 }}>
            <Checkbox>接管完成后开启自动同步（可选）</Checkbox>
          </Form.Item>
          <Form.Item name="overwrite" valuePropName="checked" style={{ marginBottom: 8 }}>
            <Checkbox>模板文件已存在时允许覆盖</Checkbox>
          </Form.Item>
          <Form.Item name="create_mr" valuePropName="checked" style={{ marginBottom: 0 }}>
            <Checkbox>以 MR 方式写入模板仓</Checkbox>
          </Form.Item>
        </Form>
        {executeMutation.isError ? (
          <Alert
            style={{ marginTop: 12 }}
            type="error"
            showIcon
            message={extractErrorMessage(executeMutation.error)}
          />
        ) : null}
      </Modal>
    </Space>
  )
}
