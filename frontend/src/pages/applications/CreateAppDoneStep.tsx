import { Button } from 'antd'
import type { Application } from '../../types/application'

interface CreateAppDoneStepProps {
  created: Application | null
  name?: string
  environmentId?: string
  environmentName: string
  imageAddress: string
  isHostEnv: boolean
  createService?: boolean
  canEdit: boolean
  canConfigurePipeline: boolean
  canDeploy: boolean
  onNavigate: (path: string) => void
}

/** 新建应用向导步骤 4：创建成功结果与下一步快捷动作 */
export default function CreateAppDoneStep({
  created,
  name,
  environmentId,
  environmentName,
  imageAddress,
  isHostEnv,
  createService,
  canEdit,
  canConfigurePipeline,
  canDeploy,
  onNavigate,
}: CreateAppDoneStepProps) {
  return (
    <>
      <div className="ud-wz-done-hero">
        <div className="ud-wz-done-icon" aria-hidden>✓</div>
        <h3>{created?.name ?? name} 已创建</h3>
        <p>
          {isHostEnv
            ? `已登记到 Docker 主机环境 ${environmentName || '所选环境'}，并初始化 DAG 流水线`
            : `已登记到 ${environmentName || '所选环境'}，并生成原生 Kustomize 部署清单`}
        </p>
      </div>
      <div className="ud-wz-grid" style={{ marginTop: 14 }}>
        <div className="ud-wz-summary" style={{ margin: 0 }}>
          <div className="ud-wz-summary-head">
            <h3>应用</h3>
            <span className="pill ok">已登记</span>
          </div>
          <div className="ud-wz-kv"><dt>标识</dt><dd>{environmentName || '—'} / {created?.name ?? name}</dd></div>
          <div className="ud-wz-kv"><dt>镜像</dt><dd className="mono">{imageAddress || '构建时按环境注入'}</dd></div>
        </div>
        <div className="ud-wz-summary" style={{ margin: 0 }}>
          <div className="ud-wz-summary-head">
            <h3>{isHostEnv ? '流水线与部署' : '生成文件'}</h3>
            <span className="pill">{isHostEnv ? '已就绪' : '未部署'}</span>
          </div>
          {isHostEnv ? (
            <>
              <div className="ud-wz-kv">
                <dt>默认流水线</dt>
                <dd className="mono">git_clone → buildkit → ssh_deploy</dd>
              </div>
              <div className="ud-wz-kv">
                <dt>部署方式</dt>
                <dd>SSH 直连 Docker 主机滚动替换</dd>
              </div>
            </>
          ) : (
            <>
              <div className="ud-wz-kv">
                <dt>配置目录</dt>
                <dd className="mono">
                  envs/{environmentName || '环境'}/{created?.name ?? name}/
                  {createService
                    ? '{deployment.yaml, service.yaml, kustomization.yaml}'
                    : '{deployment.yaml, kustomization.yaml}'}
                </dd>
              </div>
              <div className="ud-wz-kv"><dt>ArgoCD</dt><dd>首次部署时创建</dd></div>
            </>
          )}
        </div>
      </div>
      <div className="ud-wz-infobar" style={{ marginTop: 12 }}>
        {canConfigurePipeline
          ? '下一步：配置并触发首次流水线构建，或在「构建配置 / 部署配置」中调整参数；也可以先邀请成员。'
          : canDeploy
            ? '下一步：邀请团队成员、调整构建配置，或在镜像就绪后前往部署控制台发布。'
            : '下一步：邀请团队成员或在应用详情中查看配置与状态。'}
      </div>
      <div className="ud-wz-done-actions">
        <Button onClick={() => created && onNavigate(`/applications/${created.id}?tab=members`)}>
          邀请成员
        </Button>
        {canEdit && (
          <Button onClick={() => created && onNavigate(`/applications/${created.id}?tab=buildconf`)}>
            编辑构建配置
          </Button>
        )}
        <Button
          type={!canConfigurePipeline && !canDeploy ? 'primary' : 'default'}
          onClick={() => created && onNavigate(`/applications/${created.id}`)}
        >
          查看应用详情
        </Button>
        {!isHostEnv && canDeploy && (
          <Button
            type={!canConfigurePipeline ? 'primary' : 'default'}
            onClick={() => {
              if (!created) return
              const sp = new URLSearchParams({ application: created.id })
              if (environmentId) sp.set('env', environmentId)
              onNavigate(`/deployments?${sp.toString()}`)
            }}
          >
            前往部署
          </Button>
        )}
        {isHostEnv ? (
          <Button
            type="primary"
            onClick={() => created && onNavigate(`/applications/${created.id}?deploy=1`)}
          >
            立即发起部署
          </Button>
        ) : (
          canConfigurePipeline && (
            <Button type="primary" onClick={() => created && onNavigate(`/applications/${created.id}?tab=pipeline`)}>
              去配置流水线
            </Button>
          )
        )}
      </div>
    </>
  )
}
