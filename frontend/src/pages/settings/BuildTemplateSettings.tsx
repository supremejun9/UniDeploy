import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  DeleteOutlined,
  EyeOutlined,
  FileTextOutlined,
  HistoryOutlined,
  PlusOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Checkbox,
  Form,
  Input,
  Modal,
  Popconfirm,
  Skeleton,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import {
  createBuildTemplate,
  deleteBuildTemplate,
  listBuildTemplates,
  listBuildTemplateVersions,
  previewBuildTemplate,
  updateBuildTemplate,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import EmptyState from '../../components/EmptyState'
import QueryState from '../../components/ui/QueryState'
import { fontMono } from '../../theme/tokens'
import type { BuildTemplate, BuildTemplateParam, BuildTemplateVersion } from '../../types/setting'
import SettingsSection from './SettingsSection'

interface TemplateFormValues {
  name: string
  category?: string
  remarks?: string
  content: string
  params_schema?: BuildTemplateParam[]
}

interface PreviewFormValues {
  params?: Record<string, string>
}

export default function BuildTemplateSettingsPage() {
  const queryClient = useQueryClient()
  const [modalOpen, setModalOpen] = useState(false)
  const [editing, setEditing] = useState<BuildTemplate | null>(null)
  const [previewing, setPreviewing] = useState<BuildTemplate | null>(null)
  const [previewResult, setPreviewResult] = useState<{
    content: string
    build_args: Record<string, string>
  }>()
  const [historyTemplate, setHistoryTemplate] = useState<BuildTemplate | null>(null)
  const [form] = Form.useForm<TemplateFormValues>()
  const [previewForm] = Form.useForm<PreviewFormValues>()

  const listQuery = useQuery({
    queryKey: ['build-templates'],
    queryFn: listBuildTemplates,
  })
  const versionsQuery = useQuery({
    queryKey: ['build-template-versions', historyTemplate?.id],
    queryFn: () => listBuildTemplateVersions(historyTemplate!.id),
    enabled: !!historyTemplate,
  })

  useEffect(() => {
    if (editing) {
      form.setFieldsValue({
        name: editing.name,
        category: editing.category,
        remarks: editing.remarks,
        content: editing.content,
        params_schema: editing.params_schema ?? [],
      })
    } else {
      form.resetFields()
    }
  }, [editing, form, modalOpen])

  useEffect(() => {
    previewForm.resetFields()
    if (previewing) {
      const defaults: Record<string, string> = {}
      for (const p of previewing.params_schema ?? []) {
        if (p.default) defaults[p.name] = p.default
      }
      previewForm.setFieldsValue({ params: defaults })
      setPreviewResult(undefined)
    }
  }, [previewing, previewForm])

  const invalidate = () => {
    void queryClient.invalidateQueries({ queryKey: ['build-templates'] })
    void queryClient.invalidateQueries({ queryKey: ['build-template-options'] })
    void queryClient.invalidateQueries({ queryKey: ['build-template-versions'] })
  }

  const saveMutation = useMutation({
    mutationKey: ['settings-save'],
    mutationFn: async (values: TemplateFormValues) => {
      const payload = {
        name: values.name.trim(),
        category: values.category?.trim() || undefined,
        remarks: values.remarks?.trim() || undefined,
        content: values.content,
        params_schema: (values.params_schema ?? []).filter((p) => p.name?.trim()),
      }
      if (editing) return updateBuildTemplate(editing.id, payload)
      return createBuildTemplate(payload)
    },
    onSuccess: () => {
      message.success(editing ? '模板已更新（内容变更自动升版本）' : '模板已创建')
      setModalOpen(false)
      setEditing(null)
      invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: string) => deleteBuildTemplate(id),
    onSuccess: () => {
      message.success('模板已删除')
      invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const previewMutation = useMutation({
    mutationFn: (values: PreviewFormValues) =>
      previewBuildTemplate(previewing!.id, values.params ?? {}),
    onSuccess: (result) => setPreviewResult(result),
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const columns: ColumnsType<BuildTemplate> = [
    {
      title: '名称',
      dataIndex: 'name',
      width: 236,
      render: (v: string, record) => (
        <div style={{ minWidth: 0 }}>
          <Space size={6} wrap={false} style={{ maxWidth: '100%' }}>
            <Typography.Text
              strong
              ellipsis={{ tooltip: true }}
              style={{ maxWidth: record.is_builtin ? 176 : 220 }}
            >
              {v}
            </Typography.Text>
            {record.is_builtin ? (
              <Tag color="blue" style={{ margin: 0, flexShrink: 0 }}>
                内置
              </Tag>
            ) : null}
          </Space>
          {record.category && record.category !== record.name ? (
            <div style={{ fontSize: 12, color: 'var(--ud-text-secondary)', marginTop: 2 }}>
              {record.category}
            </div>
          ) : null}
        </div>
      ),
    },
    {
      title: '版本',
      dataIndex: 'version',
      width: 64,
      render: (v: number) => `v${v}`,
    },
    {
      title: '参数',
      key: 'params',
      width: 72,
      render: (_, record) => `${record.params_schema?.length ?? 0} 个`,
    },
    {
      title: '备注',
      dataIndex: 'remarks',
      ellipsis: { showTitle: false },
      render: (v: string | undefined) =>
        v ? (
          <Typography.Text ellipsis={{ tooltip: true }} style={{ display: 'block' }}>
            {v}
          </Typography.Text>
        ) : (
          <Typography.Text type="secondary">-</Typography.Text>
        ),
    },
    {
      title: '更新时间',
      dataIndex: 'updated_at',
      width: 148,
      responsive: ['xxl'],
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm'),
    },
    {
      title: '操作',
      key: 'actions',
      width: 152,
      fixed: 'right',
      render: (_, record) => (
        <Space size={4}>
          <Button
            size="small"
            onClick={() => {
              setEditing(record)
              setModalOpen(true)
            }}
          >
            编辑
          </Button>
          <Tooltip title="预览">
            <Button
              size="small"
              icon={<EyeOutlined />}
              aria-label="预览"
              onClick={() => setPreviewing(record)}
            />
          </Tooltip>
          <Tooltip title="版本历史">
            <Button
              size="small"
              icon={<HistoryOutlined />}
              aria-label="版本"
              onClick={() => setHistoryTemplate(record)}
            />
          </Tooltip>
          {record.is_builtin ? (
            <Tooltip title="内置模板不可删除">
              <span style={{ display: 'inline-block' }}>
                <Button size="small" danger icon={<DeleteOutlined />} aria-label="删除" disabled />
              </span>
            </Tooltip>
          ) : (
            <Popconfirm
              title="确认删除该模板？"
              description="被应用绑定的模板无法删除"
              onConfirm={() => deleteMutation.mutate(record.id)}
              okText="删除"
              cancelText="取消"
            >
              <Tooltip title="删除">
                <Button
                  size="small"
                  danger
                  icon={<DeleteOutlined />}
                  aria-label="删除"
                  loading={deleteMutation.isPending}
                />
              </Tooltip>
            </Popconfirm>
          )}
        </Space>
      ),
    },
  ]

  return (
    <SettingsSection
      icon={<FileTextOutlined />}
      title="构建模板"
      description="托管 Dockerfile 模板，通过 build-arg 注入参数；修改自动升版本，存量应用固定所选版本不受影响。"
      extra={
        <Space>
          <Button
            icon={<ReloadOutlined />}
            aria-label="刷新构建模板"
            onClick={() => void listQuery.refetch()}
            loading={listQuery.isFetching}
          />
          <Button
            type="primary"
            icon={<PlusOutlined />}
            onClick={() => {
              setEditing(null)
              setModalOpen(true)
            }}
          >
            新增模板
          </Button>
        </Space>
      }
    >
      <QueryState
        isError={listQuery.isError && !listQuery.data}
        error={listQuery.error}
        errorTitle="构建模板加载失败"
        onRetry={() => void listQuery.refetch()}
        retrying={listQuery.isFetching}
      >
        <Table<BuildTemplate>
          rowKey="id"
          size="middle"
          tableLayout="fixed"
          scroll={{ x: 760 }}
          columns={columns}
          dataSource={listQuery.data ?? []}
          loading={listQuery.isLoading}
          pagination={false}
          locale={{ emptyText: <EmptyState description="还没有构建模板" /> }}
        />
      </QueryState>

      <Modal
        title={editing ? `编辑模板（当前 v${editing.version}）` : '新增构建模板'}
        open={modalOpen}
        onCancel={() => {
          setModalOpen(false)
          setEditing(null)
        }}
        onOk={async () => {
          try {
            const values = await form.validateFields()
            saveMutation.mutate(values)
          } catch (error) {
            if (error && typeof error === 'object' && 'errorFields' in error) return
          }
        }}
        confirmLoading={saveMutation.isPending}
        okText={editing ? '保存' : '创建'}
        cancelText="取消"
        destroyOnHidden
        width={760}
        styles={{ body: { maxHeight: '65vh', overflowY: 'auto' } }}
      >
        <Form form={form} layout="vertical" autoComplete="off">
          <Space size={16} style={{ display: 'flex' }}>
            <Form.Item
              name="name"
              label="名称"
              rules={[{ required: true, message: '名称不能为空' }]}
              style={{ flex: 1 }}
            >
              <Input placeholder="java-springboot" />
            </Form.Item>
            <Form.Item name="category" label="形态" style={{ flex: 1 }}>
              <Input placeholder="java-springboot / node-frontend" />
            </Form.Item>
          </Space>
          <Form.Item name="remarks" label="备注（可选）">
            <Input placeholder="用途说明" />
          </Form.Item>
          <Form.Item
            name="content"
            label="模板正文（Dockerfile）"
            rules={[
              { required: true, whitespace: true, message: '模板正文不能为空' },
              {
                validator: (_, value: string) =>
                  value && !value.includes('FROM')
                    ? Promise.reject(new Error('模板正文缺少 FROM 指令'))
                    : Promise.resolve(),
              },
            ]}
            extra="基础镜像用 ARG BUILD_BASE_IMAGE / RUNTIME_BASE_IMAGE 接收流水线注入；参数须先 ARG 声明再经 build-arg 覆盖"
          >
            <Input.TextArea rows={12} style={{ fontFamily: fontMono, fontSize: 12 }} />
          </Form.Item>
          <Typography.Text strong>参数定义（build-arg 注入）</Typography.Text>
          <Form.List name="params_schema">
            {(fields, { add, remove }) => (
              <>
                {fields.map((field) => (
                  <Space key={field.key} align="baseline" style={{ display: 'flex', marginTop: 8 }}>
                    <Form.Item
                      name={[field.name, 'name']}
                      rules={[
                        { required: true, message: '参数名必填' },
                        { pattern: /^[A-Z][A-Z0-9_]*$/, message: '大写字母开头的 [A-Z0-9_]' },
                      ]}
                      style={{ marginBottom: 0 }}
                    >
                      <Input placeholder="SERVER_PORT" style={{ width: 150 }} />
                    </Form.Item>
                    <Form.Item name={[field.name, 'description']} style={{ marginBottom: 0 }}>
                      <Input placeholder="说明" style={{ width: 220 }} />
                    </Form.Item>
                    <Form.Item name={[field.name, 'default']} style={{ marginBottom: 0 }}>
                      <Input placeholder="默认值" style={{ width: 120 }} />
                    </Form.Item>
                    <Form.Item
                      name={[field.name, 'required']}
                      valuePropName="checked"
                      style={{ marginBottom: 0 }}
                    >
                      <Checkbox>必填</Checkbox>
                    </Form.Item>
                    <Button size="small" danger onClick={() => remove(field.name)}>
                      移除
                    </Button>
                  </Space>
                ))}
                <Button size="small" onClick={() => add()} style={{ marginTop: 8 }}>
                  添加参数
                </Button>
              </>
            )}
          </Form.List>
        </Form>
      </Modal>

      <Modal
        title={historyTemplate ? `版本历史：${historyTemplate.name}` : '版本历史'}
        open={!!historyTemplate}
        onCancel={() => setHistoryTemplate(null)}
        footer={null}
        width={760}
      >
        {versionsQuery.isLoading ? (
          <Skeleton active paragraph={{ rows: 4 }} />
        ) : versionsQuery.isError ? (
          <Alert type="error" showIcon message={extractErrorMessage(versionsQuery.error)} />
        ) : (
          <Table<BuildTemplateVersion>
            rowKey="id"
            size="small"
            pagination={false}
            dataSource={versionsQuery.data ?? []}
            columns={[
              {
                title: '版本',
                dataIndex: 'version',
                width: 110,
                render: (v: number) => (
                  <Space>
                    <span>v{v}</span>
                    {v === historyTemplate?.version ? <Tag color="green">当前</Tag> : null}
                  </Space>
                ),
              },
              {
                title: '参数',
                key: 'params',
                width: 80,
                render: (_, record) => `${record.params_schema?.length ?? 0} 个`,
              },
              {
                title: '备注',
                dataIndex: 'remarks',
                ellipsis: true,
                render: (v: string | undefined) => v || '-',
              },
              {
                title: '创建时间',
                dataIndex: 'created_at',
                width: 170,
                render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm:ss'),
              },
            ]}
            expandable={{
              expandedRowRender: (record) => (
                <div>
                  {record.params_schema?.length ? (
                    <div style={{ marginBottom: 8 }}>
                      {record.params_schema.map((p) => (
                        <Tag key={p.name}>{p.required ? `${p.name}*` : p.name}</Tag>
                      ))}
                    </div>
                  ) : null}
                  <pre
                    style={{
                      margin: 0,
                      whiteSpace: 'pre-wrap',
                      fontFamily: fontMono,
                      fontSize: 12,
                    }}
                  >
                    {record.content}
                  </pre>
                </div>
              ),
            }}
          />
        )}
      </Modal>

      <Modal
        title={previewing ? `预览模板：${previewing.name}（v${previewing.version}）` : '预览模板'}
        open={!!previewing}
        onCancel={() => setPreviewing(null)}
        onOk={async () => {
          try {
            const values = await previewForm.validateFields()
            previewMutation.mutate(values)
          } catch (error) {
            if (error && typeof error === 'object' && 'errorFields' in error) return
          }
        }}
        confirmLoading={previewMutation.isPending}
        okText="试渲染"
        cancelText="关闭"
        width={720}
        destroyOnHidden
        styles={{ body: { maxHeight: '65vh', overflowY: 'auto' } }}
      >
        <Form form={previewForm} layout="vertical">
          {(previewing?.params_schema ?? []).map((p) => (
            <Form.Item
              key={p.name}
              name={['params', p.name]}
              label={p.name}
              extra={p.description}
              rules={p.required ? [{ required: true, message: `请填写参数 ${p.name}` }] : undefined}
            >
              <Input placeholder={p.default || (p.required ? '必填' : '可选')} />
            </Form.Item>
          ))}
        </Form>
        {previewResult ? (
          <>
            <Typography.Text strong>将注入的 build-arg</Typography.Text>
            <pre
              style={{
                background: 'var(--ud-bg-subtle)',
                padding: 12,
                borderRadius: 8,
                fontFamily: fontMono,
                fontSize: 12,
              }}
            >
              {Object.entries(previewResult.build_args)
                .map(([k, v]) => `${k}=${v}`)
                .join('\n') || '（无参数）'}
            </pre>
            <Typography.Text strong>模板正文</Typography.Text>
            <pre
              style={{
                background: 'var(--ud-bg-subtle)',
                padding: 12,
                borderRadius: 8,
                fontFamily: fontMono,
                fontSize: 12,
                whiteSpace: 'pre-wrap',
              }}
            >
              {previewResult.content}
            </pre>
          </>
        ) : null}
      </Modal>
    </SettingsSection>
  )
}
