import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Alert,
  Button,
  Empty,
  Form,
  Input,
  Modal,
  Popconfirm,
  Select,
  Space,
  Table,
  Tag,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { CopyOutlined, DeleteOutlined, KeyOutlined, PlusOutlined } from '@ant-design/icons'
import dayjs from 'dayjs'
import { createToken, deleteToken, listTokens } from '../api/tokens'
import type { ApiToken, TokenScope } from '../api/tokens'
import { extractErrorMessage } from '../api/client'

const scopeOptions = [
  { value: 'read', label: 'read（全部查询接口）' },
  { value: 'deploy', label: 'deploy（部署/回滚/审批）' },
]

const scopeColors: Record<TokenScope, string> = { read: 'geekblue', deploy: 'volcano' }

const formatTime = (value?: string | null) =>
  value ? dayjs(value).format('YYYY-MM-DD HH:mm') : '-'

interface CreateTokenForm {
  name: string
  scopes: TokenScope[]
}

/**
 * 个人 API Token 卡片（R21）：列表 / 创建（明文仅展示一次）/ 删除（删除即吊销）
 */
export default function ApiTokenCard() {
  const queryClient = useQueryClient()
  const [form] = Form.useForm<CreateTokenForm>()
  const [createOpen, setCreateOpen] = useState(false)
  // 当前一次性展示的明文 token；关闭弹窗即丢弃，组件内不再持有
  const [revealedSecret, setRevealedSecret] = useState<string | null>(null)

  const { data: tokens, isLoading } = useQuery({ queryKey: ['tokens'], queryFn: listTokens })

  const invalidate = () => queryClient.invalidateQueries({ queryKey: ['tokens'] })

  const createMutation = useMutation({
    mutationFn: createToken,
    onSuccess: (created) => {
      message.success('Token 创建成功')
      setCreateOpen(false)
      form.resetFields()
      setRevealedSecret(created.secret)
      void invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const deleteMutation = useMutation({
    mutationFn: deleteToken,
    onSuccess: async () => {
      message.success('Token 已删除（即吊销）')
      await invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const handleCreate = () => {
    void form
      .validateFields()
      .then((values) =>
        createMutation.mutate({ name: values.name.trim(), scopes: values.scopes }),
      )
      .catch(() => undefined)
  }

  const copySecret = async () => {
    if (!revealedSecret) return
    try {
      await navigator.clipboard.writeText(revealedSecret)
      message.success('已复制到剪贴板')
    } catch {
      message.error('复制失败，请手动全选复制')
    }
  }

  const columns: ColumnsType<ApiToken> = [
    { title: '名称', dataIndex: 'name', ellipsis: true },
    {
      title: '前缀',
      dataIndex: 'prefix',
      width: 150,
      render: (prefix: string) => (
        <Typography.Text code copyable={false}>
          {prefix}…
        </Typography.Text>
      ),
    },
    {
      title: 'Scope',
      dataIndex: 'scopes',
      width: 150,
      render: (scopes: TokenScope[]) => (
        <Space size={4} wrap>
          {(scopes ?? []).map((s) => (
            <Tag key={s} color={scopeColors[s]}>
              {s}
            </Tag>
          ))}
        </Space>
      ),
    },
    {
      title: '最近使用',
      dataIndex: 'last_used_at',
      width: 150,
      responsive: ['md'],
      render: formatTime,
    },
    {
      title: '过期时间',
      dataIndex: 'expires_at',
      width: 150,
      responsive: ['md'],
      render: formatTime,
    },
    {
      title: '创建时间',
      dataIndex: 'created_at',
      width: 150,
      responsive: ['lg'],
      render: formatTime,
    },
    {
      title: '操作',
      key: 'actions',
      width: 90,
      render: (_, record) => (
        <Popconfirm
          title="确认删除该 Token？"
          description="删除即吊销，使用该 Token 的调用将返回 401"
          okText="删除"
          okButtonProps={{ danger: true }}
          onConfirm={() => deleteMutation.mutate(record.id)}
        >
          <Button danger size="small" icon={<DeleteOutlined />}>
            删除
          </Button>
        </Popconfirm>
      ),
    },
  ]

  const hasTokens = (tokens?.length ?? 0) > 0
  const tableColumns: ColumnsType<ApiToken> = hasTokens
    ? columns
    : columns.map((col) => {
        const next = { ...col }
        delete next.width
        return next
      })

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
      <div
        style={{
          display: 'flex',
          alignItems: 'flex-start',
          justifyContent: 'space-between',
          gap: 16,
          flexWrap: 'wrap',
          padding: '12px 14px',
          borderRadius: 12,
          background: 'var(--ud-bg-faint)',
          border: '1px solid var(--ud-border-soft)',
        }}
      >
        <div style={{ minWidth: 0, flex: 1 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 13.5, fontWeight: 600, color: 'var(--ud-text-primary)', marginBottom: 4 }}>
            <KeyOutlined style={{ color: 'var(--ud-primary-text)' }} />
            <span>API 访问令牌</span>
          </div>
          <Typography.Paragraph type="secondary" style={{ fontSize: 12, marginBottom: 0 }}>
            用 <Typography.Text code>Authorization: Bearer unid_...</Typography.Text> 调用平台 API。
            明文仅在创建时展示一次，平台只保存哈希；删除即吊销。
          </Typography.Paragraph>
        </div>
        <Button
          type="primary"
          icon={<PlusOutlined />}
          onClick={() => setCreateOpen(true)}
        >
          新建 Token
        </Button>
      </div>

      <Table
        rowKey="id"
        size="small"
        tableLayout={hasTokens ? undefined : 'fixed'}
        scroll={hasTokens ? { x: 'max-content' } : undefined}
        columns={tableColumns}
        dataSource={tokens ?? []}
        loading={isLoading}
        pagination={false}
        locale={{ emptyText: <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="暂无 Token" /> }}
      />

      <Modal
        title="新建 API Token"
        open={createOpen}
        onOk={handleCreate}
        onCancel={() => {
          form.resetFields()
          setCreateOpen(false)
        }}
        confirmLoading={createMutation.isPending}
        destroyOnHidden
        okText="创建"
        cancelText="取消"
      >
        <Form form={form} layout="vertical" autoComplete="off">
          <Form.Item
            name="name"
            label="名称"
            rules={[
              { required: true, message: '请输入 Token 名称' },
              { max: 100, message: '名称不能超过 100 字符' },
            ]}
          >
            <Input placeholder="例如：CI 流水线" />
          </Form.Item>
          <Form.Item
            name="scopes"
            label="Scope"
            rules={[{ required: true, message: '至少选择一个 scope' }]}
          >
            <Select mode="multiple" placeholder="选择权限范围" options={scopeOptions} />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title="Token 创建成功"
        open={revealedSecret !== null}
        maskClosable={false}
        closable={false}
        keyboard={false}
        onCancel={() => setRevealedSecret(null)}
        footer={
          <Button type="primary" onClick={() => setRevealedSecret(null)}>
            我已保存，关闭
          </Button>
        }
        width="min(560px, 92vw)"
      >
        <Alert
          type="warning"
          showIcon
          message="请立即保存，该明文仅显示这一次"
          description="平台只保存哈希，关闭后无法再次查看；遗失请删除后重新创建。"
          style={{ marginBottom: 16 }}
        />
        <Space.Compact style={{ width: '100%' }}>
          <Input readOnly value={revealedSecret ?? ''} />
          <Button icon={<CopyOutlined />} onClick={copySecret}>
            复制
          </Button>
        </Space.Compact>
      </Modal>
    </div>
  )
}
