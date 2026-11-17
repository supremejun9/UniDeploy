import { useQuery } from '@tanstack/react-query'
import { Button, Col, Form, Input, Select } from 'antd'
import type { FormInstance } from 'antd'
import type { ReactNode } from 'react'
import { listCredentialOptions, listCredentialProjects } from '../../api/settings'
import type { CredentialOption } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'

const registryTypeOptions = [
  { label: 'Harbor', value: 'harbor' },
  { label: 'Docker Hub', value: 'dockerhub' },
  { label: '华为云 SWR', value: 'huaweicloud_swr' },
]

interface RegistryRepoFieldsProps {
  form: FormInstance
  /** 项目下拉在无凭证时的附加提示（如权限说明），缺省用通用文案 */
  credentialExtra?: string
  /** 两列网格模式：各字段包成 Col span=12，由外层 Row 控制配对排布（编辑弹窗用） */
  grid?: boolean
}

// 镜像仓库配置字段组（新建/编辑应用共用）：类型 + 凭证 + 项目下拉。
// Harbor/SWR 仓库地址由后端按「凭证地址 + 所选项目」派生，表单不再手输地址；
// 项目列表自动从凭证对应仓库读取（Harbor 项目、SWR 组织）。
export default function RegistryRepoFields({ form, credentialExtra, grid }: RegistryRepoFieldsProps) {
  const registryType = Form.useWatch('registry_type', form)
  const credentialId = Form.useWatch('registry_credential_id', form)
  const optionsQuery = useQuery({
    queryKey: ['credential-options'],
    queryFn: listCredentialOptions,
    retry: false,
  })
  const matchedType = registryType === 'harbor' || registryType === 'huaweicloud_swr'
  const projectsQuery = useQuery({
    queryKey: ['credential-projects', credentialId],
    queryFn: () => listCredentialProjects(credentialId!),
    enabled: matchedType && !!credentialId,
    retry: false,
  })
  const credentials = optionsQuery.data ?? []
  const selectedCredential = credentials.find((c: CredentialOption) => c.id === credentialId)
  const credentialOptions = credentials
    .filter((c: CredentialOption) => !registryType || c.type === registryType)
    .map((c: CredentialOption) => ({ value: c.id, label: `${c.name}（${c.username}）` }))

  const clearRepoSelection = () => {
    form.setFieldValue('registry_credential_id', undefined)
    form.setFieldValue('registry_project', undefined)
  }

  const cell = (node: ReactNode, span = 12) => (grid ? <Col span={span}>{node}</Col> : node)

  return (
    <>
      {cell(
        <Form.Item name="registry_type" label="镜像仓库类型">
          <Select
            allowClear
            placeholder="选择镜像仓库（决定部署控制台的镜像列表来源）"
            options={registryTypeOptions}
            onChange={clearRepoSelection}
          />
        </Form.Item>,
      )}
      {registryType
        ? cell(
            <Form.Item
              name="registry_credential_id"
              label="镜像凭证"
              extra={
                optionsQuery.isError
                  ? '凭证列表加载失败，请刷新重试'
                  : credentialExtra ?? '选择已配置的仓库凭证（在「系统设置 → 镜像凭证」维护）'
              }
            >
              <Select
                allowClear
                showSearch
                optionFilterProp="label"
                loading={optionsQuery.isLoading}
                placeholder="选择镜像凭证"
                options={credentialOptions}
                onChange={() => form.setFieldValue('registry_project', undefined)}
                notFoundContent={optionsQuery.isError ? '凭证列表加载失败' : '暂无可用凭证'}
              />
            </Form.Item>,
          )
        : null}
      {matchedType
        ? cell(
            <Form.Item
              name="registry_project"
              label={registryType === 'harbor' ? 'Harbor 项目' : 'SWR 组织（项目）'}
              rules={[{ required: true, message: '请选择项目' }]}
              extra={
                registryType === 'harbor'
                  ? `镜像地址自动取自凭证地址 + 项目${
                      selectedCredential?.registry_url ? `（${selectedCredential.registry_url}）` : ''
                    }`
                  : '组织即镜像路径首段；区域/AK/SK 在「系统设置 → 镜像凭证」配置'
              }
            >
              <Select
                showSearch
                optionFilterProp="label"
                loading={projectsQuery.isFetching}
                disabled={!credentialId}
                placeholder={credentialId ? '选择项目（自动读取项目列表）' : '请先选择镜像凭证'}
                options={(projectsQuery.data ?? []).map((name) => ({ value: name, label: name }))}
                notFoundContent={
                  !credentialId
                    ? '请先选择镜像凭证'
                    : projectsQuery.isError
                      ? extractErrorMessage(projectsQuery.error)
                      : '该凭证下暂无项目'
                }
              />
            </Form.Item>,
          )
        : null}
      {registryType === 'dockerhub'
        ? cell(
            <Form.Item name="registry_url" label="Docker Hub 命名空间（可选）">
              <Input placeholder="https://hub.docker.com/myuser" />
            </Form.Item>,
          )
        : null}
      {matchedType && projectsQuery.isError
        ? cell(
            <Button size="small" onClick={() => void projectsQuery.refetch()}>
              重试读取项目列表
            </Button>,
            24,
          )
        : null}
    </>
  )
}
