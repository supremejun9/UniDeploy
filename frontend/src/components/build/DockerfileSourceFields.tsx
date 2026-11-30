import { useQuery } from '@tanstack/react-query'
import { Form, Input, Radio, Select } from 'antd'
import type { FormInstance } from 'antd'
import { listBuildTemplateOptions } from '../../api/settings'
import type { DockerfileSource } from '../../types/application'

interface Props {
  form: FormInstance
  disabled?: boolean
}

// 应用 Dockerfile 来源三选一（新建/编辑共用）：
// repo 仓库内路径 / template 平台模板+ARG 参数 / inline 自定义内容。
// 切换来源不清空其它字段值——保存时后端按来源归一化清空无关字段
export default function DockerfileSourceFields({ form, disabled }: Props) {
  const source = (Form.useWatch('dockerfile_source', form) ?? 'repo') as DockerfileSource
  const templateId = Form.useWatch('build_template_id', form) as string | undefined
  const optionsQuery = useQuery({
    queryKey: ['build-template-options'],
    queryFn: listBuildTemplateOptions,
    retry: false,
  })
  const options = optionsQuery.data ?? []
  const selected = options.find((t) => t.id === templateId)

  return (
    <>
      {/* 默认值由宿主表单 initialValues / 提交兜底提供，字段级 initialValue 会与表单级冲突触发 antd 警告 */}
      <Form.Item name="dockerfile_source" label="Dockerfile 来源">
        <Radio.Group
          disabled={disabled}
          options={[
            { label: '仓库内文件', value: 'repo' },
            { label: '平台模板', value: 'template' },
            { label: '自定义内容', value: 'inline' },
          ]}
        />
      </Form.Item>
      {source === 'repo' ? (
        <Form.Item
          name="dockerfile_path"
          label="Dockerfile 路径"
          extra="相对仓库根的绝对路径，留空默认 /Dockerfile"
        >
          <Input disabled={disabled} placeholder="/Dockerfile" />
        </Form.Item>
      ) : null}
      {source === 'template' ? (
        <>
          <Form.Item
            name="build_template_id"
            label="构建模板"
            rules={[{ required: true, message: '请选择构建模板' }]}
            extra="在「系统设置 → 构建模板」维护；参数经 build-arg 注入模板 ARG"
          >
            <Select
              disabled={disabled}
              showSearch
              optionFilterProp="label"
              placeholder="选择平台模板"
              loading={optionsQuery.isFetching}
              options={options.map((t) => ({
                value: t.id,
                label: `${t.name}（v${t.version}）`,
              }))}
              notFoundContent={optionsQuery.isError ? '模板加载失败' : '暂无模板'}
              onChange={(id) => {
                // 选中模板即按 schema 默认值预填参数表单
                const tmpl = options.find((t) => t.id === id)
                const defaults: Record<string, string> = {}
                for (const p of tmpl?.params_schema ?? []) {
                  if (p.default) defaults[p.name] = p.default
                }
                form.setFieldValue('build_template_params', defaults)
              }}
            />
          </Form.Item>
          {(selected?.params_schema ?? []).map((p) => (
            <Form.Item
              key={p.name}
              name={['build_template_params', p.name]}
              label={`参数 ${p.name}`}
              extra={p.description}
              rules={p.required ? [{ required: true, message: `请填写参数 ${p.name}` }] : undefined}
            >
              <Input
                disabled={disabled}
                placeholder={p.default || (p.required ? '必填' : '可选')}
              />
            </Form.Item>
          ))}
        </>
      ) : null}
      {source === 'inline' ? (
        <Form.Item
          name="dockerfile_inline"
          label="Dockerfile 内容"
          rules={[
            { required: true, whitespace: true, message: '请填写 Dockerfile 内容' },
            {
              validator: (_, value: string) =>
                value && !value.includes('FROM')
                  ? Promise.reject(new Error('Dockerfile 缺少 FROM 指令'))
                  : Promise.resolve(),
            },
          ]}
          extra="内容保存在平台，不依赖项目仓库；基础镜像建议用 ARG BUILD_BASE_IMAGE / RUNTIME_BASE_IMAGE 接收流水线注入"
        >
          <Input.TextArea
            disabled={disabled}
            rows={8}
            placeholder={'FROM alpine:3.20\nRUN echo hello'}
            style={{ fontFamily: 'monospace', fontSize: 12 }}
          />
        </Form.Item>
      ) : null}
    </>
  )
}
