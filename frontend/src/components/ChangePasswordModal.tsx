import { useState } from 'react'
import { Form, Input, Modal, Typography, message } from 'antd'
import { LockOutlined } from '@ant-design/icons'
import { changePassword } from '../api/auth'
import { extractErrorMessage } from '../api/client'

interface ChangePasswordModalProps {
  open: boolean
  onClose: () => void
  onSuccess: () => void
}

interface ChangePasswordForm {
  old_password: string
  new_password: string
  confirm: string
}

/**
 * 修改密码弹窗：成功后平台吊销全部旧会话，新凭证经 HttpOnly Cookie 下发（浏览器自动携带）
 */
export default function ChangePasswordModal({ open, onClose, onSuccess }: ChangePasswordModalProps) {
  const [form] = Form.useForm<ChangePasswordForm>()
  const [submitting, setSubmitting] = useState(false)

  const handleOk = async () => {
    const values = await form.validateFields()
    setSubmitting(true)
    try {
      await changePassword({
        old_password: values.old_password,
        new_password: values.new_password,
      })
      message.success('密码修改成功，已吊销全部旧会话')
      form.resetFields()
      onSuccess()
      onClose()
    } catch (err) {
      message.error(extractErrorMessage(err))
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <Modal
      title={
        <span>
          <LockOutlined /> 修改密码
        </span>
      }
      open={open}
      onOk={() => form.submit()}
      onCancel={() => {
        form.resetFields()
        onClose()
      }}
      confirmLoading={submitting}
      destroyOnHidden
      width="min(460px, 92vw)"
      okText="确认修改"
      cancelText="取消"
    >
      <Typography.Paragraph type="secondary" style={{ fontSize: 12 }}>
        8-64 位，须同时包含字母和数字。修改成功后其他已登录会话将被全部吊销。
      </Typography.Paragraph>
      <Form form={form} layout="vertical" onFinish={handleOk}>
        <Form.Item
          name="old_password"
          label="当前密码"
          rules={[{ required: true, message: '请输入当前密码' }]}
        >
          <Input.Password placeholder="当前密码" autoComplete="current-password" />
        </Form.Item>
        <Form.Item
          name="new_password"
          label="新密码"
          dependencies={['old_password']}
          rules={[
            { required: true, message: '请输入新密码' },
            { min: 8, max: 64, message: '长度须为 8-64 位' },
            {
              validator: (_, value: string) => {
                if (!value || (/[a-zA-Z]/.test(value) && /\d/.test(value))) {
                  return Promise.resolve()
                }
                return Promise.reject(new Error('须同时包含字母和数字'))
              },
            },
            ({ getFieldValue }) => ({
              validator(_, value: string) {
                if (!value || value !== getFieldValue('old_password')) {
                  return Promise.resolve()
                }
                return Promise.reject(new Error('新密码不能与当前密码相同'))
              },
            }),
          ]}
        >
          <Input.Password placeholder="新密码" autoComplete="new-password" />
        </Form.Item>
        <Form.Item
          name="confirm"
          label="确认新密码"
          dependencies={['new_password']}
          rules={[
            { required: true, message: '请再次输入新密码' },
            ({ getFieldValue }) => ({
              validator(_, value) {
                if (!value || value === getFieldValue('new_password')) {
                  return Promise.resolve()
                }
                return Promise.reject(new Error('两次输入的密码不一致'))
              },
            }),
          ]}
        >
          <Input.Password placeholder="再次输入新密码" autoComplete="new-password" />
        </Form.Item>
      </Form>
    </Modal>
  )
}
