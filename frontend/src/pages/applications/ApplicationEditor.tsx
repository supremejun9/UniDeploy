import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { EditOutlined, InfoCircleOutlined, SettingOutlined } from '@ant-design/icons'
import { Alert, Button, Form, Input, Modal, Select, Space, Typography, message } from 'antd'
import { updateApplication } from '../../api/applications'
import { listProjectGroups } from '../../api/projectGroups'
import { extractErrorMessage } from '../../api/client'
import { useAuthStore } from '../../stores/authStore'
import { hasPerm, PERM } from '../../auth/permissions'
import { ui } from '../../theme/tokens'
import type { Application, UpdateApplicationPayload } from '../../types/application'

interface EditValues {
  git_repo: string
  project_id?: string | null
}

function repositoryPayload(values: EditValues): UpdateApplicationPayload {
  return {
    git_repo: (values.git_repo ?? '').trim(),
    ...(values.project_id !== undefined ? { project_id: values.project_id || null } : {}),
  }
}

function formValidationError(error: unknown) {
  return !!error && typeof error === 'object' && 'errorFields' in error
}

function SectionTitle({ index, title }: { index: string; title: string }) {
  return (
    <div
      style={{
        borderBottom: '1px solid var(--ud-glass-border)',
        paddingBottom: 8,
        marginBottom: 20,
      }}
    >
      <Typography.Text
        style={{ color: ui.primaryText, fontWeight: 700, fontSize: 12, letterSpacing: 0 }}
      >
        {index}. {title}
      </Typography.Text>
    </div>
  )
}

const alertRadius = { borderRadius: 12 } as const

