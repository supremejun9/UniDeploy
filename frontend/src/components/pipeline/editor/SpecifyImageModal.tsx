import { useEffect, useState } from 'react'
import { Button, Empty, Input, Modal } from 'antd'

export interface ImageTagTarget {
  /** 节点名（buildkit-1） */
  nodeName: string
  /** 当前 image_tag 配置（空串=留空由触发参数推导） */
  imageTag: string
}

interface SpecifyImageModalProps {
  open: boolean
  targets: ImageTagTarget[]
  onCancel: () => void
  /** 确认：仅对有改动的节点逐个回写 image_tag */
  onApply: (nodeName: string, imageTag: string) => void
}

/**
 * 「指定镜像」弹窗：批量/逐个设置画布上全部 BuildKit 节点的镜像 Tag。
 * 草稿以 open 变化时机初始化（targets 引用随画布重算而变化，不作为重置触发源）。
 */
export default function SpecifyImageModal({ open, targets, onCancel, onApply }: SpecifyImageModalProps) {
  const [draft, setDraft] = useState<Record<string, string>>({})
  const [batch, setBatch] = useState('')

  useEffect(() => {
    if (!open) return
    setDraft(Object.fromEntries(targets.map((t) => [t.nodeName, t.imageTag])))
    setBatch('')
    // eslint-disable-next-line react-hooks/exhaustive-deps -- 仅在打开瞬间以当前 targets 初始化草稿
  }, [open])

  const applyBatch = () => {
    const tag = batch.trim()
    if (!targets.length) return
    const next: Record<string, string> = {}
    for (const t of targets) next[t.nodeName] = tag
    setDraft(next)
  }

  const handleOk = () => {
    for (const t of targets) {
      const value = (draft[t.nodeName] ?? '').trim()
      if (value !== t.imageTag) onApply(t.nodeName, value)
    }
    onCancel()
  }

  return (
    <div data-testid="specify-image-modal">
      <Modal
        open={open}
        title="指定镜像"
        okText="应用到节点"
        cancelText="取消"
        onOk={handleOk}
        onCancel={onCancel}
        width={480}
        okButtonProps={{ disabled: targets.length === 0 }}
      >
        {targets.length === 0 ? (
          <Empty description="画布上暂无镜像构建（BuildKit）节点" image={Empty.PRESENTED_IMAGE_SIMPLE} />
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
            <div style={{ display: 'flex', gap: 8 }}>
              <Input
                data-testid="image-tag-batch"
                placeholder="统一镜像 Tag，如 harbor.local/app:v1.2.0"
                value={batch}
                onChange={(e) => setBatch(e.target.value)}
                onPressEnter={applyBatch}
              />
              <Button data-testid="image-tag-apply-all" onClick={applyBatch}>
                应用到全部
              </Button>
            </div>
            {targets.map((t) => (
              <label key={t.nodeName} style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
                <span style={{ width: 96, flexShrink: 0, fontWeight: 600, fontSize: 12 }}>{t.nodeName}</span>
                <Input
                  data-testid={`image-tag-input-${t.nodeName}`}
                  value={draft[t.nodeName] ?? ''}
                  placeholder="留空则由触发参数 TAG 推导"
                  onChange={(e) => setDraft((prev) => ({ ...prev, [t.nodeName]: e.target.value }))}
                />
              </label>
            ))}
          </div>
        )}
      </Modal>
    </div>
  )
}
