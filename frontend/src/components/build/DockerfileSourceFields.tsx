import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Form, Input, Radio, Select, Typography } from 'antd'
import type { FormInstance } from 'antd'
import { listBuildTemplateOptions } from '../../api/settings'
import type { DockerfileSource } from '../../types/application'

interface Props {
  form: FormInstance
  disabled?: boolean
  /** inline ARG 参数输入是否可编辑（应用级创建表单无参数存储通道，仅模板/环境构建配置支持） */
  enableInlineParams?: boolean
  /** 来源选择形态：radio 下拉组（默认）/ cards 三张可读选项卡（新建应用向导） */
  variant?: 'radio' | 'cards'
}

const SOURCE_CARDS = [
  { value: 'repo', icon: '⌗', title: '仓库内文件', desc: '使用源码仓库中的 Dockerfile' },
  { value: 'template', icon: '▤', title: '平台模板', desc: '选择已维护的构建模板，按参数生成' },
  { value: 'inline', icon: '✎', title: '自定义内容', desc: '直接编写 Dockerfile 内容' },
]

function SourceCards({
  value,
  onChange,
  disabled,
}: {
  value?: string
  onChange?: (value: string) => void
  disabled?: boolean
}) {
  const current = value ?? 'repo'
  return (
    <div className="ud-wz-opts" role="radiogroup" aria-label="Dockerfile 来源">
      {SOURCE_CARDS.map((option) => (
        <button
          type="button"
          key={option.value}
          role="radio"
          aria-checked={current === option.value}
          disabled={disabled}
          className={`ud-wz-opt${current === option.value ? ' is-active' : ''}`}
          onClick={() => onChange?.(option.value)}
        >
          <span className="ic" aria-hidden>{option.icon}</span>
          <span>
            <span className="t">{option.title}</span>
            <span className="d">{option.desc}</span>
          </span>
        </button>
      ))}
    </div>
  )
}

// 平台保留键：基础镜像注入专用，不作为用户参数输入展示
const RESERVED_INLINE_ARGS = ['BUILD_BASE_IMAGE', 'RUNTIME_BASE_IMAGE']

// 解析 inline 内容的 ARG 声明：声明即参数清单，无默认值的 ARG 视为必填
function parseInlineArgs(content: string): { name: string; required: boolean }[] {
  const out: { name: string; required: boolean }[] = []
  const seen = new Set<string>()
  for (const m of content.matchAll(/^\s*ARG\s+([A-Z][A-Z0-9_]*)(?:\s*=\s*(.+))?$/gim)) {
    const name = m[1]
    if (seen.has(name) || RESERVED_INLINE_ARGS.includes(name)) continue
    seen.add(name)
    out.push({ name, required: m[2] === undefined })
  }
  return out
}

// 应用 Dockerfile 来源三选一（新建/编辑共用）：
// repo 仓库内路径 / template 平台模板+ARG 参数 / inline 自定义内容。
// 切换来源不清空其它字段值——保存时后端按来源归一化清空无关字段
export default function DockerfileSourceFields({
  form,
  disabled,
  enableInlineParams = true,
  variant = 'radio',
}: Props) {
  const source = (Form.useWatch('dockerfile_source', form) ?? 'repo') as DockerfileSource
  const templateId = Form.useWatch('build_template_id', form) as string | undefined
  const inlineContent = (Form.useWatch('dockerfile_inline', form) ?? '') as string
  const inlineArgs = useMemo(() => parseInlineArgs(inlineContent), [inlineContent])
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
        {variant === 'cards' ? (
          <SourceCards disabled={disabled} />
        ) : (
          <Radio.Group
            disabled={disabled}
            options={[
              { label: '仓库内文件', value: 'repo' },
              { label: '平台模板', value: 'template' },
              { label: '自定义内容', value: 'inline' },
            ]}
          />
        )}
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
      {source === 'inline' && enableInlineParams && inlineArgs.length > 0 ? (
        <>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            ARG 参数：构建时经 build-arg 注入，留空使用 Dockerfile 默认值；改 ARG 声明后参数表单自动跟随
          </Typography.Text>
          {inlineArgs.map((a) => (
            <Form.Item
              key={a.name}
              name={['inline_params', a.name]}
              label={`参数 ${a.name}`}
              rules={a.required ? [{ required: true, message: `ARG ${a.name} 无默认值，须填写` }] : undefined}
            >
              <Input disabled={disabled} placeholder={a.required ? '必填（ARG 无默认值）' : '留空 = ARG 默认值'} />
            </Form.Item>
          ))}
        </>
      ) : null}
    </>
  )
}