export default function ApplicationEditor({
  app,
  environmentName,
  onOpenDeploymentConfig,
  onOpenRuntimeConfig,
  hideTrigger = false,
  externalOpen,
  onExternalOpenChange,
}: {
  app: Application
  environmentId?: string
  environmentName?: string
  /** 跳转到「部署配置」Tab 以多文件 Kustomize YAML Diff 方式修改配置 */
  onOpenDeploymentConfig?: () => void
  /** 打开当前环境「运行配置」抽屉 */
  onOpenRuntimeConfig?: () => void
  /** 窄视口下隐藏独立按钮，改由页头「···」更多菜单唤起 */
  hideTrigger?: boolean
  externalOpen?: boolean
  onExternalOpenChange?: (open: boolean) => void
}) {
  const [internalOpen, setInternalOpen] = useState(false)
  const open = externalOpen ?? internalOpen
  const setOpen = (next: boolean) => {
    setInternalOpen(next)
    onExternalOpenChange?.(next)
  }
  const [form] = Form.useForm<EditValues>()
  const [originalRepository, setOriginalRepository] = useState<UpdateApplicationPayload>()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const queryClient = useQueryClient()
  const canEdit = hasPerm(user, permissions, PERM.ApplicationsEdit)

  const projectGroupsQuery = useQuery({
    queryKey: ['project-groups'],
    queryFn: listProjectGroups,
    enabled: open,
    staleTime: 60_000,
    retry: false,
  })

  const refreshApplication = () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: ['application', app.id] }),
      queryClient.invalidateQueries({ queryKey: ['applications'] }),
      queryClient.invalidateQueries({ queryKey: ['application-build-config'] }),
      queryClient.invalidateQueries({ queryKey: ['palette-applications'] }),
      queryClient.invalidateQueries({ queryKey: ['workspace-my-apps'] }),
    ])

  const mutation = useMutation({
    mutationFn: async () => {
      const values = await form.validateFields()
      const repository = repositoryPayload(values)
      const repositoryChanged = JSON.stringify(repository) !== JSON.stringify(originalRepository)
      if (repositoryChanged) {
        await updateApplication(app.id, repository)
        setOriginalRepository(repository)
      }
      return { changed: repositoryChanged }
    },
    onSuccess: async (result) => {
      if (result.changed) {
        message.success('应用全局信息已更新')
        await refreshApplication()
      } else {
        message.info('没有需要保存的修改')
      }
      setOpen(false)
    },
  })

  useEffect(() => {
    if (!open || !hideTrigger) return
    mutation.reset()
    form.resetFields()
    const initial: EditValues = {
      git_repo: app.git_repo,
      project_id: app.project_id ?? undefined,
    }
    form.setFieldsValue(initial)
    setOriginalRepository(repositoryPayload(initial))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, hideTrigger, app.id, app.git_repo, app.project_id])

  const prepareAndOpen = () => {
    mutation.reset()
    form.resetFields()
    const initial: EditValues = {
      git_repo: app.git_repo,
      project_id: app.project_id ?? undefined,
    }
    form.setFieldsValue(initial)
    setOriginalRepository(repositoryPayload(initial))
    setOpen(true)
  }

  return (
    <>
      {canEdit && !hideTrigger ? (
        <Button
          aria-label="编辑应用"
          icon={<EditOutlined />}
          onClick={prepareAndOpen}
        >
          编辑应用
        </Button>
      ) : null}
      <Modal
        title="编辑应用全局元数据"
        open={open}
        width={620}
        styles={{ body: { maxHeight: '65vh', overflowY: 'auto' } }}
        okText="保存"
        cancelText="取消"
        confirmLoading={mutation.isPending}
        okButtonProps={{
          'aria-label': '保存',
          disabled: !canEdit,
        }}
        cancelButtonProps={{ disabled: mutation.isPending }}
        closable={!mutation.isPending}
        maskClosable={false}
        onCancel={() => setOpen(false)}
        onOk={() => mutation.mutate()}
      >
        <Form form={form} layout="vertical" disabled={mutation.isPending}>
          <SectionTitle index="01" title="应用全局基础信息（跨环境共享）" />
          <Form.Item
            name="git_repo"
            label="源码 Git 仓库地址"
            rules={[
              {
                required: !app.takeover && !app.gitops && !(app.gitops_bindings?.length),
                whitespace: !app.takeover && !app.gitops && !(app.gitops_bindings?.length),
                message: 'Git 仓库地址不能为空',
              },
            ]}
            extra={
              app.takeover || app.gitops || (app.gitops_bindings?.length ?? 0) > 0
                ? '可留空（纯镜像应用）；留空后无法执行源码构建，仅支持按镜像 Tag 发布。'
                : undefined
            }
          >
            <Input placeholder="https://git.example.com/team/user-service.git" />
          </Form.Item>
          <Form.Item
            name="project_id"
            label="所属项目 / 业务组（可选）"
            extra="归属项目组后，组内成员将自动批量继承该应用的对应权限；留空表示未分组。"
          >
            <Select
              allowClear
              showSearch
              optionFilterProp="label"
              placeholder="选择所属项目组（可选）"
              loading={projectGroupsQuery.isLoading}
              options={(projectGroupsQuery.data ?? []).map((g) => ({
                value: g.id,
                label: g.code ? `${g.name}（${g.code}）` : g.name,
              }))}
            />
          </Form.Item>
          <div className="ud-editor-hint">
            <InfoCircleOutlined />
            <span>镜像仓库与 Dockerfile 按环境独立配置，请在应用详情页对应环境选项卡的「构建配置」中维护。</span>
          </div>
          {(onOpenRuntimeConfig || onOpenDeploymentConfig) && (
            <Alert
              type="info"
              showIcon
              style={{ ...alertRadius, marginTop: 14 }}
              message={`各环境运行配额与部署清单已独立拆分${environmentName ? `（当前环境：${environmentName}）` : ''}`}
              description="副本数、Request/Limit 配额、环境变量与探针请在环境「运行配置」抽屉管理（生产环境自动走配置变更审批）；完整原生 K8s YAML 请前往「配置与密钥 → 部署清单 (YAML)」页签。"
              action={
                <Space direction="vertical" size={6}>
                  {onOpenRuntimeConfig && (
                    <Button
                      size="small"
                      type="primary"
                      ghost
                      icon={<SettingOutlined />}
                      onClick={() => {
                        setOpen(false)
                        onOpenRuntimeConfig()
                      }}
                    >
                      打开运行配置
                    </Button>
                  )}
                  {onOpenDeploymentConfig && (
                    <Button
                      size="small"
                      onClick={() => {
                        setOpen(false)
                        onOpenDeploymentConfig()
                      }}
                    >
                      前往部署配置 YAML
                    </Button>
                  )}
                </Space>
              }
            />
          )}
          {mutation.isError && !formValidationError(mutation.error) ? (
            <Alert
              type="error"
              showIcon
              style={{ marginTop: 12 }}
              message={extractErrorMessage(mutation.error)}
            />
          ) : null}
        </Form>
      </Modal>
    </>
  )
}
