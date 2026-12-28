import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import PropertiesPanel from './PropertiesPanel'
import type { DagFlowNode } from './types'

function node(partial: Partial<DagFlowNode['data']>): DagFlowNode {
  return {
    id: 'shell-1',
    type: 'dagNode',
    position: { x: 0, y: 0 },
    data: { nodeName: 'shell-1', nodeType: 'shell', config: {}, ...partial },
  }
}

function withClient(ui: React.ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const wrap = (el: React.ReactElement) => <QueryClientProvider client={client}>{el}</QueryClientProvider>
  const utils = render(wrap(ui))
  return { ...utils, rerender: (el: React.ReactElement) => utils.rerender(wrap(el)) }
}

vi.mock('../../../api/pipelines', () => ({
  listPipelineGitRefs: vi.fn(),
  testNotifyWebhook: vi.fn(),
  testSSHConnection: vi.fn(),
}))

vi.mock('../../../api/users', () => ({
  listUserOptions: vi.fn(),
}))

vi.mock('../../../api/environments', () => ({
  listEnvironments: vi.fn().mockResolvedValue([
    { id: 'env-dev', name: 'dev', is_production: false },
    { id: 'env-prod', name: 'prod', is_production: true },
  ]),
}))

vi.mock('../../../api/settings', () => ({
  listBaseImageOptions: vi.fn().mockResolvedValue([
    { image_ref: 'harbor.example.com/base/node:14', name: 'node14' },
    { image_ref: 'harbor.example.com/base/jdk:21', name: 'jdk21' },
  ]),
  listBuildCredentialOptions: vi.fn().mockResolvedValue([
    { id: 'cred-maven', name: 'nexus-maven', type: 'maven_settings' },
    { id: 'cred-git', name: 'corp-gitlab', type: 'git_token', host: 'gitlab.company.com' },
  ]),
  listRoles: vi.fn().mockResolvedValue([
    { id: 'r1', name: 'admin', is_system: true },
    { id: 'r2', name: 'ops', is_system: true },
    { id: 'r3', name: 'developer', is_system: true },
    { id: 'r4', name: 'release-lead', is_system: false },
  ]),
}))

