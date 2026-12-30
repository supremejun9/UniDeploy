import { describe, expect, it } from 'vitest'
import {
  NODE_STATUS_STYLE,
  NODE_TYPE_META,
  PALETTE_GROUPS,
  PALETTE_ITEM_MAP,
  buildNotifyScript,
  makeDagEdge,
  metaOfNode,
  nextNodeName,
  nodeSummary,
  shellQuote,
  specOfItemType,
  specOfNodeType,
} from './dagMeta'
import { pipelineNodeTypes, pipelineStatus } from '../../theme/tokens'
import type { PipelineNodeRunStatus, PipelineNodeType } from '../../types/pipeline'

describe('nextNodeName', () => {
  it('按前缀递增编号', () => {
    expect(nextNodeName([], 'shell')).toBe('shell-1')
    expect(nextNodeName(['shell-1', 'buildkit-1'], 'shell')).toBe('shell-2')
    expect(nextNodeName(['shell-3', 'shell-7'], 'shell')).toBe('shell-8')
  })

  it('变体使用各自前缀且计数互不混淆', () => {
    expect(nextNodeName(['shell-1', 'shell-2'], 'notify')).toBe('notify-1')
    expect(nextNodeName(['test-4'], 'test')).toBe('test-5')
  })

  it('非匹配命名的节点不影响编号', () => {
    expect(nextNodeName(['build', 'shell-x', 'shellfoo'], 'shell')).toBe('shell-1')
  })
})

