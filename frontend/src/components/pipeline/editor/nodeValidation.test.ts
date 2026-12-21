import { describe, expect, it } from 'vitest'
import { nodeConfigErrors, sshFieldErrors, validateEditorNodes } from './nodeValidation'

const fields = (type: Parameters<typeof nodeConfigErrors>[0], config: Record<string, unknown>) =>
  nodeConfigErrors(type, config).map((i) => i.field)

const messages = (type: Parameters<typeof nodeConfigErrors>[0], config: Record<string, unknown>) =>
  nodeConfigErrors(type, config).map((i) => i.message)

const validSSH = {
  host: '192.168.1.10',
  port: '22',
  username: 'root',
  auth_type: 'password',
  password: 'secret',
  image: '${IMAGE_REF}',
  container_name: 'my-app',
  ports: '8080:80 443:443/udp',
}

describe('nodeConfigErrors 按后端执行器约束校验节点配置', () => {
  it('shell：脚本必填，镜像可留空', () => {
    expect(fields('shell', {})).toEqual(['script'])
    expect(messages('shell', { image: 'alpine:3.20', script: '  ' })).toEqual(['请填写脚本'])
    expect(nodeConfigErrors('shell', { image: 'alpine:3.20', script: 'echo hi' })).toEqual([])
  })

  it('shell 通知变体：Webhook 与消息必填，补齐后按生成的脚本判定', () => {
    expect(fields('shell', { preset: 'notify' })).toEqual(['webhook_url', 'message'])
    expect(fields('shell', { preset: 'notify', webhook_url: 'https://hook', message: 'hi' })).toEqual(['script'])
    expect(
      nodeConfigErrors('shell', {
        preset: 'notify',
        webhook_url: 'https://hook',
        message: 'hi',
        script: 'curl ...',
      }),
    ).toEqual([])
  })

  it('notify：webhook/message 必填并校验格式白名单', () => {
    expect(fields('notify', {})).toEqual(['webhook_url', 'message'])
    expect(fields('notify', { webhook_url: 'https://hook', message: 'ok', format: 'sms' })).toEqual(['format'])
    expect(nodeConfigErrors('notify', { webhook_url: 'https://hook', message: 'ok', format: 'feishu' })).toEqual([])
  })

  it('approval：审批人必填（空白逗号不算），时限正整数', () => {
    expect(fields('approval', { approvers: ' , ' })).toEqual(['approvers'])
    expect(fields('approval', { approvers: 'alice', timeout_hours: '0' })).toEqual(['timeout_hours'])
    expect(fields('approval', { approvers: 'alice', timeout_hours: 'abc' })).toEqual(['timeout_hours'])
    expect(nodeConfigErrors('approval', { approvers: 'alice, ops', timeout_hours: '48' })).toEqual([])
  })

  it('git_clone：无必填项，校验 ref 白名单与 depth 范围', () => {
    expect(nodeConfigErrors('git_clone', {})).toEqual([])
    expect(fields('git_clone', { git_ref: 'bad ref!' })).toEqual(['git_ref'])
    expect(fields('git_clone', { depth: '0' })).toEqual(['depth'])
    expect(fields('git_clone', { depth: '1001' })).toEqual(['depth'])
    expect(nodeConfigErrors('git_clone', { git_ref: 'release/1.0', depth: '5' })).toEqual([])
  })

  it('buildkit：无必填项，source 仅允许 git/upstream，context_dir 拒绝 .. 路径穿越', () => {
    expect(nodeConfigErrors('buildkit', {})).toEqual([])
    expect(fields('buildkit', { source: 'upstream', context_dir: 'services/api' })).toEqual([])
    expect(fields('buildkit', { source: 'svn' })).toEqual(['source'])
    expect(fields('buildkit', { context_dir: '../etc' })).toEqual(['context_dir'])
  })

  it('argocd_deploy：目标应用/环境必填，等待超时与 force 布尔校验', () => {
    expect(fields('argocd_deploy', {})).toEqual(['app_name', 'env_name'])
    expect(fields('argocd_deploy', { app_name: 'a', env_name: 'prod', wait_timeout_hours: '-1' })).toEqual(['wait_timeout_hours'])
    expect(fields('argocd_deploy', { app_name: 'a', env_name: 'prod', force: 'yes' })).toEqual(['force'])
    expect(
      nodeConfigErrors('argocd_deploy', { app_name: 'a', env_name: 'prod', wait_timeout_hours: '0', force: 'true' }),
    ).toEqual([])
  })

  it('ssh_deploy：连接/凭证走既有 sshFieldErrors，部署目标与类型/端口映射真实校验', () => {
    expect(nodeConfigErrors('ssh_deploy', validSSH)).toEqual([])
    const missing = nodeConfigErrors('ssh_deploy', {})
    expect(missing.map((i) => i.field)).toEqual([
      'host',
      'username',
      'password',
      'auth_type',
      'image',
      'container_name',
      'ports',
    ])
    // 变量占位符允许出现在镜像地址中（后端先展开再校验字符集）
    expect(fields('ssh_deploy', { ...validSSH, image: 'harbor.local/app:${TAG}' })).toEqual([])
    expect(fields('ssh_deploy', { ...validSSH, image: 'app:v1; rm -rf /' })).toEqual(['image'])
    expect(fields('ssh_deploy', { ...validSSH, container_name: 'app;reboot' })).toEqual(['container_name'])
    expect(fields('ssh_deploy', { ...validSSH, ports: '' })).toEqual(['ports'])
    expect(fields('ssh_deploy', { ...validSSH, ports: '8080:80;reboot' })).toEqual(['ports'])
    expect(fields('ssh_deploy', { ...validSSH, ports: '70000:80' })).toEqual(['ports'])
    expect(fields('ssh_deploy', { ...validSSH, auth_type: 'token' })).toEqual(['auth_type'])
  })

  it('sshFieldErrors 仍只校验连接/凭证字段（测试连接不被部署目标阻断）', () => {
    expect(sshFieldErrors({ host: 'h1', username: 'root', password: 'x' })).toEqual({})
  })

  it('validateEditorNodes 汇总多节点问题并带节点名', () => {
    const issues = validateEditorNodes([
      { nodeName: 'shell-1', nodeType: 'shell', config: {} },
      { nodeName: 'deploy-1', nodeType: 'argocd_deploy', config: { app_name: 'demo' } },
      { nodeName: 'ok-1', nodeType: 'buildkit', config: {} },
    ])
    expect(issues).toEqual([
      { nodeName: 'shell-1', field: 'script', label: '脚本', message: '请填写脚本' },
      { nodeName: 'deploy-1', field: 'env_name', label: '目标环境', message: '请填写目标环境' },
    ])
  })
})