describe('PropertiesPanel 属性面板', () => {
  it('未选中节点显示占位提示', () => {
    withClient(<PropertiesPanel selected={null} onChange={vi.fn()} />)
    expect(screen.getByTestId('properties-empty')).toHaveTextContent('从编排大纲或画布选择节点')
  })

  it('shell 节点渲染镜像与脚本字段并回写 config', () => {
    const onChange = vi.fn()
    withClient(<PropertiesPanel selected={node({ config: { image: 'alpine:3.20', script: 'echo hi' } })} onChange={onChange} />)
    const image = screen.getByTestId('prop-shell-image') as HTMLInputElement
    const script = screen.getByTestId('prop-shell-script') as HTMLTextAreaElement
    expect(image.value).toBe('alpine:3.20')
    expect(script.value).toBe('echo hi')
    fireEvent.change(image, { target: { value: 'busybox:1.36' } })
    expect(onChange).toHaveBeenCalledWith({ config: { image: 'busybox:1.36', script: 'echo hi' } })
  })

  it('shell 节点镜像留空时提示使用平台配置', () => {
    withClient(<PropertiesPanel selected={node({ config: { script: 'echo hi' } })} onChange={vi.fn()} />)
    const image = screen.getByTestId('prop-shell-image') as HTMLInputElement
    expect(image.value).toBe('')
    expect(image.placeholder).toBe('留空使用平台默认（ALPINE_IMAGE）')
  })

  it('buildkit 节点渲染 Tag 字段；argocd 节点渲染应用/环境字段', async () => {
    const onChange = vi.fn()
    const { rerender } = withClient(
      <PropertiesPanel selected={node({ nodeName: 'build-1', nodeType: 'buildkit', config: { image_tag: 'v1.0', base_image: 'harbor.example.com/base/node:14' } })} onChange={onChange} />,
    )
    expect((screen.getByTestId('prop-buildkit-tag') as HTMLInputElement).value).toBe('v1.0')
    // 基础镜像/运行镜像下拉渲染已选值（按镜像库 label 展示）
    expect(screen.getByTestId('prop-buildkit-base-image')).toBeInTheDocument()
    expect(await screen.findByText('node14')).toBeInTheDocument()
    expect(screen.getByTestId('prop-buildkit-runtime-image')).toBeInTheDocument()

    rerender(
      <PropertiesPanel selected={node({ nodeName: 'build-2', nodeType: 'buildkit', config: { image_tag: 'v1.0', runtime_base_image: 'harbor.example.com/base/jdk:21', build_credential_ids: ['cred-maven'], context_dir: 'services/api' } })} onChange={onChange} />,
    )
    expect(await screen.findByText('jdk21')).toBeInTheDocument()
    expect(screen.getByTestId('prop-buildkit-credentials')).toBeInTheDocument()
    expect(await screen.findByText('nexus-maven (maven_settings)')).toBeInTheDocument()
    expect((screen.getByTestId('prop-buildkit-context-dir') as HTMLInputElement).value).toBe('services/api')
    fireEvent.change(screen.getByTestId('prop-buildkit-context-dir'), { target: { value: 'apps/web' } })
    expect(onChange).toHaveBeenCalledWith({
      config: { image_tag: 'v1.0', runtime_base_image: 'harbor.example.com/base/jdk:21', build_credential_ids: ['cred-maven'], context_dir: 'apps/web' },
    })

    rerender(
      <PropertiesPanel selected={node({ nodeName: 'deploy-1', nodeType: 'argocd_deploy', config: { app_name: 'demo', env_name: 'prod' } })} onChange={onChange} />,
    )
    expect((screen.getByTestId('prop-deploy-app') as HTMLInputElement).value).toBe('demo')
    expect((screen.getByTestId('prop-deploy-env') as HTMLInputElement).value).toBe('prod')
  })

  it('argocd 节点 force 开关回写 config.force 字符串布尔', () => {
    const onChange = vi.fn()
    const { rerender } = withClient(
      <PropertiesPanel selected={node({ nodeName: 'deploy-1', nodeType: 'argocd_deploy', config: { app_name: 'demo', env_name: 'prod' } })} onChange={onChange} />,
    )
    const toggle = screen.getByTestId('prop-deploy-force')
    expect(toggle).toHaveAttribute('aria-checked', 'false')
    fireEvent.click(toggle)
    expect(onChange).toHaveBeenCalledWith({ config: { app_name: 'demo', env_name: 'prod', force: 'true' } })
    rerender(
      <PropertiesPanel selected={node({ nodeName: 'deploy-1', nodeType: 'argocd_deploy', config: { app_name: 'demo', env_name: 'prod', force: 'true' } })} onChange={onChange} />,
    )
    const on = screen.getByTestId('prop-deploy-force')
    expect(on).toHaveAttribute('aria-checked', 'true')
    fireEvent.click(on)
    expect(onChange).toHaveBeenLastCalledWith({ config: { app_name: 'demo', env_name: 'prod', force: 'false' } })
  })

  // 从应用详情环境页签进入编辑器：deploy 节点目标写死当前应用/进入环境，旧草稿手填值被强制纠正
  it('argocd 节点提供写死上下文时目标应用/环境禁用并强制回写', async () => {
    const onChange = vi.fn()
    const { rerender } = withClient(
      <PropertiesPanel
        selected={node({ nodeName: 'deploy-1', nodeType: 'argocd_deploy', config: { app_name: 'other-app', env_name: 'prod' } })}
        onChange={onChange}
        fixedAppName="office-bpm"
        fixedEnvName="uat"
      />,
    )
    const app = screen.getByTestId('prop-deploy-app') as HTMLInputElement
    const env = screen.getByTestId('prop-deploy-env') as HTMLInputElement
    expect(app.value).toBe('office-bpm')
    expect(env.value).toBe('uat')
    expect(app).toBeDisabled()
    expect(env).toBeDisabled()
    // 旧草稿的手填目标立即纠正为写死值
    await waitFor(() =>
      expect(onChange).toHaveBeenCalledWith({ config: { app_name: 'office-bpm', env_name: 'uat' } }),
    )
    // 无写死上下文时保持可编辑（旧用例行为）
    rerender(
      <PropertiesPanel selected={node({ nodeName: 'deploy-1', nodeType: 'argocd_deploy', config: { app_name: 'demo', env_name: 'prod' } })} onChange={onChange} />,
    )
    expect((screen.getByTestId('prop-deploy-app') as HTMLInputElement).value).toBe('demo')
    expect(screen.getByTestId('prop-deploy-app')).toBeEnabled()
  })

  it('超时字段回写 timeoutSeconds（清空为 null）', () => {
    const onChange = vi.fn()
    withClient(<PropertiesPanel selected={node({ timeoutSeconds: 600 })} onChange={onChange} />)
    const holder = screen.getByTestId('prop-timeout')
    const input = (holder.tagName === 'INPUT' ? holder : holder.querySelector('input')) as HTMLInputElement
    fireEvent.change(input, { target: { value: '' } })
    expect(onChange).toHaveBeenCalledWith({ timeoutSeconds: null })
  })

  it('节点重命名：提供 onRename 时显示输入框，失焦提交；trim 后与现名相同则跳过', () => {
    const onRename = vi.fn().mockReturnValue(true)
    withClient(
      <PropertiesPanel selected={node({ nodeName: 'shell-1', config: {} })} onChange={vi.fn()} onRename={onRename} />,
    )
    const input = screen.getByTestId('prop-node-name') as HTMLInputElement
    expect(input.value).toBe('shell-1')
    // 成功路径：提交新名
    fireEvent.change(input, { target: { value: 'build-2' } })
    fireEvent.blur(input)
    expect(onRename).toHaveBeenCalledWith('build-2')
    // trim 后与当前节点名相同：不调用回调（视为无修改）
    fireEvent.change(input, { target: { value: '  shell-1  ' } })
    fireEvent.blur(input)
    expect(onRename).toHaveBeenCalledTimes(1)
  })

  it('未提供 onRename（只读复用）时隐藏改名输入框', () => {
    withClient(<PropertiesPanel selected={node({ config: {} })} onChange={vi.fn()} />)
    expect(screen.queryByTestId('prop-node-name')).not.toBeInTheDocument()
  })

  it('git_clone 分支选择：分组展示分支与 Tag，选中回写 config.git_ref', async () => {
    const { listPipelineGitRefs } = await import('../../../api/pipelines')
    vi.mocked(listPipelineGitRefs).mockResolvedValue({ branches: ['main', 'release/1.0'], tags: ['v1.0.0'] })
    const onChange = vi.fn()
    withClient(
      <PropertiesPanel
        selected={node({ nodeName: 'clone-1', nodeType: 'git_clone', config: { git_ref: '' } })}
        onChange={onChange}
        pipelineId="pipeline-uuid-1"
      />,
    )
    // 打开下拉（AutoComplete 菜单挂载后渲染）
    fireEvent.mouseDown(screen.getByTestId('prop-clone-ref').querySelector('input')!)
    expect(await screen.findByText('release/1.0')).toBeInTheDocument()
    expect(screen.getByText('分支')).toBeInTheDocument()
    expect(screen.getByText('Tag')).toBeInTheDocument()
    fireEvent.click(screen.getByTitle('v1.0.0'))
    await waitFor(() => expect(onChange).toHaveBeenCalledWith({ config: { git_ref: 'v1.0.0' } }))
    expect(listPipelineGitRefs).toHaveBeenCalledWith('pipeline-uuid-1')
  })

  it('git_clone 分支列表拉取失败降级为文本输入，仍可手输回写', async () => {
    const { listPipelineGitRefs } = await import('../../../api/pipelines')
    vi.mocked(listPipelineGitRefs).mockRejectedValue(new Error('gitlab offline'))
    const onChange = vi.fn()
    withClient(
      <PropertiesPanel
        selected={node({ nodeName: 'clone-1', nodeType: 'git_clone', config: { git_ref: '' } })}
        onChange={onChange}
        pipelineId="pipeline-uuid-1"
      />,
    )
    const input = (await screen.findByTestId('prop-clone-ref-input')) as HTMLInputElement
    fireEvent.change(input, { target: { value: 'feature/x' } })
    expect(onChange).toHaveBeenCalledWith({ config: { git_ref: 'feature/x' } })
    expect(await screen.findByText(/分支列表获取失败/)).toBeInTheDocument()
  })

  it('notify 节点渲染 Webhook/格式/消息字段并回写 config', () => {
    const onChange = vi.fn()
    withClient(
      <PropertiesPanel
        selected={node({ nodeName: 'notify-1', nodeType: 'notify', config: { webhook_url: '', message: '', format: 'wecom' } })}
        onChange={onChange}
      />,
    )
    expect(screen.getByTestId('prop-notify-format')).toBeInTheDocument()
    expect(screen.getByTestId('prop-notify-test')).toBeInTheDocument()
    fireEvent.change(screen.getByTestId('prop-notify-webhook'), { target: { value: 'https://hook.example.com/x' } })
    expect(onChange).toHaveBeenCalledWith({ config: { webhook_url: 'https://hook.example.com/x', message: '', format: 'wecom' } })
  })

  it('notify 测试发送：成功提示，失败展示原因', async () => {
    const { testNotifyWebhook } = await import('../../../api/pipelines')
    vi.mocked(testNotifyWebhook).mockResolvedValueOnce(undefined)
    withClient(
      <PropertiesPanel
        selected={node({ nodeName: 'notify-1', nodeType: 'notify', config: { webhook_url: 'https://hook.example.com/x', message: 'hi', format: 'feishu' } })}
        onChange={vi.fn()}
      />,
    )
    fireEvent.click(screen.getByTestId('prop-notify-test'))
    await waitFor(() => expect(testNotifyWebhook).toHaveBeenCalledWith({ webhook_url: 'https://hook.example.com/x', format: 'feishu', message: 'hi' }))
    expect(await screen.findByText('测试消息已发送，请到群内确认')).toBeInTheDocument()
  })

  it('notify 测试发送：Webhook URL 为已保存脱敏值时拦截，不发请求', async () => {
    const { testNotifyWebhook } = await import('../../../api/pipelines')
    vi.mocked(testNotifyWebhook).mockClear()
    withClient(
      <PropertiesPanel
        selected={node({ nodeName: 'notify-1', nodeType: 'notify', config: { webhook_url: '******', message: 'hi', format: 'wecom' } })}
        onChange={vi.fn()}
      />,
    )
    fireEvent.click(screen.getByTestId('prop-notify-test'))
    expect(await screen.findByText('已保存的 Webhook URL 已脱敏，请重新填写后再测试')).toBeInTheDocument()
    expect(testNotifyWebhook).not.toHaveBeenCalled()
  })

  it('approval 节点审批人从轻量用户选项搜索选择、去重同名角色并回写 config', async () => {
    const { listUserOptions } = await import('../../../api/users')
    vi.mocked(listUserOptions).mockResolvedValue([
      { id: 'u0', username: 'admin', email: 'admin@example.com' },
      { id: 'u1', username: 'alice', email: 'alice@example.com' },
      { id: 'u2', username: 'bob', email: '' },
    ])
    const onChange = vi.fn()
    withClient(
      <PropertiesPanel
        selected={node({ nodeName: 'approval-1', nodeType: 'approval', config: { approvers: '', timeout_hours: '48' } })}
        onChange={onChange}
      />,
    )
    // 打开下拉逐个选择用户，每次回写当前已选集合（后端 config 仍是逗号分隔字符串）
    fireEvent.mouseDown(screen.getByTestId('prop-approval-approvers').querySelector('.ant-select-selector')!)
    expect(await screen.findByText('alice（alice@example.com）')).toBeInTheDocument()
    // 候选按「用户 / 角色」分组展示，与角色同名的 admin 用户已去重避免重复 key
    expect(screen.getByText('用户')).toBeInTheDocument()
    expect(screen.getByText('角色')).toBeInTheDocument()
    expect(screen.queryByText('admin（admin@example.com）')).not.toBeInTheDocument()
    expect(screen.getAllByTitle('admin')).toHaveLength(1)
    expect(screen.getByTitle('ops')).toBeInTheDocument()
    expect(screen.getByTitle('developer')).toBeInTheDocument()
    fireEvent.click(screen.getByTitle('alice（alice@example.com）'))
    await waitFor(() => expect(onChange).toHaveBeenCalledWith({ config: { approvers: 'alice', timeout_hours: '48' } }))
    fireEvent.click(screen.getByTitle('bob'))
    await waitFor(() => expect(onChange).toHaveBeenLastCalledWith({ config: { approvers: 'bob', timeout_hours: '48' } }))
    expect(listUserOptions).toHaveBeenCalled()
  })

  it('approval 审批人可选内置角色（value 即角色名写入 config）', async () => {
    const { listUserOptions } = await import('../../../api/users')
    vi.mocked(listUserOptions).mockResolvedValue([])
    const onChange = vi.fn()
    withClient(
      <PropertiesPanel
        selected={node({ nodeName: 'approval-1', nodeType: 'approval', config: { approvers: '', timeout_hours: '48' } })}
        onChange={onChange}
      />,
    )
    fireEvent.mouseDown(screen.getByTestId('prop-approval-approvers').querySelector('.ant-select-selector')!)
    fireEvent.click(await screen.findByTitle('ops'))
    await waitFor(() => expect(onChange).toHaveBeenCalledWith({ config: { approvers: 'ops', timeout_hours: '48' } }))
  })

  it('approval 既有审批人回显为已选标签', () => {
    withClient(
      <PropertiesPanel selected={node({ nodeName: 'approval-1', nodeType: 'approval', config: { approvers: 'alice, bob' } })} onChange={vi.fn()} />,
    )
    expect(screen.getByText('alice')).toBeInTheDocument()
    expect(screen.getByText('bob')).toBeInTheDocument()
  })

  it('approval 节点加载动态自定义角色列表并支持选择', async () => {
    const onChange = vi.fn()
    withClient(
      <PropertiesPanel
        selected={node({ nodeName: 'approval-1', nodeType: 'approval', config: { approvers: '' } })}
        onChange={onChange}
      />,
    )
    fireEvent.mouseDown(screen.getByTestId('prop-approval-approvers').querySelector('.ant-select-selector')!)
    expect(await screen.findByText('release-lead（自定义）')).toBeInTheDocument()
    fireEvent.click(screen.getByTitle('release-lead（自定义）'))
    await waitFor(() => expect(onChange).toHaveBeenCalledWith({ config: { approvers: 'release-lead' } }))
  })
})

