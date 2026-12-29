import { DownOutlined, PartitionOutlined } from '@ant-design/icons'
import { Alert, Button, Form, Input, Modal, Radio, Select, Space, Switch, Typography } from 'antd'
import type { FormInstance } from 'antd'
import type { Pipeline } from '../../types/pipeline'
import type { ParamPair } from './panelParamUtils'

export interface PipelineFormValues {
  provider: 'jenkins' | 'native' | 'dag'
  jenkins_job_name: string
  params: ParamPair[]
  variables: ParamPair[]
  native_dockerfile_path: string
  native_base_image: string
  native_build_credential_ids: string[]
  auto_trigger: boolean
  auto_trigger_tag?: boolean
  tag_filter?: string
  watch_paths?: string[]
}

const buildCredTypeLabels: Record<string, string> = {
  maven_settings: 'Maven',
  npmrc: 'NPM',
  git_token: 'Git Token',
}

interface PipelineConfigModalProps {
  open: boolean
  pipeline?: Pipeline
  canManage: boolean
  submitting: boolean
  /** Form 实例由 Panel 持有：打开前回显配置 */
  form: FormInstance<PipelineFormValues>
  baseImageOptions: { value: string; label: string }[]
  baseImageLoading: boolean
  baseImageError: boolean
  buildCredentialOptions: { id: string; name: string; type: string }[]
  buildCredentialLoading: boolean
  buildCredentialError: boolean
  onCancel: () => void
  onSubmit: (values: PipelineFormValues) => void
  onFinishFailed?: () => void
  /** 「进入编排画布」：先置位跳转标记再走保存提交，成功后由 Panel 跳画布 */
  onEnterCanvas: () => void
}

