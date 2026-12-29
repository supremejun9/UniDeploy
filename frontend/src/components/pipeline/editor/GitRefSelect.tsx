import { AutoComplete, Input, Spin, Typography } from 'antd'
import { useQuery } from '@tanstack/react-query'
import { listPipelineGitRefs } from '../../../api/pipelines'
import type { ApplicationGitRefs } from '../../../api/applications'

interface GitRefSelectProps {
  pipelineId?: string
  value?: string
  onChange?: (value: string) => void
  placeholder?: string
}

interface RefGroup {
  label: string
  options: { value: string; label: string }[]
}

// 分支/Tag 分组：克隆场景分支在前（与构建弹窗的 Tag 优先不同语义），同名去重
function buildGroups(refs: ApplicationGitRefs | undefined): RefGroup[] {
  const branches = (refs?.branches ?? []).filter(Boolean)
  const tags = (refs?.tags ?? []).filter(Boolean)
  const groups: RefGroup[] = []
  if (branches.length > 0) {
    groups.push({ label: '分支', options: branches.map((b) => ({ value: b, label: b })) })
  }
  if (tags.length > 0) {
    groups.push({ label: 'Tag', options: tags.filter((t) => !branches.includes(t)).map((t) => ({ value: t, label: t })) })
  }
  return groups
}

/** git_clone 节点的分支/Tag 选择：真实仓库列表分组展示（可搜索、可留空、可手输
 * 任意值）；拉取失败降级为纯文本输入并给出红色提示，不阻塞节点配置 */
export default function GitRefSelect({ pipelineId, value, onChange, placeholder }: GitRefSelectProps) {
  const refsQuery = useQuery({
    queryKey: ['pipeline-git-refs', pipelineId],
    queryFn: () => listPipelineGitRefs(pipelineId!),
    enabled: !!pipelineId,
    staleTime: 5 * 60 * 1000,
    retry: false,
  })

  // 无 pipelineId（测试或异常挂载）与拉取失败一致降级：手输不受影响
  if (!pipelineId || refsQuery.isError) {
    return (
      <>
        <Input
          data-testid="prop-clone-ref-input"
          placeholder={placeholder ?? '留空走触发参数（TAG → BRANCH → 默认分支）'}
          value={value}
          onChange={(e) => onChange?.(e.target.value)}
        />
        {pipelineId && refsQuery.isError && (
          <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 4 }}>
            分支列表获取失败（检查 GitLab 接入与应用仓库配置），可直接输入
          </Typography.Text>
        )}
      </>
    )
  }

  return (
    <AutoComplete
      data-testid="prop-clone-ref"
      style={{ width: '100%' }}
      value={value}
      options={buildGroups(refsQuery.data)}
      onChange={(v) => onChange?.(typeof v === 'string' ? v : '')}
      placeholder={placeholder ?? '留空走触发参数；支持搜索或输入任意分支'}
      allowClear
      // AutoComplete 天然允许输入列表外值：过滤仅影响候选展示，不拦截提交。
      // option 含组节点（无 value，恒放行）与叶子节点两种形态，做安全收窄
      filterOption={(input, option) => {
        const v = (option as { value?: unknown } | undefined)?.value
        return typeof v !== 'string' || v.toLowerCase().includes(input.toLowerCase())
      }}
      notFoundContent={refsQuery.isFetching ? <Spin size="small" /> : '仓库暂无分支/Tag'}
    />
  )
}