describe('节点库分类', () => {
  it('四个分类：基础任务/构建与测试/安全与质量 (DevSecOps)/部署，条目 key 唯一', () => {
    expect(PALETTE_GROUPS.map((g) => g.title)).toEqual([
      '基础任务',
      '构建与测试',
      '安全与质量 (DevSecOps)',
      '部署',
    ])
    const keys = PALETTE_GROUPS.flatMap((g) => g.items).map((i) => i.key)
    expect(new Set(keys).size).toBe(keys.length)
  })

  it('shell 变体（curl 通知/单测/静态检查）node_type 仍为 shell，预填命令就绪', () => {
    const shellVariants = PALETTE_GROUPS.flatMap((g) => g.items).filter((i) => i.type === 'shell')
    expect(shellVariants.map((i) => i.key)).toEqual(['shell', 'webhook-curl', 'unit-test', 'lint'])
    expect(PALETTE_ITEM_MAP['unit-test'].defaultConfig.script).toContain('go test')
    expect(PALETTE_ITEM_MAP['lint'].defaultConfig.script).toContain('golangci-lint run')
    expect(PALETTE_ITEM_MAP['webhook-curl'].defaultConfig.preset).toBe('notify')
    expect(PALETTE_ITEM_MAP['shell'].defaultConfig.image).toBe('')
  })

  it('notify/approval 原生条目进基础任务分组，类型与默认 config 就绪', () => {
    const basicGroup = PALETTE_GROUPS.find((g) => g.key === 'basic')!
    expect(basicGroup.items.map((i) => i.key)).toEqual(['shell', 'notify', 'approval', 'webhook-curl'])
    expect(PALETTE_ITEM_MAP['notify'].type).toBe('notify')
    expect(PALETTE_ITEM_MAP['notify'].defaultConfig.format).toBe('wecom')
    expect(PALETTE_ITEM_MAP['approval'].type).toBe('approval')
    expect(PALETTE_ITEM_MAP['approval'].defaultConfig.timeout_hours).toBe('48')
    const spec = specOfItemType('approval')!
    expect(spec).toMatchObject({ type: 'approval', prefix: 'approval' })
  })

  it('specOfItemType/specOfNodeType 产出拖入规格；未知 preset 回退 null', () => {
    const spec = specOfItemType('unit-test')
    expect(spec).toMatchObject({ type: 'shell', prefix: 'test' })
    expect(spec!.defaultConfig.script).toContain('go test')
    expect(specOfItemType('nope')).toBeNull()
    expect(specOfNodeType('argocd_deploy').prefix).toBe('deploy')
  })

  it('metaOfNode：有 preset 用变体元数据，无 preset 回退类型元数据', () => {
    expect(metaOfNode('shell', { preset: 'notify' }).label).toBe('消息通知')
    expect(metaOfNode('shell', {}).label).toBe('Shell 脚本')
    expect(metaOfNode('shell', { preset: 'broken' }).label).toBe('Shell 脚本')
    expect(metaOfNode('buildkit', null).label).toContain('BuildKit')
  })

  it('git_clone 进构建分组且产出克隆规格（prefix=clone，ref 缺省留触发参数推导）', () => {
    const buildGroup = PALETTE_GROUPS.find((g) => g.key === 'build')!
    expect(buildGroup.items[0].key).toBe('git_clone')
    expect(PALETTE_ITEM_MAP['git_clone'].type).toBe('git_clone')
    expect(PALETTE_ITEM_MAP['git_clone'].defaultConfig.git_ref).toBe('')
    const spec = specOfItemType('git_clone')!
    expect(spec).toMatchObject({ type: 'git_clone', prefix: 'clone' })
    expect(specOfNodeType('git_clone').prefix).toBe('clone')
  })

  // buildkit 拖入默认源码来源=上游节点提供（source=upstream）；空 source 的旧节点仍按 git 语义
  it('buildkit 拖入默认 source=upstream，预填规格与类型回退一致', () => {
    expect(NODE_TYPE_META.buildkit.defaultConfig.source).toBe('upstream')
    expect(specOfItemType('buildkit')!.defaultConfig.source).toBe('upstream')
    expect(specOfNodeType('buildkit').defaultConfig.source).toBe('upstream')
  })

  it('全部后端节点类型都有展示元数据与默认 config', () => {
    const types: PipelineNodeType[] = [
      'shell',
      'git_clone',
      'java_compile',
      'buildkit',
      'murphysec_scan',
      'codeql_scan',
      'sonarqube_scan',
      'argocd_deploy',
      'ssh_deploy',
      'notify',
      'approval',
    ]
    for (const t of types) {
      expect(NODE_TYPE_META[t]).toBeTruthy()
      expect(NODE_TYPE_META[t].label).not.toBe('')
      expect(NODE_TYPE_META[t].defaultConfig).toBeTypeOf('object')
    }
  })

  it('DevSecOps 扫描节点规格与前缀完备，默认策略均为旁路告警 advisory', () => {
    expect(specOfNodeType('java_compile')).toMatchObject({ type: 'java_compile', prefix: 'javac' })
    expect(specOfNodeType('murphysec_scan')).toMatchObject({ type: 'murphysec_scan', prefix: 'murphysec' })
    expect(specOfNodeType('codeql_scan')).toMatchObject({ type: 'codeql_scan', prefix: 'codeql' })
    expect(specOfNodeType('sonarqube_scan')).toMatchObject({ type: 'sonarqube_scan', prefix: 'sonarqube' })
    expect(NODE_TYPE_META.murphysec_scan.defaultConfig.policy).toBe('advisory')
    expect(NODE_TYPE_META.codeql_scan.defaultConfig.policy).toBe('advisory')
    expect(NODE_TYPE_META.sonarqube_scan.defaultConfig.policy).toBe('advisory')
  })

  it('ssh_deploy 预填常用镜像变量与端口映射，拖入即可执行', () => {
    const cfg = PALETTE_ITEM_MAP['ssh_deploy'].defaultConfig
    expect(cfg.image).toBe('${IMAGE_REF}')
    expect(cfg.port).toBe('22')
    expect(cfg.ports).toBe('8080:80')
    expect(cfg.auth_type).toBe('password')
    expect(specOfItemType('ssh_deploy')!.prefix).toBe('ssh')
    expect(specOfNodeType('ssh_deploy').prefix).toBe('ssh')
  })
})

