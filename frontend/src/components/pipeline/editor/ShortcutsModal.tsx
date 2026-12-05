import { Modal } from 'antd'

/** 键位清单：与画布实际实现对齐（快捷键处理在 PipelineEditor onCanvasKeyDown / xyflow 默认键） */
const SHORTCUTS: Array<{ keys: string; desc: string }> = [
  { keys: 'Ctrl/Cmd + Z', desc: '撤销' },
  { keys: 'Ctrl/Cmd + Shift + Z 或 Ctrl + Y', desc: '重做' },
  { keys: 'Delete / Backspace', desc: '删除选中节点' },
  { keys: '点击连线后 Delete', desc: '删除连线' },
  { keys: '从右侧圆点拖到左侧圆点', desc: '建立连线（仅限自左向右跨阶段）' },
  { keys: '拖动节点到其他列', desc: '调整所属阶段（落点在列外时弹回）' },
  { keys: '节点右侧「+」', desc: '右侧新建阶段并串行连线' },
  { keys: '节点下方「+ 并行」', desc: '同列并行节点（共享上游）' },
  { keys: '双击阶段名', desc: '重命名阶段' },
  { keys: '拖动阶段列空白处', desc: '左右拖动调整阶段顺序' },
  { keys: '双击画布空白', desc: '双击画布空白居中该点' },
]

/** 画布快捷键速查：`?` 键（画布聚焦时）或工具栏按钮打开 */
export default function ShortcutsModal({ open, onClose }: { open: boolean; onClose: () => void }) {
  return (
    <Modal
      open={open}
      onCancel={onClose}
      footer={null}
      title="画布快捷键"
      width={520}
      data-testid="shortcuts-modal"
    >
      <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
        {SHORTCUTS.map((s) => (
          <div key={s.keys} style={{ display: 'flex', gap: 12, alignItems: 'baseline' }}>
            <code
              style={{
                minWidth: 220,
                fontSize: 12,
                // 快捷键键帽随主题取底色/边框，暗色下不再是浅色块
                background: 'var(--ud-bg-subtle)',
                border: '1px solid var(--ud-border)',
                borderRadius: 6,
                padding: '2px 8px',
              }}
            >
              {s.keys}
            </code>
            <span style={{ fontSize: 13 }}>{s.desc}</span>
          </div>
        ))}
      </div>
    </Modal>
  )
}