export default function PipelineConfigModal({
  open,
  pipeline,
  canManage,
  submitting,
  form,
  baseImageOptions,
  baseImageLoading,
  baseImageError,
  buildCredentialOptions,
  buildCredentialLoading,
  buildCredentialError,
  onCancel,
  onSubmit,
  onFinishFailed,
  onEnterCanvas,
}: PipelineConfigModalProps) {
  const watchedProvider = Form.useWatch('provider', form)
  const autoTrigger = Form.useWatch('auto_trigger', form)
  const autoTriggerTag = Form.useWatch('auto_trigger_tag', form)
  const isDag = watchedProvider === 'dag'

  return (
    <Modal
      title={pipeline ? '修改流水线配置' : '配置流水线'}
      open={open}
      onCancel={onCancel}
      footer={
        isDag ? (
          <Space>
            <Button onClick={onCancel} disabled={submitting}>
              取消
            </Button>
            <Button onClick={() => form.submit()} loading={submitting} disabled={!canManage}>
              仅保存配置
            </Button>
            <Button
              type="primary"
              icon={<PartitionOutlined />}
              loading={submitting}
              disabled={!canManage}
              onClick={onEnterCanvas}
            >
              保存并进入编排画布
            </Button>
          </Space>
        ) : (
          <Space>
            <Button onClick={onCancel} disabled={submitting}>
              取消
            </Button>
            <Button
              type="primary"
              loading={submitting}
              disabled={!canManage}
              onClick={() => form.submit()}
            >
              保存
            </Button>
          </Space>
        )
      }
      destroyOnHidden
      width={560}
    >
      <Form<PipelineFormValues>
        form={form}
        layout="vertical"
        initialValues={{ auto_trigger: false }}
        onFinish={onSubmit}
        onFinishFailed={({ errorFields }) => {
          onFinishFailed?.()
          if (errorFields[0]) form.scrollToField(errorFields[0].name)
        }}
      >
        <Form.Item name="provider" label="构建引擎">
          <Radio.Group
            disabled={!canManage}
            options={[
              { value: 'jenkins', label: 'Jenkins' },
              // 2026-12-14 隐藏「原生构建」新建/切换入口（无存量使用，UAT 10 条全 dag）；
              // 下方 native 条件块保留供历史 native 流水线回看编辑，后端链路仍被 DAG buildkit 节点复用
              { value: 'dag', label: 'DAG 编排' },
            ]}
          />
        </Form.Item>
        {pipeline && (
          <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginBottom: 12 }}>
            可切换引擎：切换后新构建走新引擎，历史构建记录仍按各自引擎回看
          </Typography.Text>
        )}
        <Form.Item noStyle shouldUpdate={(p, c) => p.provider !== c.provider}>
          {({ getFieldValue }) => {
            if (getFieldValue('provider') === 'native')
              return (
              <>
                <Form.Item
                  name="native_dockerfile_path"
                  label="Dockerfile 路径"
                  extra="仓库内绝对路径；留空使用应用配置的 Dockerfile 路径"
                >
                  <Input placeholder="/Dockerfile" />
                </Form.Item>
                <Form.Item
                  name="native_base_image"
                  label="基础镜像"
                  extra={
                    baseImageError
                      ? '镜像库暂不可用，请稍后重试或联系管理员'
                      : '从系统设置 → 基础镜像库中选择；需 Dockerfile 第一行为 FROM ${BUILD_BASE_IMAGE}，留空使用 Dockerfile 自带的 FROM'
                  }
                >
                  <Select
                    allowClear
                    showSearch
                    optionFilterProp="label"
                    placeholder={
                      baseImageError
                        ? '镜像库暂不可用'
                        : baseImageOptions.length > 0
                          ? '选择基础镜像'
                          : '镜像库为空，请到系统设置 → 基础镜像中添加'
                    }
                    loading={baseImageLoading}
                    options={baseImageOptions}
                  />
                </Form.Item>
                <Form.Item
                  name="native_build_credential_ids"
                  label="构建凭证"
                  extra="私有依赖库凭证（Maven settings.xml / NPM .npmrc / Git 私仓令牌），构建期挂载进构建容器；在系统设置 → 构建凭证中维护"
                >
                  <Select
                    mode="multiple"
                    allowClear
                    showSearch
                    optionFilterProp="label"
                    placeholder={buildCredentialError ? '构建凭证库暂不可用' : '选择依赖库凭证'}
                    loading={buildCredentialLoading}
                    options={buildCredentialOptions.map((o) => ({
                      value: o.id,
                      label: `${o.name} (${buildCredTypeLabels[o.type] ?? o.type})`,
                    }))}
                  />
                </Form.Item>
                <Alert
                  type="info"
                  showIcon
                  style={{ marginBottom: 16 }}
                  message="原生构建在平台集群内执行（BuildKit），从应用配置的 Git 仓库拉取代码并推送镜像"
                />
              </>
            )
            if (getFieldValue('provider') === 'dag')
              return (
                <Alert
                  type="info"
                  showIcon
                  style={{ marginBottom: 16 }}
                  message="DAG 编排的节点与依赖关系在编排画布中维护"
                  description="点击下方「保存并进入编排画布」将先保存引擎与全局变量配置，再直接打开画布编辑节点与连线。"
                />
              )
            return (
              <Form.Item
                name="jenkins_job_name"
                label="Jenkins Job 名"
                rules={[{ required: true, message: 'Jenkins Job 名不能为空' }]}
                extra="支持文件夹路径，如 team/user-service"
              >
                <Input placeholder="user-service/build" />
              </Form.Item>
            )
          }}
        </Form.Item>
        <Form.Item label="默认构建参数" style={{ marginBottom: 0 }}>
          <Form.List name="params">
            {(fields, { add, remove }) => (
              <>
                {fields.map((field) => (
                  <Space key={field.key} style={{ display: 'flex', marginBottom: 8 }} align="baseline">
                    <Form.Item name={[field.name, 'key']} noStyle>
                      <Input placeholder="参数名，如 BRANCH" style={{ width: 180 }} />
                    </Form.Item>
                    <Form.Item name={[field.name, 'value']} noStyle>
                      <Input placeholder="值，如 main" style={{ width: 220 }} />
                    </Form.Item>
                    <Button type="text" danger onClick={() => remove(field.name)}>
                      删除
                    </Button>
                  </Space>
                ))}
                <Button type="dashed" block icon={<DownOutlined />} onClick={() => add({ key: '', value: '' })}>
                  添加参数
                </Button>
              </>
            )}
          </Form.List>
        </Form.Item>
        <Form.Item
          label="流水线变量"
          style={{ marginBottom: 0 }}
          extra="全局变量：节点 config 中以 ${KEY} 引用（如 ${IMAGE_REF}），触发参数优先级更高；随保存全量覆盖，删除行即移除该变量"
        >
          <Form.List name="variables">
            {(fields, { add, remove }) => (
              <>
                {fields.map((field) => (
                  <Space key={field.key} style={{ display: 'flex', marginBottom: 8 }} align="baseline">
                    <Form.Item name={[field.name, 'key']} noStyle>
                      <Input placeholder="变量名，如 IMAGE_REF" style={{ width: 180 }} />
                    </Form.Item>
                    <Form.Item name={[field.name, 'value']} noStyle>
                      <Input placeholder="值，如 harbor.example.com/app:v1" style={{ width: 220 }} />
                    </Form.Item>
                    <Button type="text" danger onClick={() => remove(field.name)}>
                      删除
                    </Button>
                  </Space>
                ))}
                <Button type="dashed" block icon={<DownOutlined />} onClick={() => add({ key: '', value: '' })}>
                  添加变量
                </Button>
              </>
            )}
          </Form.List>
        </Form.Item>
        <Form.Item
          name="auto_trigger"
          label="Git push 自动触发"
          valuePropName="checked"
          extra="开启后，代码推送到匹配的仓库时自动触发构建（需平台配置 Git Webhook）"
          style={{ marginTop: 12 }}
        >
          <Switch />
        </Form.Item>
        <Form.Item
          name="auto_trigger_tag"
          label="Git Tag 标签推送自动触发（tag_push）"
          valuePropName="checked"
          extra="开启后，仓库新建或推送匹配规则的 Git Tag 时自动触发构建与发版流程"
        >
          <Switch aria-label="Git Tag 标签推送自动触发" />
        </Form.Item>
        {autoTriggerTag && (
          <Form.Item
            name="tag_filter"
            label="Tag 触发过滤规则（可选）"
            extra="支持通配符（如 v* 或 release-*），留空表示任意 Tag 推送均触发"
          >
            <Input placeholder="如 v* 或 release-*（留空匹配全部 Tag）" />
          </Form.Item>
        )}
        {(autoTrigger || autoTriggerTag) && (
          <Form.Item
            name="watch_paths"
            label="Monorepo 触发路径过滤（可选）"
            extra="仅当 Git 提交变更命中任一路径规则时才触发流水线（回车添加多条，留空表示全仓变更均触发）"
          >
            <Select
              mode="tags"
              allowClear
              tokenSeparators={[',', '\n']}
              placeholder="如 services/order/** 或 apps/web/**（回车添加）"
              open={false}
              suffixIcon={null}
            />
          </Form.Item>
        )}
      </Form>
    </Modal>
  )
}