function sshNode(config: Record<string, unknown>): DagFlowNode {
  return node({ nodeName: 'ssh-1', nodeType: 'ssh_deploy', config })
}

describe('PropertiesPanel ssh_deploy 即时校验与连通测试', () => {
  it('空主机/用户名失焦显示必填错误', () => {
    withClient(<PropertiesPanel selected={sshNode({ host: '', username: '' })} onChange={vi.fn()} />)
    fireEvent.blur(screen.getByTestId('prop-ssh-host'))
    expect(screen.getByText('请输入主机')).toBeInTheDocument()
    fireEvent.blur(screen.getByTestId('prop-ssh-username'))
    expect(screen.getByText('请输入用户名')).toBeInTheDocument()
  })

  it('非法主机格式与越界端口失焦显示格式错误', () => {
    withClient(<PropertiesPanel selected={sshNode({ host: '192.168.1.', port: '70000', username: 'root', password: 'x' })} onChange={vi.fn()} />)
    fireEvent.blur(screen.getByTestId('prop-ssh-host'))
    expect(screen.getByText('主机需为合法域名或 IPv4')).toBeInTheDocument()
    fireEvent.blur(screen.getByTestId('prop-ssh-port'))
    expect(screen.getByText('端口需为 1-65535 的数字')).toBeInTheDocument()
  })

  it('密码认证缺密码、私钥认证缺私钥分别显示必填错误', () => {
    const { rerender } = withClient(
      <PropertiesPanel selected={sshNode({ host: 'h1', username: 'root', password: '' })} onChange={vi.fn()} />,
    )
    fireEvent.blur(screen.getByTestId('prop-ssh-password'))
    expect(screen.getByText('请输入密码')).toBeInTheDocument()

    rerender(
      <PropertiesPanel selected={sshNode({ host: 'h1', username: 'root', auth_type: 'private_key', private_key: '' })} onChange={vi.fn()} />,
    )
    fireEvent.blur(screen.getByTestId('prop-ssh-private-key'))
    expect(screen.getByText('请输入私钥内容')).toBeInTheDocument()
  })

  it('测试连接：校验不通过时阻断调用并提示', async () => {
    const { testSSHConnection } = await import('../../../api/pipelines')
    withClient(<PropertiesPanel selected={sshNode({ host: 'bad host!', username: 'root', password: 'x' })} onChange={vi.fn()} />)
    fireEvent.click(screen.getByTestId('prop-ssh-test'))
    expect(await screen.findByText('请先修正表单校验错误')).toBeInTheDocument()
    expect(testSSHConnection).not.toHaveBeenCalled()
    expect(screen.getByText('主机需为合法域名或 IPv4')).toBeInTheDocument()
  })

  it('测试连接：合法配置调用接口并提示成功', async () => {
    const { testSSHConnection } = await import('../../../api/pipelines')
    vi.mocked(testSSHConnection).mockResolvedValueOnce({ success: true })
    withClient(
      <PropertiesPanel
        selected={sshNode({ host: '192.168.1.10', port: '2222', username: 'root', auth_type: 'password', password: 'secret' })}
        onChange={vi.fn()}
      />,
    )
    fireEvent.click(screen.getByTestId('prop-ssh-test'))
    await waitFor(() =>
      expect(testSSHConnection).toHaveBeenCalledWith(
        expect.objectContaining({ host: '192.168.1.10', port: '2222', username: 'root', auth_type: 'password', password: 'secret' }),
      ),
    )
    expect(await screen.findByText('SSH 连接成功')).toBeInTheDocument()
  })

  it('测试连接：接口失败展示后端原因', async () => {
    const { testSSHConnection } = await import('../../../api/pipelines')
    vi.mocked(testSSHConnection).mockRejectedValueOnce(new Error('boom'))
    withClient(<PropertiesPanel selected={sshNode({ host: '192.168.1.10', username: 'root', password: 'x' })} onChange={vi.fn()} />)
    fireEvent.click(screen.getByTestId('prop-ssh-test'))
    expect(await screen.findByText('连接测试失败：请求失败，请稍后重试')).toBeInTheDocument()
  })

  it('ssh_deploy 表单按 连接/认证/部署目标 分组折叠', () => {
    withClient(
      <PropertiesPanel
        selected={sshNode({ host: '192.168.1.10', username: 'root', password: 'x', image: 'app:v1', container_name: 'app', ports: '8080:80' })}
        onChange={vi.fn()}
      />,
    )
    expect(screen.getByText('连接')).toBeInTheDocument()
    expect(screen.getByText('认证')).toBeInTheDocument()
    expect(screen.getByText('部署目标')).toBeInTheDocument()
    // 默认全展开：字段直接可见
    expect(screen.getByTestId('prop-ssh-host')).toBeInTheDocument()
    expect(screen.getByTestId('prop-ssh-password')).toBeInTheDocument()
    expect(screen.getByTestId('prop-ssh-ports')).toBeInTheDocument()
  })

  it('凭证已填时显示「已配置」掩码标记，清空后消失', () => {
    const props = (password: string) => (
      <PropertiesPanel selected={sshNode({ host: 'h1', username: 'root', password })} onChange={vi.fn()} />
    )
    const { rerender } = withClient(props('secret'))
    expect(screen.getByTestId('prop-ssh-cred-configured')).toBeInTheDocument()
    rerender(props(''))
    expect(screen.queryByTestId('prop-ssh-cred-configured')).not.toBeInTheDocument()
  })

  it('凭证为空时不显示已配置标记', () => {
    withClient(<PropertiesPanel selected={sshNode({ host: 'h1', username: 'root', password: '' })} onChange={vi.fn()} />)
    expect(screen.queryByTestId('prop-ssh-cred-configured')).not.toBeInTheDocument()
  })
})

