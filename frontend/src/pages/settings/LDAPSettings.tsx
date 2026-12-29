import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ApiOutlined,
  ReloadOutlined,
  SyncOutlined,
  TeamOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons'
import {
  Button,
  Divider,
  Form,
  Input,
  InputNumber,
  Skeleton,
  Space,
  Switch,
  Table,
  Tag,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import {
  getLDAPConfig,
  listLDAPUsers,
  syncLDAPUsers,
  testLDAPConnection,
  updateLDAPConfig,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import QueryState from '../../components/ui/QueryState'
import type { LDAPConfig, LDAPUser } from '../../types/setting'
import SettingsSection from './SettingsSection'

interface FormValues {
  enabled: boolean
  host: string
  port: number
  use_tls: boolean
  base_dn: string
  bind_dn: string
  bind_password: string
  user_filter: string
  sync_filter: string
  username_attr: string
  email_attr: string
  sync_interval_hours: number
}

const userColumns: ColumnsType<LDAPUser> = [
  {
    title: '用户名',
    dataIndex: 'username',
    width: 180,
    render: (v: string) => <Typography.Text strong>{v}</Typography.Text>,
  },
  { title: '邮箱', dataIndex: 'email', ellipsis: true, render: (v: string) => v || '-' },
  {
    title: 'DN',
    dataIndex: 'dn',
    ellipsis: true,
    render: (v: string) => <Typography.Text code>{v}</Typography.Text>,
  },
  {
    title: '同步状态',
    dataIndex: 'provisioned',
    width: 120,
    render: (v: boolean) =>
      v ? <Tag color="success">已同步</Tag> : <Tag color="warning">未同步</Tag>,
  },
]

export default function LDAPSettingsPage() {
  const queryClient = useQueryClient()
  const [form] = Form.useForm<FormValues>()
  const [userSearchOpen, setUserSearchOpen] = useState(false)
  const enabled = Form.useWatch('enabled', form) ?? false

  const configQuery = useQuery({
    queryKey: ['ldap-config'],
    queryFn: getLDAPConfig,
  })

  useEffect(() => {
    if (configQuery.data) {
      form.setFieldsValue(configQuery.data)
    }
  }, [configQuery.data, form])

  const usersQuery = useQuery({
    queryKey: ['ldap-users'],
    queryFn: listLDAPUsers,
    enabled: userSearchOpen,
  })

  const saveMutation = useMutation({
    mutationKey: ['settings-save'],
    mutationFn: (values: LDAPConfig) => updateLDAPConfig(values),
    onSuccess: () => {
      message.success('LDAP 配置已保存')
      void queryClient.invalidateQueries({ queryKey: ['ldap-config'] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const testMutation = useMutation({
    mutationFn: testLDAPConnection,
    onSuccess: (data) => message.success(data.message || 'LDAP 连接成功'),
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const syncMutation = useMutation({
    mutationFn: syncLDAPUsers,
    onSuccess: (result) => {
      message.success(
        `同步完成：新建 ${result.created} 个账号，跳过 ${result.skipped} 个已存在用户`,
      )
      void usersQuery.refetch()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  return (
    <SettingsSection
      icon={<ApiOutlined />}
      title="LDAP 配置"
      badge={enabled ? <Tag color="success">已启用</Tag> : <Tag>未启用</Tag>}
      description="启用后用户可使用 LDAP 账号登录，首次登录自动创建平台账号（默认 developer 角色）；也可在下方手动同步全部 LDAP 用户。"
      extra={
        <Button
          icon={<ReloadOutlined />}
          aria-label="刷新 LDAP 配置"
          onClick={() => void configQuery.refetch()}
          loading={configQuery.isFetching}
        >
          刷新
        </Button>
      }
    >
      {configQuery.isError ? (
        <QueryState
          isError
          error={configQuery.error}
          errorTitle="LDAP 配置加载失败"
          onRetry={() => void configQuery.refetch()}
          retrying={configQuery.isFetching}
          compact
        />
      ) : null}

      <Form
        form={form}
        layout="vertical"
        initialValues={{
          enabled: false,
          port: 389,
          user_filter: '(uid=%s)',
          sync_interval_hours: 24,
        }}
        onFinish={(values) =>
          saveMutation.mutate({
            enabled: values.enabled,
            host: values.host,
            port: values.port,
            use_tls: values.use_tls,
            base_dn: values.base_dn,
            bind_dn: values.bind_dn,
            bind_password: values.bind_password ?? '',
            user_filter: values.user_filter,
            sync_filter: values.sync_filter ?? '(objectClass=person)',
            username_attr: values.username_attr ?? 'uid',
            email_attr: values.email_attr ?? 'mail',
            sync_interval_hours: values.sync_interval_hours,
          })
        }
      >
        {configQuery.isLoading ? (
          <Skeleton active paragraph={{ rows: 5 }} title={false} />
        ) : (
          <>
            <Form.Item name="enabled" label="启用 LDAP 登录" valuePropName="checked">
              <Switch checkedChildren="开" unCheckedChildren="关" />
            </Form.Item>

            <Space style={{ display: 'flex', flexWrap: 'wrap' }} align="baseline">
              <Form.Item
                name="host"
                label="服务器地址"
                rules={[{ required: enabled, message: '服务器地址不能为空' }]}
              >
                <Input placeholder="ldap.example.com" style={{ width: 280 }} />
              </Form.Item>
              <Form.Item name="port" label="端口">
                <InputNumber min={1} max={65535} style={{ width: 110 }} />
              </Form.Item>
              <Form.Item name="use_tls" label="使用 TLS" valuePropName="checked">
                <Switch />
              </Form.Item>
            </Space>

            <Form.Item
              name="base_dn"
              label="Base DN"
              rules={[{ required: enabled, message: 'Base DN 不能为空' }]}
            >
              <Input placeholder="dc=example,dc=com" />
            </Form.Item>
            <Form.Item name="bind_dn" label="Bind DN">
              <Input placeholder="cn=admin,dc=example,dc=com" />
            </Form.Item>
            <Form.Item name="bind_password" label="Bind 密码">
              <Input.Password placeholder="留空表示不修改" autoComplete="new-password" />
            </Form.Item>
            <Form.Item name="user_filter" label="用户搜索 Filter">
              <Input placeholder="(uid=%s)" />
            </Form.Item>
            <Form.Item name="sync_filter" label="同步搜索 Filter">
              <Input placeholder="(objectClass=person)" />
            </Form.Item>
            <Space style={{ display: 'flex', flexWrap: 'wrap' }} align="baseline">
              <Form.Item name="username_attr" label="用户名属性">
                <Input placeholder="uid" style={{ width: 200 }} />
              </Form.Item>
              <Form.Item name="email_attr" label="邮箱属性">
                <Input placeholder="mail" style={{ width: 200 }} />
              </Form.Item>
            </Space>
            <Form.Item
              name="sync_interval_hours"
              label="同步周期（小时）"
              tooltip="自动同步 LDAP 用户的周期，手动同步不受此限制"
            >
              <InputNumber min={1} max={168} style={{ width: 200 }} addonAfter="小时" />
            </Form.Item>

            <Space wrap>
              <Button
                type="primary"
                icon={<ThunderboltOutlined />}
                loading={saveMutation.isPending}
                onClick={() => form.submit()}
              >
                保存
              </Button>
              <Button
                icon={<ApiOutlined />}
                loading={testMutation.isPending}
                onClick={() => testMutation.mutate()}
              >
                测试连接
              </Button>
              <Button
                icon={<SyncOutlined />}
                loading={syncMutation.isPending}
                disabled={!enabled}
                onClick={() => syncMutation.mutate()}
              >
                立即同步用户
              </Button>
            </Space>
          </>
        )}
      </Form>

      {!configQuery.isLoading && (
        <div>
          <Divider orientation="left" plain>
            <Space>
              <TeamOutlined />
              LDAP 用户列表
            </Space>
          </Divider>
          <Space style={{ marginBottom: 12 }} wrap>
            <Button
              type={userSearchOpen ? 'default' : 'primary'}
              icon={<TeamOutlined />}
              disabled={!enabled}
              onClick={() => setUserSearchOpen((v) => !v)}
            >
              {userSearchOpen ? '收起' : '加载 LDAP 用户'}
            </Button>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              列出 LDAP 目录中的用户及平台同步状态
            </Typography.Text>
          </Space>
          {userSearchOpen && (
            <QueryState
              isError={usersQuery.isError && !usersQuery.data}
              error={usersQuery.error}
              errorTitle="LDAP 用户加载失败"
              onRetry={() => void usersQuery.refetch()}
              retrying={usersQuery.isFetching}
            >
              <Table<LDAPUser>
                rowKey="dn"
                size="middle"
                scroll={{ x: 'max-content' }}
                columns={userColumns}
                dataSource={usersQuery.data ?? []}
                loading={usersQuery.isFetching && !usersQuery.data}
                pagination={{
                  pageSize: 10,
                  hideOnSinglePage: true,
                  showTotal: (t) => `共 ${t} 个用户`,
                }}
              />
            </QueryState>
          )}
        </div>
      )}
    </SettingsSection>
  )
}