describe('buildNotifyScript（通知变体脚本合成）', () => {
  it('合成 curl POST JSON，URL 单引号包裹', () => {
    const s = buildNotifyScript('https://hook.example.com/a?k=1', '构建成功')
    expect(s).toContain('curl -sS -X POST')
    expect(s).toContain("-H 'Content-Type: application/json'")
    expect(s).toContain(`'https://hook.example.com/a?k=1'`)
    expect(s).toContain('"msg_type":"text"')
    expect(s).toContain('"构建成功"')
  })

  it('消息中的单引号做 shell 转义，双引号由 JSON 转义，两重互不破坏', () => {
    const s = buildNotifyScript('https://h', "it's a \"test\"")
    // JSON 层：双引号转义
    expect(s).toContain('\\"test\\"')
    // shell 层：单引号以 '\'' 续接
    expect(s).toContain(`'\\''`)
  })

  it('shellQuote 包裹与转义', () => {
    expect(shellQuote('abc')).toBe(`'abc'`)
    expect(shellQuote("a'b")).toBe(`'a'\\''b'`)
  })
})

describe('节点元数据与状态样式完备性', () => {
  it('全部运行状态都有视觉映射，skipped 为虚线、running 带动画', () => {
    const statuses: PipelineNodeRunStatus[] = [
      'pending',
      'running',
      'success',
      'warning',
      'failed',
      'skipped',
      'aborted',
    ]
    for (const s of statuses) {
      expect(NODE_STATUS_STYLE[s]).toBeTruthy()
    }
    expect(NODE_STATUS_STYLE.skipped.dashed).toBe(true)
    expect(NODE_STATUS_STYLE.running.spinning).toBe(true)
    expect(NODE_STATUS_STYLE.failed.dashed).toBe(false)
    expect(NODE_STATUS_STYLE.warning.text).toBe('告警放行')
  })

  it('状态样式色值全部派生自 pipelineStatus token', () => {
    const map: Record<string, keyof typeof pipelineStatus> = {
      pending: 'pending',
      running: 'running',
      success: 'success',
      warning: 'warning',
      failed: 'failed',
      skipped: 'skipped',
      aborted: 'aborted',
    }
    for (const [status, key] of Object.entries(map)) {
      expect(NODE_STATUS_STYLE[status as keyof typeof NODE_STATUS_STYLE].color).toBe(pipelineStatus[key].color)
      expect(NODE_STATUS_STYLE[status as keyof typeof NODE_STATUS_STYLE].softBg).toBe(pipelineStatus[key].softBg)
    }
  })

  it('skipped 与 pending 颜色可区分（浅一档灰）', () => {
    expect(NODE_STATUS_STYLE.skipped.color).not.toBe(NODE_STATUS_STYLE.pending.color)
  })

  it('pending 独有呼吸动画标记（breathing），与 skipped 的静态虚线拉开视觉差', () => {
    expect(NODE_STATUS_STYLE.pending.breathing).toBe(true)
    expect(NODE_STATUS_STYLE.skipped.breathing).toBe(false)
    expect(NODE_STATUS_STYLE.running.breathing).toBe(false)
    expect(NODE_STATUS_STYLE.success.breathing).toBe(false)
    expect(NODE_STATUS_STYLE.warning.breathing).toBe(false)
    expect(NODE_STATUS_STYLE.failed.breathing).toBe(false)
    expect(NODE_STATUS_STYLE.aborted.breathing).toBe(false)
  })

  it('节点库与类型元数据的 color 全部来自 pipelineNodeTypes token', () => {
    const allowed = new Set<string>(Object.values(pipelineNodeTypes))
    for (const meta of Object.values(NODE_TYPE_META)) {
      expect(allowed.has(meta.color)).toBe(true)
    }
    for (const group of PALETTE_GROUPS) {
      for (const item of group.items) {
        expect(allowed.has(item.color)).toBe(true)
      }
    }
  })

  it('节点类型色与 token 一一对应（锚定映射）', () => {
    expect(NODE_TYPE_META.shell.color).toBe(pipelineNodeTypes.shell)
    expect(NODE_TYPE_META.git_clone.color).toBe(pipelineNodeTypes.gitClone)
    expect(NODE_TYPE_META.java_compile.color).toBe(pipelineNodeTypes.javaCompile)
    expect(NODE_TYPE_META.buildkit.color).toBe(pipelineNodeTypes.buildkit)
    expect(NODE_TYPE_META.murphysec_scan.color).toBe(pipelineNodeTypes.murphysec)
    expect(NODE_TYPE_META.codeql_scan.color).toBe(pipelineNodeTypes.codeql)
    expect(NODE_TYPE_META.sonarqube_scan.color).toBe(pipelineNodeTypes.sonarqube)
    expect(NODE_TYPE_META.argocd_deploy.color).toBe(pipelineNodeTypes.argocd)
    expect(NODE_TYPE_META.ssh_deploy.color).toBe(pipelineNodeTypes.ssh)
    expect(NODE_TYPE_META.notify.color).toBe(pipelineNodeTypes.notify)
    expect(NODE_TYPE_META.approval.color).toBe(pipelineNodeTypes.approval)
  })
})