describe('PropertiesPanel 节点配置真实校验（非 ssh 节点）', () => {
  it('notify 缺 Webhook/消息时显示待完善数量与问题列表，补齐后恢复已配置', () => {
    const { rerender } = withClient(
      <PropertiesPanel
        selected={node({ nodeName: 'notify-1', nodeType: 'notify', config: { webhook_url: '', message: '', format: 'wecom' } })}
        onChange={vi.fn()}
      />,
    )
    expect(screen.getByTestId('prop-config-pill')).toHaveTextContent('待完善 2 项')
    const issues = screen.getByTestId('prop-config-issues')
    expect(issues.textContent).toContain('Webhook URL：请填写 Webhook URL')
    expect(issues.textContent).toContain('消息内容：请填写消息内容')

    rerender(
      <PropertiesPanel
        selected={node({ nodeName: 'notify-1', nodeType: 'notify', config: { webhook_url: 'https://hook.example.com/x', message: '完成', format: 'wecom' } })}
        onChange={vi.fn()}
      />,
    )
    expect(screen.getByTestId('prop-config-pill')).toHaveTextContent('已配置')
    expect(screen.queryByTestId('prop-config-issues')).not.toBeInTheDocument()
  })

  it('shell 缺脚本、argocd 缺环境、approval 缺审批人时均提示待完善', () => {
    const { rerender } = withClient(<PropertiesPanel selected={node({ config: {} })} onChange={vi.fn()} />)
    expect(screen.getByTestId('prop-config-pill')).toHaveTextContent('待完善 1 项')
    expect(screen.getByTestId('prop-config-issues').textContent).toContain('脚本：请填写脚本')

    rerender(
      <PropertiesPanel
        selected={node({ nodeName: 'deploy-1', nodeType: 'argocd_deploy', config: { app_name: 'demo', env_name: '' } })}
        onChange={vi.fn()}
      />,
    )
    expect(screen.getByTestId('prop-config-issues').textContent).toContain('目标环境：请填写目标环境')

    rerender(
      <PropertiesPanel
        selected={node({ nodeName: 'approval-1', nodeType: 'approval', config: { approvers: '' } })}
        onChange={vi.fn()}
      />,
    )
    expect(screen.getByTestId('prop-config-issues').textContent).toContain('审批人：请选择审批人')
  })

  it('argocd 写死目标应用/环境时按写死值参与校验，不误报缺目标', () => {
    withClient(
      <PropertiesPanel
        selected={node({ nodeName: 'deploy-1', nodeType: 'argocd_deploy', config: {} })}
        onChange={vi.fn()}
        fixedAppName="office-bpm"
        fixedEnvName="uat"
      />,
    )
    expect(screen.getByTestId('prop-config-pill')).toHaveTextContent('已配置')
    expect(screen.queryByTestId('prop-config-issues')).not.toBeInTheDocument()
  })
})
