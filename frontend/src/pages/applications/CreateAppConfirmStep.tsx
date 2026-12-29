import { Form, Input, Select } from 'antd'

const itemStyle = { marginBottom: 14 } as const

interface CreateAppConfirmStepProps {
  isHostEnv: boolean
  name?: string
  environmentName: string
  namespace?: string
  isNewNamespace?: boolean
  gitRepo?: string
  imageAddress: string
  dockerfileSummary: string
  resourceSummary?: string
  serviceSummary?: string
  createService?: boolean
  createIngress?: boolean
  deployHostOptions: { value: string; label: string }[]
  deployHostsFetching: boolean
}

/** 新建应用向导步骤 3：Docker 主机目标参数（按需）与核对摘要 */
export default function CreateAppConfirmStep({
  isHostEnv,
  name,
  environmentName,
  namespace,
  isNewNamespace,
  gitRepo,
  imageAddress,
  dockerfileSummary,
  resourceSummary,
  serviceSummary,
  createService,
  createIngress,
  deployHostOptions,
  deployHostsFetching,
}: CreateAppConfirmStepProps) {
  return (
    <>
      {isHostEnv && (
        <div className="ud-wz-summary" style={{ marginBottom: 14 }}>
          <div className="ud-wz-summary-head">
            <h3>目标服务器与运行参数</h3>
            <span className="pill">自动写入 ssh_deploy</span>
          </div>
          <div className="ud-wz-grid" style={{ marginTop: 10 }}>
            <Form.Item
              name="host_ids"
              label="目标部署主机（可选）"
              style={{ ...itemStyle, gridColumn: '1 / -1' }}
              extra="留空则默认自动绑定当前主机环境标签匹配的全部服务器"
            >
              <Select
                mode="multiple"
                allowClear
                showSearch
                optionFilterProp="label"
                loading={deployHostsFetching}
                placeholder="默认全选当前环境主机，也可指定其中几台"
                options={deployHostOptions}
              />
            </Form.Item>
            <Form.Item
              name="host_ports"
              label="端口映射（可选）"
              style={itemStyle}
              extra="宿主机端口:容器端口，多条空格分隔"
            >
              <Input placeholder="如 8080:8080" />
            </Form.Item>
            <Form.Item name="host_restart_policy" label="重启策略" style={itemStyle}>
              <Select
                options={[
                  { value: 'unless-stopped', label: 'unless-stopped（推荐）' },
                  { value: 'always', label: 'always' },
                  { value: 'on-failure', label: 'on-failure' },
                  { value: 'no', label: 'no' },
                ]}
              />
            </Form.Item>
            <Form.Item
              name="host_env_vars"
              label="环境变量（可选，每行一条 KEY=VALUE）"
              style={{ ...itemStyle, gridColumn: '1 / -1', marginBottom: 0 }}
            >
              <Input.TextArea
                rows={2}
                placeholder={'JAVA_OPTS=-Xms512m -Xmx1024m\nSPRING_OPTS=-Dspring.profiles.active=prod'}
              />
            </Form.Item>
          </div>
        </div>
      )}
      <div className="ud-wz-summary">
        <div className="ud-wz-summary-head">
          <h3>核对信息</h3>
          <span className="pill">将创建 1 个应用</span>
        </div>
        <dl className="ud-wz-sum-grid">
          <dt>应用名称</dt>
          <dd><b>{name || '—'}</b></dd>
          <dt>{isHostEnv ? '部署环境（Docker 主机）' : '环境 / 命名空间'}</dt>
          <dd>
            {isHostEnv
              ? environmentName || '—'
              : `${environmentName || '—'} / ${namespace || '—'}${isNewNamespace ? '（首次部署自动创建）' : ''}`}
          </dd>
          <dt>源码仓库</dt>
          <dd className="mono">{gitRepo || '—'}</dd>
          <dt>镜像地址</dt>
          <dd className="mono">{imageAddress || '构建时按环境注入'}</dd>
          <dt>Dockerfile</dt>
          <dd className="mono">{dockerfileSummary}</dd>
          {!isHostEnv && resourceSummary && (
            <>
              <dt>初始资源规格</dt>
              <dd className="mono">{resourceSummary}</dd>
            </>
          )}
          {!isHostEnv && serviceSummary && (
            <>
              <dt>服务端口配置</dt>
              <dd className="mono">{serviceSummary}</dd>
            </>
          )}
        </dl>
      </div>
      <div className="ud-wz-summary">
        <div className="ud-wz-summary-head">
          <h3>创建后自动完成</h3>
        </div>
        <ul className="ud-wz-auto">
          {isHostEnv ? (
            <>
              <li>
                <span className="ck" aria-hidden>✓</span>
                <div>
                  为 <span className="mono">{environmentName || '所选主机环境'}</span> 自动生成完整 3 节点流水线（
                  <span className="mono">git_clone → buildkit → ssh_deploy</span>）
                </div>
              </li>
              <li>
                <span className="ck" aria-hidden>✓</span>
                <div>
                  自动关联目标部署主机与镜像 <span className="mono">${'{IMAGE_REF}'}</span>，创建完成即可一键发起编译并部署
                </div>
              </li>
            </>
          ) : (
            <>
              <li>
                <span className="ck" aria-hidden>✓</span>
                <div>
                  在 GitOps 仓库生成原生 Kustomize 目录{' '}
                  <span className="mono">
                    envs/{environmentName || '环境'}/{name || '应用名'}/
                    {createService
                      ? createIngress
                        ? '{deployment.yaml, service.yaml, ingress.yaml, kustomization.yaml}'
                        : '{deployment.yaml, service.yaml, kustomization.yaml}'
                      : '{deployment.yaml, kustomization.yaml}'}
                  </span>
                </div>
              </li>
              <li>
                <span className="ck" aria-hidden>✓</span>
                <div>
                  为 {environmentName || '所选环境'} 登记环境绑定，首次部署时自动创建 ArgoCD Application
                  {isNewNamespace ? ' 及目标 Namespace' : ''}
                </div>
              </li>
            </>
          )}
          <li>
            <span className="ck" aria-hidden>✓</span>
            <div>写入镜像凭证与构建配置，可在「构建配置」中按环境调整</div>
          </li>
        </ul>
      </div>
    </>
  )
}