describe('nodeSummary（节点卡片执行摘要）', () => {
  it('shell 显示脚本首个非空行，超长截断', () => {
    expect(nodeSummary('shell', { script: '\n  mvn -B package -DskipTests\n' })).toBe('mvn -B package -DskipTests')
    const long = 'a'.repeat(40)
    expect(nodeSummary('shell', { script: long })?.endsWith('…')).toBe(true)
    expect(nodeSummary('shell', { script: '' })).toBeUndefined()
  })

  it('通知变体显示 Webhook 主机', () => {
    expect(nodeSummary('shell', { preset: 'notify', webhook_url: 'https://hook.example.com/x' })).toBe(
      'Webhook: hook.example.com',
    )
    expect(nodeSummary('shell', { preset: 'notify', webhook_url: '******' })).toBe('Webhook: 已配置')
    expect(nodeSummary('notify', { webhook_url: '******' })).toBe('Webhook: 已配置')
    expect(nodeSummary('shell', { preset: 'notify', webhook_url: '' })).toBeUndefined()
    expect(nodeSummary('shell', { preset: 'notify', webhook_url: '::bad::' })).toBe('Webhook: 未配置')
  })

  it('buildkit 显示 Target 标签，argocd 显示 应用·环境，ssh 显示 主机·容器', () => {
    expect(nodeSummary('buildkit', { image_tag: 'harbor/app:v1' })).toBe('Target: harbor/app:v1')
    expect(nodeSummary('argocd_deploy', { app_name: 'office-bpm', env_name: 'dev' })).toBe('office-bpm · dev')
    expect(nodeSummary('argocd_deploy', {})).toBeUndefined()
    expect(nodeSummary('ssh_deploy', { host: '192.168.1.10', container_name: 'my-app' })).toBe('192.168.1.10 · my-app')
    expect(nodeSummary('ssh_deploy', { container_name: 'my-app' })).toBe('my-app')
    expect(nodeSummary('ssh_deploy', {})).toBeUndefined()
    expect(nodeSummary('murphysec_scan', { policy: 'advisory', projects_name: 'payment' })).toBe('旁路告警 · payment')
    expect(nodeSummary('codeql_scan', { policy: 'enforcing', auto_enable_branches: 'master' })).toBe('阻断门禁 · master')
    expect(nodeSummary('sonarqube_scan', { policy: 'advisory', project_type: 'java' })).toBe('旁路告警 · Java')
  })
})

describe('makeDagEdge（连线视觉）', () => {
  it('smoothstep + 浅灰描边 + 指向下游的箭头', () => {
    const e = makeDagEdge('a->b', 'a', 'b')
    expect(e.type).toBe('smoothstep')
    expect(e.style?.stroke).toBe('#CBD5E1')
    expect(e.markerEnd).toMatchObject({ color: '#94A3B8' })
  })
})
