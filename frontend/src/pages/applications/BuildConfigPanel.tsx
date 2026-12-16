import { useEffect, useState } from 'react'
import { Form, Button, Alert, Descriptions, Space, Tag, Typography, Skeleton, Modal } from 'antd'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { getApplicationBuildConfig, saveApplicationBuildConfig } from '../../api/applications'
import type { Application } from '../../types/application'
import { extractErrorMessage } from '../../api/client'
import { useAuthStore } from '../../stores/authStore'
import { hasPerm, PERM } from '../../auth/permissions'
import RegistryRepoFields from '../../components/registry/RegistryRepoFields'
import DockerfileSourceFields from '../../components/build/DockerfileSourceFields'

/** 环境区「构建配置」：镜像仓库 + Dockerfile 按环境独立读写（回退应用级初始值）；
 * Git 仓库应用级共享仅回显。 */
export default function BuildConfigPanel({
  app,
  environmentId,
  environmentName,
  onDirtyChange,
}: {
  app: Application
  environmentId?: string
  environmentName?: string
  /** 表单脏状态上抛：切换环境/tab 前确认，避免静默丢弃未保存配置 */
  onDirtyChange?: (dirty: boolean) => void
}) {
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const queryClient = useQueryClient()
  const permitted = hasPerm(user, permissions, PERM.ApplicationsEdit)
  const [form] = Form.useForm()
  const [editing, setEditing] = useState(false)
  const [dirty, setDirty] = useState(false)
  useEffect(() => {
    onDirtyChange?.(dirty)
  }, [dirty, onDirtyChange])
  // 面板卸载（切环境/tab）时清除父级脏标记，避免残留误提示
  useEffect(() => () => onDirtyChange?.(false), [onDirtyChange])
  const query = useQuery({
    queryKey: ['application-build-config', user?.id, app.id, environmentId ?? ''],
    queryFn: () => getApplicationBuildConfig(app.id, environmentId!),
    enabled: !!environmentId,
    refetchOnWindowFocus: false,
  })
  const cfg = query.data
  useEffect(() => {
    if (cfg) {
      form.setFieldsValue({
        registry_type: cfg.registry_type || undefined,
        registry_credential_id: cfg.registry_credential_id || undefined,
        registry_project: cfg.registry_project || undefined,
        registry_url: cfg.registry_url || undefined,
        dockerfile_source: cfg.dockerfile_source || 'repo',
        dockerfile_path: cfg.dockerfile_path,
        build_template_id: cfg.build_template_id || undefined,
        build_template_version: cfg.build_template_version || undefined,
        build_template_params: cfg.build_template_params || {},
        dockerfile_inline: cfg.dockerfile_inline,
        inline_params: cfg.inline_params || {},
      })
      setDirty(false)
    }
  }, [cfg, form])
  const mutation = useMutation({
    mutationFn: async () => {
      const values = await form.validateFields()
      return saveApplicationBuildConfig(app.id, environmentId!, {
        registry_type: values.registry_type ?? '',
        registry_url: values.registry_url,
        registry_project: values.registry_project,
        registry_credential_id: values.registry_credential_id,
        dockerfile_source: values.dockerfile_source ?? 'repo',
        dockerfile_path: values.dockerfile_path,
        build_template_id: values.build_template_id,
        build_template_version:
          (values.dockerfile_source ?? 'repo') === 'template'
            ? values.build_template_version || undefined
            : undefined,
        build_template_params: values.build_template_params,
        dockerfile_inline: values.dockerfile_inline,
        inline_params: values.inline_params,
      })
    },
    onSuccess: (saved) => {
      setEditing(false)
      setDirty(false)
      queryClient.setQueryData(
        ['application-build-config', user?.id, app.id, environmentId ?? ''],
        saved,
      )
    },
  })
  if (!environmentId) {
    return (
      <Alert
        type="info"
        showIcon
        message="暂无环境上下文"
        description="应用尚未绑定任何环境；首次部署后即可在此配置该环境的镜像仓库与 Dockerfile。"
      />
    )
  }
  if (query.isLoading) return <Skeleton active paragraph={{ rows: 4 }} title={false} />
  if (!cfg)
    return (
      <Alert
        type="error"
        message="读取构建配置失败"
        description={extractErrorMessage(query.error)}
        action={<Button onClick={() => void query.refetch()}>重试</Button>}
      />
    )
  // harbor/swr 保存时 registry_url 已含项目段（后端派生），仅 dockerhub 是根地址 + 命名空间
  const registryAddress = (() => {
    const url = (cfg.registry_url || '').replace(/\/+$/, '')
    const project = cfg.registry_project || ''
    if (!url) return project
    if (!project || url.endsWith(`/${project}`)) return url
    return `${url}/${project}`
  })()
  const registryTypeText =
    cfg.registry_type === 'harbor'
      ? 'Harbor'
      : cfg.registry_type === 'dockerhub'
        ? 'Docker Hub'
        : cfg.registry_type === 'huaweicloud_swr'
          ? '华为云 SWR'
          : '-'
  const dockerfileText =
    cfg.dockerfile_source === 'repo'
      ? cfg.dockerfile_path || '/Dockerfile'
      : cfg.dockerfile_source === 'template'
        ? cfg.build_template_version
          ? `平台构建模板（v${cfg.build_template_version}）`
          : '平台构建模板'
        : '自定义内容（存平台）'
  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Alert
        type="info"
        showIcon
        message={`本环境构建配置${environmentName ? `（环境：${environmentName}）` : ''}`}
        description={
          cfg.inherited
            ? '该环境尚未单独配置，当前展示创建应用时填写的初始值；保存后即与本环境绑定，不影响其他环境。'
            : '本环境已独立配置：镜像仓库与 Dockerfile 仅对本环境生效，可与其他环境不同。'
        }
      />
      {!editing ? (
        <>
          <Descriptions bordered size="small" column={2}>
            <Descriptions.Item label="Git 仓库" span={2}>
              <Typography.Text copyable>{cfg.git_repo || '-'}</Typography.Text>
              <Typography.Text type="secondary" style={{ marginLeft: 8, fontSize: 12 }}>
                （应用级共享，各环境构建同一源码）
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label="镜像仓库">{registryAddress || '-'}</Descriptions.Item>
            <Descriptions.Item label="镜像仓库类型">{registryTypeText}</Descriptions.Item>
            <Descriptions.Item label="Dockerfile">{dockerfileText}</Descriptions.Item>
            <Descriptions.Item label="配置归属">
              {cfg.inherited ? <Tag>应用级初始值</Tag> : <Tag color="blue">本环境独立配置</Tag>}
            </Descriptions.Item>
          </Descriptions>
          <Space wrap>
            <Button
              type="primary"
              disabled={!permitted}
              onClick={() => {
                mutation.reset()
                setEditing(true)
                setDirty(false)
              }}
            >
              编辑本环境构建配置
            </Button>
          </Space>
          {!permitted ? (
            <Typography.Text type="secondary">仅具备应用编辑权限的成员可修改。</Typography.Text>
          ) : null}
        </>
      ) : (
        <Form form={form} layout="vertical" disabled={mutation.isPending} onValuesChange={() => setDirty(true)}>
          <RegistryRepoFields form={form} />
          <DockerfileSourceFields form={form} />
          <Space wrap>
            <Button
              type="primary"
              loading={mutation.isPending}
              onClick={() => {
                Modal.confirm({
                  title: `保存${environmentName ? ` ${environmentName} ` : '本环境'}构建配置？`,
                  content:
                    '保存后该环境的镜像仓库与 Dockerfile 即与本环境绑定，后续构建按此执行，不影响其他环境。',
                  onOk: () => mutation.mutate(),
                })
              }}
            >
              保存
            </Button>
            <Button
              disabled={mutation.isPending}
              onClick={() => {
                if (form.isFieldsTouched()) {
                  Modal.confirm({
                    title: '放弃未保存的修改？',
                    onOk: () => {
                      setEditing(false)
                      setDirty(false)
                      if (cfg) form.resetFields()
                    },
                  })
                } else setEditing(false)
              }}
            >
              取消编辑
            </Button>
          </Space>
          {mutation.isError ? (
            <Alert type="error" showIcon message={extractErrorMessage(mutation.error)} />
          ) : null}
        </Form>
      )}
    </Space>
  )
}
