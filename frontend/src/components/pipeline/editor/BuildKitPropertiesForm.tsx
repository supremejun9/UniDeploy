import { useQuery } from '@tanstack/react-query'
import { Form, Input, Select, Switch } from 'antd'
import { listBaseImageOptions, listBuildCredentialOptions } from '../../../api/settings'
import { toUniqueBaseImageSelectOptions } from '../../../utils/baseImageOptions'

interface BuildKitPropertiesFormProps {
  config: Record<string, unknown>
  str: (key: string) => string
  setConfig: (key: string, value: unknown) => void
}

/** buildkit 节点专属配置表单：源码来源、基础/运行镜像、镜像 Tag、构建凭证与上下文目录 */
export default function BuildKitPropertiesForm({ config, str, setConfig }: BuildKitPropertiesFormProps) {
  const baseImagesQuery = useQuery({
    queryKey: ['base-image-options'],
    queryFn: listBaseImageOptions,
    retry: false,
  })
  const buildCredentialsQuery = useQuery({
    queryKey: ['build-credential-options'],
    queryFn: listBuildCredentialOptions,
    retry: false,
  })
  const baseImageOptions = toUniqueBaseImageSelectOptions(baseImagesQuery.data, {
    extraValues: [str('base_image'), str('runtime_base_image')],
  })
  const buildCredentialOptions = (buildCredentialsQuery.data ?? []).map((o) => ({
    value: o.id,
    label: o.host ? `${o.name} (${o.type} · ${o.host})` : `${o.name} (${o.type})`,
  }))

  return (
    <>
      <Form.Item label="源码来源" style={{ marginBottom: 10 }}>
        <Select
          data-testid="prop-buildkit-source"
          value={str('source') || 'git'}
          options={[
            { value: 'git', label: '原生 Git 拉取（流水线仓库）' },
            { value: 'upstream', label: '上游节点提供（源码克隆产出）' },
          ]}
          onChange={(v) => setConfig('source', v === 'git' ? '' : v)}
          style={{ width: '100%' }}
        />
      </Form.Item>
      {(str('source') || 'git') === 'upstream' && (
        <Form.Item
          label="上游工作区"
          style={{ marginBottom: 10 }}
          extra="由上游 git_clone 节点产出工作区并在构建时自动注入"
        >
          <Input
            value="上游克隆节点自动注入"
            title="由上游源码克隆节点产出，构建时自动注入"
            disabled
          />
        </Form.Item>
      )}
      <Form.Item
        label="基础镜像"
        style={{ marginBottom: 10 }}
        extra="编译底座，Dockerfile 编译阶段首行须为 FROM ${BUILD_BASE_IMAGE}；留空使用 Dockerfile 自带的 FROM"
      >
        <Select
          data-testid="prop-buildkit-base-image"
          allowClear
          showSearch
          optionFilterProp="label"
          placeholder={
            baseImagesQuery.isError
              ? '镜像库暂不可用，请稍后重试或联系管理员'
              : baseImageOptions.length > 0
                ? '选择基础镜像'
                : '镜像库为空，请到系统设置 → 基础镜像中添加'
          }
          loading={baseImagesQuery.isPending}
          options={baseImageOptions}
          value={str('base_image') || undefined}
          onChange={(v) => setConfig('base_image', v ?? '')}
          style={{ width: '100%' }}
        />
      </Form.Item>
      <Form.Item
        label="运行镜像"
        style={{ marginBottom: 10 }}
        extra="运行底座，Dockerfile 运行阶段首行须为 FROM ${RUNTIME_BASE_IMAGE}；留空使用 Dockerfile 自带的 FROM"
      >
        <Select
          data-testid="prop-buildkit-runtime-image"
          allowClear
          showSearch
          optionFilterProp="label"
          placeholder={
            baseImagesQuery.isError
              ? '镜像库暂不可用，请稍后重试或联系管理员'
              : baseImageOptions.length > 0
                ? '选择运行镜像'
                : '镜像库为空，请到系统设置 → 基础镜像中添加'
          }
          loading={baseImagesQuery.isPending}
          options={baseImageOptions}
          value={str('runtime_base_image') || undefined}
          onChange={(v) => setConfig('runtime_base_image', v ?? '')}
          style={{ width: '100%' }}
        />
      </Form.Item>
      <Form.Item label="镜像 Tag" style={{ marginBottom: 10 }}>
        <Input
          data-testid="prop-buildkit-tag"
          placeholder="留空则由触发参数 TAG 推导"
          value={str('image_tag')}
          onChange={(e) => setConfig('image_tag', e.target.value)}
        />
      </Form.Item>
      <Form.Item
        label="构建凭证"
        style={{ marginBottom: 10 }}
        extra="可选：挂载进构建容器的私有依赖凭证（Maven settings.xml / NPM .npmrc / Git Token）"
      >
        <Select
          data-testid="prop-buildkit-credentials"
          mode="multiple"
          allowClear
          showSearch
          optionFilterProp="label"
          placeholder={
            buildCredentialsQuery.isError
              ? '构建凭证列表暂不可用，请稍后重试'
              : buildCredentialOptions.length > 0
                ? '选择构建凭证（可多选）'
                : '暂无构建凭证，可到系统设置 → 构建凭证中添加'
          }
          loading={buildCredentialsQuery.isPending}
          options={buildCredentialOptions}
          value={
            Array.isArray(config.build_credential_ids)
              ? config.build_credential_ids.filter((x): x is string => typeof x === 'string' && x.trim().length > 0)
              : str('build_credential_ids')
                  .split(',')
                  .map((x) => x.trim())
                  .filter(Boolean)
          }
          onChange={(vals: string[]) => setConfig('build_credential_ids', vals.length > 0 ? vals : undefined)}
          style={{ width: '100%' }}
        />
      </Form.Item>
      <Form.Item
        label="构建上下文目录"
        style={{ marginBottom: 10 }}
        extra="Monorepo 场景可指定相对仓库根的子目录（如 services/api），留空默认仓库根目录"
      >
        <Input
          data-testid="prop-buildkit-context-dir"
          placeholder="留空表示仓库根目录"
          value={str('context_dir')}
          onChange={(e) => setConfig('context_dir', e.target.value)}
        />
      </Form.Item>
      <Form.Item
        label="构建规格"
        style={{ marginBottom: 10 }}
        extra="按编译负载选择 BuildKit 容器 CPU / 内存资源配额"
      >
        <Select
          data-testid="prop-buildkit-resource-profile"
          value={str('resource_profile') || 'medium'}
          options={[
            { value: 'small', label: '轻量 (Small · 1C / 2Gi)' },
            { value: 'medium', label: '标准 (Medium · 2C / 4Gi)' },
            { value: 'large', label: '高配 (Large · 4C / 8Gi)' },
          ]}
          onChange={(v) => setConfig('resource_profile', v)}
          style={{ width: '100%' }}
        />
      </Form.Item>
      <Form.Item
        label="禁用远端构建缓存"
        style={{ marginBottom: 10 }}
        extra="开启后携带 --no-cache 全量重新编译镜像层"
      >
        <Switch
          data-testid="prop-buildkit-disable-cache"
          checked={config.disable_cache === true || str('disable_cache') === 'true'}
          onChange={(checked) => setConfig('disable_cache', checked)}
        />
      </Form.Item>
    </>
  )
}
