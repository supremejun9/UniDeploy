import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Alert, Button, Collapse, Form, Input, Select, Tag, message } from 'antd'
import { testSSHConnection } from '../../../api/pipelines'
import { listDeployHostOptions } from '../../../api/settings'
import { extractErrorMessage } from '../../../api/client'
import VariableInsertButton from './VariableInsertButton'
import type { UpstreamVarItem } from './upstreamVariables'
import { sshFieldErrors } from './nodeValidation'

interface SshDeployPropertiesFormProps {
  nodeId: string
  config: Record<string, unknown>
  fixedEnvId?: string
  availableVars?: UpstreamVarItem[]
  str: (key: string) => string
  setConfig: (key: string, value: unknown) => void
  onPatchConfig: (patch: Record<string, unknown>) => void
}

/** ssh_deploy 节点专属属性表单：主机池/手填连接、认证凭证与 docker_run/compose 部署参数 */
export default function SshDeployPropertiesForm({
  nodeId,
  config,
  fixedEnvId,
  availableVars,
  str,
  setConfig,
  onPatchConfig,
}: SshDeployPropertiesFormProps) {
  const [sshTesting, setSshTesting] = useState(false)
  const [sshTouched, setSshTouched] = useState<Record<string, boolean>>({})

  useEffect(() => {
    setSshTouched({})
  }, [nodeId])

  const deployHostsQuery = useQuery({
    queryKey: ['deploy-host-options', fixedEnvId ?? ''],
    queryFn: () => listDeployHostOptions(fixedEnvId),
    staleTime: 30_000,
    retry: false,
  })
  const deployHostOptions = (deployHostsQuery.data ?? []).map((h) => ({
    value: h.id,
    label: `${h.name} (${h.username}@${h.host}:${h.port})`,
  }))

  const sshErrors = sshFieldErrors(config)
  const sshItemProps = (key: string) =>
    sshTouched[key] && sshErrors[key]
      ? ({ validateStatus: 'error' as const, help: sshErrors[key] } as const)
      : {}
  const touchSsh = (key: string) => setSshTouched((t) => ({ ...t, [key]: true }))
  const sshCredConfigured =
    ((str('auth_type') || 'password') === 'password' ? str('password') : str('private_key')).trim().length > 0

  const hostIds = Array.isArray(config.host_ids)
    ? config.host_ids.filter((x): x is string => typeof x === 'string')
    : []
  const usesHostPool = hostIds.length > 0
  const deployMode = str('deploy_mode') || 'docker_run'
  const transport = str('transport') || (usesHostPool ? 'direct' : 'job')
  const composeSource = str('compose_source') || 'inline'

  return (
    <Collapse
      size="small"
      defaultActiveKey={['conn', 'auth', 'target']}
      items={[
        {
          key: 'conn',
          label: '连接',
          children: (
            <>
              <Form.Item
                label="目标主机（推荐 · 主机池）"
                style={{ marginBottom: 10 }}
                extra={
                  usesHostPool
                    ? `已选 ${hostIds.length} 台主机，将自动复用主机池 SSH 凭证并按串行滚动部署`
                    : '留空则使用下方手动填写的单主机连接信息（兼容模式）'
                }
              >
                <Select
                  mode="multiple"
                  allowClear
                  showSearch
                  optionFilterProp="label"
                  data-testid="prop-ssh-host-ids"
                  placeholder="选择部署主机（来自系统设置 → 部署资源）"
                  loading={deployHostsQuery.isLoading}
                  value={hostIds}
                  options={deployHostOptions}
                  onChange={(vals) => {
                    const patch: Record<string, unknown> = { host_ids: vals }
                    if (vals.length > 0 && !str('transport')) {
                      patch.transport = 'direct'
                    }
                    onPatchConfig(patch)
                  }}
                />
              </Form.Item>
              <Form.Item label="执行通道" style={{ marginBottom: 10 }}>
                <Select
                  data-testid="prop-ssh-transport"
                  value={transport}
                  options={[
                    { value: 'direct', label: '后端直连 SSH（推荐 · 免 Pod 冷启动）' },
                    { value: 'job', label: '集群内 Job 跳板（目标机仅 K8s 可达时）' },
                  ]}
                  onChange={(v) => setConfig('transport', v)}
                  style={{ width: '100%' }}
                />
              </Form.Item>
              {!usesHostPool && (
                <>
                  <Form.Item label="主机 IP" required style={{ marginBottom: 10 }} {...sshItemProps('host')}>
                    <Input
                      data-testid="prop-ssh-host"
                      placeholder="192.168.1.10 或 deploy.example.com"
                      value={str('host')}
                      onChange={(e) => setConfig('host', e.target.value)}
                      onBlur={() => touchSsh('host')}
                    />
                  </Form.Item>
                  <Form.Item label="SSH 端口" style={{ marginBottom: 10 }} {...sshItemProps('port')}>
                    <Input
                      data-testid="prop-ssh-port"
                      placeholder="22"
                      value={str('port')}
                      onChange={(e) => setConfig('port', e.target.value)}
                      onBlur={() => touchSsh('port')}
                    />
                  </Form.Item>
                  <Form.Item label="用户名" required style={{ marginBottom: 10 }} {...sshItemProps('username')}>
                    <Input
                      data-testid="prop-ssh-username"
                      placeholder="root"
                      value={str('username')}
                      onChange={(e) => setConfig('username', e.target.value)}
                      onBlur={() => touchSsh('username')}
                    />
                  </Form.Item>
                  <Form.Item style={{ marginBottom: 10 }}>
                    <Button
                      data-testid="prop-ssh-test"
                      size="small"
                      loading={sshTesting}
                      onClick={async () => {
                        const errs = sshFieldErrors(config)
                        const keys = Object.keys(errs)
                        if (keys.length > 0) {
                          setSshTouched(Object.fromEntries(keys.map((k) => [k, true])))
                          message.warning('请先修正表单校验错误')
                          return
                        }
                        setSshTesting(true)
                        try {
                          await testSSHConnection({
                            host: str('host'),
                            ...(str('port') ? { port: str('port') } : {}),
                            username: str('username'),
                            auth_type: str('auth_type') || 'password',
                            ...((str('auth_type') || 'password') === 'password'
                              ? { password: str('password') }
                              : { private_key: str('private_key') }),
                            ...(str('known_hosts') ? { known_hosts: str('known_hosts') } : {}),
                          })
                          message.success('SSH 连接成功')
                        } catch (err) {
                          message.error(`连接测试失败：${extractErrorMessage(err)}`)
                        } finally {
                          setSshTesting(false)
                        }
                      }}
                    >
                      测试连接
                    </Button>
                  </Form.Item>
                </>
              )}
            </>
          ),
        },
        {
          key: 'auth',
          label: (
            <span>
              认证
              {(usesHostPool || sshCredConfigured) && (
                <Tag
                  color="success"
                  data-testid="prop-ssh-cred-configured"
                  style={{ marginLeft: 8, fontSize: 11, lineHeight: '16px', padding: '0 6px', marginRight: 0 }}
                >
                  {usesHostPool ? '托管凭证' : '已配置'}
                </Tag>
              )}
            </span>
          ),
          children: usesHostPool ? (
            <Alert
              type="info"
              showIcon
              message="SSH 凭证由主机池集中托管（AES 加密存储），如需调整请前往「系统设置 → 部署资源 → 部署主机」。"
            />
          ) : (
            <>
              <Form.Item label="认证方式" required style={{ marginBottom: 10 }}>
                <Select
                  data-testid="prop-ssh-auth-type"
                  value={str('auth_type') || 'password'}
                  options={[
                    { value: 'password', label: '密码' },
                    { value: 'private_key', label: '私钥' },
                  ]}
                  onChange={(v) => setConfig('auth_type', v)}
                  style={{ width: '100%' }}
                />
              </Form.Item>
              {(str('auth_type') || 'password') === 'password' ? (
                <Form.Item label="密码" required style={{ marginBottom: 10 }} {...sshItemProps('password')}>
                  <Input.Password
                    data-testid="prop-ssh-password"
                    placeholder="目标机登录密码（经 K8s Secret 挂载，不落日志）"
                    value={str('password')}
                    onChange={(e) => setConfig('password', e.target.value)}
                    onBlur={() => touchSsh('password')}
                  />
                </Form.Item>
              ) : (
                <Form.Item label="私钥内容" required style={{ marginBottom: 10 }} {...sshItemProps('private_key')}>
                  <Input.TextArea
                    data-testid="prop-ssh-private-key"
                    rows={5}
                    placeholder={'-----BEGIN OPENSSH PRIVATE KEY-----\n…\n-----END OPENSSH PRIVATE KEY-----'}
                    value={str('private_key')}
                    onChange={(e) => setConfig('private_key', e.target.value)}
                    onBlur={() => touchSsh('private_key')}
                  />
                </Form.Item>
              )}
            </>
          ),
        },
        {
          key: 'target',
          label: '部署目标',
          children: (
            <>
              <Form.Item label="部署方式" style={{ marginBottom: 10 }}>
                <Select
                  data-testid="prop-ssh-deploy-mode"
                  value={deployMode}
                  options={[
                    { value: 'docker_run', label: '单容器（docker run）' },
                    { value: 'docker_compose', label: '多容器编排（docker compose）' },
                  ]}
                  onChange={(v) => setConfig('deploy_mode', v)}
                  style={{ width: '100%' }}
                />
              </Form.Item>
              <Form.Item
                label={
                  <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
                    <span>{deployMode === 'docker_compose' ? '镜像地址（注入 .env 的 IMAGE_REF）' : '镜像地址'}</span>
                    <VariableInsertButton
                      vars={availableVars}
                      testId="insert-var-ssh-image"
                      onInsert={(token) => setConfig('image', token)}
                    />
                  </span>
                }
                required={deployMode === 'docker_run'}
                style={{ marginBottom: 10 }}
              >
                <Input
                  data-testid="prop-ssh-image"
                  placeholder="harbor.local/dist/app:v1 或 ${IMAGE_REF}"
                  value={str('image')}
                  onChange={(e) => setConfig('image', e.target.value)}
                />
              </Form.Item>
              {deployMode === 'docker_run' ? (
                <>
                  <Form.Item label="容器名" required style={{ marginBottom: 10 }}>
                    <Input
                      data-testid="prop-ssh-container"
                      placeholder="my-app"
                      value={str('container_name')}
                      onChange={(e) => setConfig('container_name', e.target.value)}
                    />
                  </Form.Item>
                  <Form.Item label="端口映射" required={!usesHostPool} style={{ marginBottom: 10 }}>
                    <Input
                      data-testid="prop-ssh-ports"
                      placeholder="8080:80（空格分隔多条，后台服务可留空）"
                      value={str('ports')}
                      onChange={(e) => setConfig('ports', e.target.value)}
                    />
                  </Form.Item>
                  <Form.Item label="重启策略" style={{ marginBottom: 10 }}>
                    <Select
                      allowClear
                      placeholder="默认 unless-stopped"
                      value={str('restart_policy') || undefined}
                      options={[
                        { value: 'unless-stopped', label: 'unless-stopped（推荐）' },
                        { value: 'always', label: 'always' },
                        { value: 'on-failure', label: 'on-failure' },
                        { value: 'no', label: 'no' },
                      ]}
                      onChange={(v) => setConfig('restart_policy', v ?? '')}
                      style={{ width: '100%' }}
                    />
                  </Form.Item>
                  <Form.Item label="Docker 网络（可选）" style={{ marginBottom: 10 }}>
                    <Input
                      placeholder="例如：app-net"
                      value={str('network')}
                      onChange={(e) => setConfig('network', e.target.value)}
                    />
                  </Form.Item>
                  <Form.Item label="卷挂载（每行一条 /宿主:/容器[:ro]）" style={{ marginBottom: 10 }}>
                    <Input.TextArea
                      rows={2}
                      placeholder={'/data/logs:/app/logs\n/etc/localtime:/etc/localtime:ro'}
                      value={str('volumes')}
                      onChange={(e) => setConfig('volumes', e.target.value)}
                    />
                  </Form.Item>
                </>
              ) : (
                <>
                  <Form.Item label="Compose 项目名" required style={{ marginBottom: 10 }}>
                    <Input
                      data-testid="prop-ssh-compose-project"
                      placeholder="例如：order-prod（小写字母、数字、-、_）"
                      value={str('project_name')}
                      onChange={(e) => setConfig('project_name', e.target.value)}
                    />
                  </Form.Item>
                  <Form.Item label="仅更新指定服务（可选）" style={{ marginBottom: 10 }}>
                    <Input
                      placeholder="留空更新全部服务，如 web"
                      value={str('service_name')}
                      onChange={(e) => setConfig('service_name', e.target.value)}
                    />
                  </Form.Item>
                  <Form.Item label="Compose 文件来源" style={{ marginBottom: 10 }}>
                    <Select
                      value={composeSource}
                      options={[
                        { value: 'inline', label: '在线编辑 docker-compose.yml' },
                        { value: 'remote_path', label: '目标机已有路径' },
                      ]}
                      onChange={(v) => setConfig('compose_source', v)}
                      style={{ width: '100%' }}
                    />
                  </Form.Item>
                  {composeSource === 'remote_path' ? (
                    <Form.Item label="目标机 Compose 文件路径" required style={{ marginBottom: 10 }}>
                      <Input
                        placeholder="/opt/apps/my-app/docker-compose.yml"
                        value={str('compose_path')}
                        onChange={(e) => setConfig('compose_path', e.target.value)}
                      />
                    </Form.Item>
                  ) : (
                    <Form.Item label="docker-compose.yml 内容" required style={{ marginBottom: 10 }}>
                      <Input.TextArea
                        rows={6}
                        placeholder={'services:\n  app:\n    image: ${IMAGE_REF}\n    restart: unless-stopped\n    ports:\n      - "8080:80"'}
                        value={str('compose_content')}
                        onChange={(e) => setConfig('compose_content', e.target.value)}
                      />
                    </Form.Item>
                  )}
                </>
              )}
              <Form.Item label="环境变量（每行一条 KEY=VALUE，支持 ${VAR}）" style={{ marginBottom: 4 }}>
                <Input.TextArea
                  rows={3}
                  placeholder={'SPRING_PROFILES_ACTIVE=prod\nTZ=Asia/Shanghai'}
                  value={str('env_vars')}
                  onChange={(e) => setConfig('env_vars', e.target.value)}
                />
              </Form.Item>
            </>
          ),
        },
      ]}
    />
  )
}
