import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { BlockOutlined, PlusOutlined, ReloadOutlined } from '@ant-design/icons'
import {
  Button,
  Form,
  Input,
  Modal,
  Popconfirm,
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
  createBaseImage,
  deleteBaseImage,
  listBaseImages,
  updateBaseImage,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import { invalidateBaseImages } from '../../api/queryKeys'
import EmptyState from '../../components/EmptyState'
import QueryState from '../../components/ui/QueryState'
import type { BaseImage } from '../../types/setting'
import SettingsSection from './SettingsSection'

interface BaseImageFormValues {
  name: string
  image_ref: string
  remarks?: string
}

export default function BaseImageSettingsPage() {
  const queryClient = useQueryClient()
  const [modalOpen, setModalOpen] = useState(false)
  const [editing, setEditing] = useState<BaseImage | null>(null)
  const [form] = Form.useForm<BaseImageFormValues>()

  const listQuery = useQuery({
    queryKey: ['base-images'],
    queryFn: listBaseImages,
  })

  useEffect(() => {
    if (editing) {
      form.setFieldsValue({
        name: editing.name,
        image_ref: editing.image_ref,
        remarks: editing.remarks,
      })
    } else {
      form.resetFields()
    }
  }, [editing, form, modalOpen])

  const invalidate = () => invalidateBaseImages(queryClient)

  const saveMutation = useMutation({
    mutationKey: ['settings-save'],
    mutationFn: async (values: BaseImageFormValues) => {
      const payload = {
        name: values.name.trim(),
        image_ref: values.image_ref.trim(),
        remarks: values.remarks?.trim() || undefined,
      }
      if (editing) {
        return updateBaseImage(editing.id, payload)
      }
      return createBaseImage(payload)
    },
    onSuccess: () => {
      message.success(editing ? '基础镜像已更新' : '基础镜像已创建')
      setModalOpen(false)
      setEditing(null)
      void invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: string) => deleteBaseImage(id),
    onSuccess: () => {
      message.success('基础镜像已删除')
      void invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const columns: ColumnsType<BaseImage> = [
    {
      title: '名称',
      dataIndex: 'name',
      width: 180,
      render: (name: string, record) => (
        <div style={{ minWidth: 0 }}>
          <Typography.Text strong style={{ display: 'block', wordBreak: 'break-word' }}>
            {name}
          </Typography.Text>
          {record.remarks && (
            <Tooltip title={record.remarks}>
              <Typography.Text
                type="secondary"
                ellipsis
                style={{ display: 'block', fontSize: 12, marginTop: 2, maxWidth: '100%' }}
              >
                {record.remarks}
              </Typography.Text>
            </Tooltip>
          )}
        </div>
      ),
    },
    {
      title: '镜像地址',
      dataIndex: 'image_ref',
      render: (v: string) => (
        <Typography.Text
          code
          copyable
          style={{ wordBreak: 'break-all', whiteSpace: 'normal', fontSize: 12.5, lineHeight: 1.5 }}
        >
          {v}
        </Typography.Text>
      ),
    },
    {
      title: '状态',
      key: 'status',
      width: 72,
      render: () => <Tag color="green">可用</Tag>,
    },
    {
      title: '更新时间',
      dataIndex: 'updated_at',
      width: 160,
      responsive: ['xxl'],
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm:ss'),
    },
    {
      title: '操作',
      key: 'actions',
      width: 124,
      fixed: 'right',
      render: (_, record) => (
        <Space size={6}>
          <Button
            size="small"
            onClick={() => {
              setEditing(record)
              setModalOpen(true)
            }}
          >
            编辑
          </Button>
          <Popconfirm
            title="确认删除该基础镜像？"
            description="镜像地址已被流水线配置引用时无法删除"
            onConfirm={() => deleteMutation.mutate(record.id)}
            okText="删除"
            cancelText="取消"
          >
            <Button size="small" danger loading={deleteMutation.isPending}>
              删除
            </Button>
          </Popconfirm>
        </Space>
      ),
    },
  ]

  return (
    <SettingsSection
      icon={<BlockOutlined />}
      title="基础镜像"
      description="管理 DAG 构建（buildkit）使用的基础镜像库（如 JDK 21、JDK 17、Node 20 等），编排时下拉选择；镜像地址以快照写入流水线，后续修改此处不影响已配置的应用。"
      extra={
        <Space>
          <Button
            icon={<ReloadOutlined />}
            aria-label="刷新基础镜像"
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
            新增镜像
          </Button>
        </Space>
      }
    >
      <QueryState
        isError={listQuery.isError && !listQuery.data}
        error={listQuery.error}
        errorTitle="基础镜像加载失败"
        onRetry={() => void listQuery.refetch()}
        retrying={listQuery.isFetching}
      >
        <Table<BaseImage>
          rowKey="id"
          size="middle"
          scroll={{ x: 'max-content' }}
          columns={columns}
          dataSource={listQuery.data ?? []}
          loading={listQuery.isLoading}
          pagination={false}
          locale={{ emptyText: <EmptyState description="还没有基础镜像" /> }}
        />
      </QueryState>

      <Modal
        title={editing ? '编辑基础镜像' : '新增基础镜像'}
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
        width={560}
      >
        <Form form={form} layout="vertical" autoComplete="off">
          <Form.Item
            name="name"
            label="名称"
            rules={[{ required: true, message: '名称不能为空' }]}
            extra="用于下拉展示，建议按用途命名，如 jdk21-native、jdk17-prod"
          >
            <Input placeholder="jdk21-native" />
          </Form.Item>
          <Form.Item
            name="image_ref"
            label="镜像地址"
            rules={[
              { required: true, message: '镜像地址不能为空' },
              {
                validator: (_, value: string) => {
                  if (!value) return Promise.resolve()
                  if (value !== value.trim() || /\s/.test(value) || /["']/.test(value)) {
                    return Promise.reject(new Error('镜像地址不允许空白或引号'))
                  }
                  return Promise.resolve()
                },
              },
            ]}
            extra="完整镜像引用，如 harbor.example.com/base/jdk:21；构建期作为 BUILD_BASE_IMAGE 传入"
          >
            <Input placeholder="harbor.example.com/base/jdk:21" />
          </Form.Item>
          <Form.Item name="remarks" label="备注（可选）">
            <Input placeholder="用途说明，如 JDK 21 原生构建基础镜像" />
          </Form.Item>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            需确保 Dockerfile 第一行为 FROM $&#123;BUILD_BASE_IMAGE&#125; 才会生效；修改镜像地址不会回溯更新已配置的应用
          </Typography.Text>
        </Form>
      </Modal>
    </SettingsSection>
  )
}
