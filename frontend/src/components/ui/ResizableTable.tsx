import { useEffect, useRef, useState } from 'react'
import type { HTMLAttributes, PointerEvent } from 'react'
import { Table } from 'antd'
import type { TableProps } from 'antd'
import type { ColumnType } from 'antd/es/table'

interface HeaderCellProps extends HTMLAttributes<HTMLTableCellElement> {
  columnLabel?: string
  columnWidth?: number
  minWidth?: number
  onResizeColumn?: (width: number) => void
  onResetColumn?: () => void
}

function HeaderCell({
  columnLabel,
  columnWidth = 160,
  minWidth = 80,
  onResizeColumn,
  onResetColumn,
  children,
  ...props
}: HeaderCellProps) {
  const drag = useRef<{ start: number; width: number } | null>(null)
  const frame = useRef<number | null>(null)
  const nextWidth = useRef(columnWidth)
  useEffect(
    () => () => {
      if (frame.current !== null) cancelAnimationFrame(frame.current)
    },
    [],
  )
  const clamp = (width: number) => Math.max(minWidth, Math.min(900, width))
  const finish = (event: PointerEvent<HTMLSpanElement>, commit: boolean) => {
    if (!drag.current) return
    if (frame.current !== null) cancelAnimationFrame(frame.current)
    frame.current = null
    onResizeColumn?.(
      commit ? clamp(drag.current.width + event.clientX - drag.current.start) : drag.current.width,
    )
    drag.current = null
    event.currentTarget.classList.remove('ud-column-resizing')
    if (event.currentTarget.hasPointerCapture(event.pointerId))
      event.currentTarget.releasePointerCapture(event.pointerId)
  }
  return (
    <th {...props}>
      <span className="ud-column-header-label">{children}</span>
      {onResizeColumn && (
        <span
          className="ud-column-resizer"
          role="separator"
          aria-label={`调整${columnLabel}列宽`}
          aria-orientation="vertical"
          aria-valuenow={Math.round(columnWidth)}
          aria-valuemin={minWidth}
          aria-valuemax={900}
          tabIndex={0}
          title="拖动调整列宽；方向键微调"
          onClick={(event) => event.stopPropagation()}
          onDoubleClick={onResetColumn}
          onKeyDown={(event) => {
            if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
              event.preventDefault()
              onResizeColumn(clamp(columnWidth + (event.key === 'ArrowLeft' ? -10 : 10)))
            } else if (event.key === 'Home') {
              event.preventDefault()
              onResetColumn?.()
            }
          }}
          onPointerDown={(event) => {
            if (event.button !== 0) return
            event.preventDefault()
            event.stopPropagation()
            drag.current = {
              start: event.clientX,
              width:
                event.currentTarget.parentElement?.getBoundingClientRect().width ?? columnWidth,
            }
            event.currentTarget.setPointerCapture(event.pointerId)
            event.currentTarget.classList.add('ud-column-resizing')
          }}
          onPointerMove={(event) => {
            if (!drag.current) return
            // 每帧最多更新一次列宽，表头与表体实时同步，合并高频 pointermove。
            nextWidth.current = clamp(drag.current.width + event.clientX - drag.current.start)
            if (frame.current === null) {
              frame.current = requestAnimationFrame(() => {
                frame.current = null
                onResizeColumn(nextWidth.current)
              })
            }
          }}
          onPointerUp={(event) => finish(event, true)}
          onPointerCancel={(event) => finish(event, false)}
          onLostPointerCapture={(event) => finish(event, false)}
        />
      )}
    </th>
  )
}

const components = { header: { cell: HeaderCell } }

/** 每次进入页面使用默认列宽；宽屏填满容器，窄屏保留可读宽度并横向滚动。 */
export default function ResizableTable<RecordType extends object>({
  columns = [],
  className,
  scroll,
  ...props
}: TableProps<RecordType>) {
  const container = useRef<HTMLDivElement>(null)
  const [containerWidth, setContainerWidth] = useState(0)
  const [widths, setWidths] = useState<Record<string, number>>({})
  const [scrollFloor, setScrollFloor] = useState(0)
  useEffect(() => {
    if (!container.current || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(([entry]) =>
      setContainerWidth(Math.floor(entry.contentRect.width)),
    )
    observer.observe(container.current)
    return () => observer.disconnect()
  }, [])

  const leaves = columns as ColumnType<RecordType>[]
  const keys = leaves.map((column, index) =>
    String(column.key ?? `${String(column.dataIndex ?? column.title)}-${index}`),
  )
  const defaults = leaves.map((column) => (typeof column.width === 'number' ? column.width : 180))
  const base = defaults.map((width, index) => widths[keys[index]] ?? width)
  const expandWidth = props.expandable ? 48 : 0
  const spare = Math.max(
    0,
    containerWidth - expandWidth - base.reduce((sum, width) => sum + width, 0),
  )
  // 空余空间优先分给长文本列，环境、状态等短字段保持紧凑。
  const flexibleColumns = leaves
    .map((column, index) => (column.ellipsis && column.fixed !== 'right' && widths[keys[index]] === undefined ? index : -1))
    .filter((index) => index >= 0)
  const manual = Object.keys(widths).length > 0
  const flexible = flexibleColumns.length
    ? flexibleColumns
    : [leaves.reduce((last, column, index) => column.fixed !== 'right' ? index : last, -1)]
  const resolved = base.map(
    (width, index) => width + (!manual && flexible.includes(index) ? spare / flexible.length : 0),
  )
  const resize = (index: number, width = defaults[index]) => {
    const scroller = container.current?.querySelector('.ant-table-content, .ant-table-body')
    // 缩列不能回收当前可视区域，否则浏览器会钳制 scrollLeft，让前面的列整体跳动。
    if (scroller) setScrollFloor(scroller.scrollLeft + scroller.clientWidth)
    setWidths((previous) => {
      // 首次调整锁定当前自适应布局，后续仅改目标列，避免空余宽度重新分配。
      const next = Object.keys(previous).length
        ? { ...previous }
        : Object.fromEntries(keys.map((key, i) => [key, resolved[i]]))
      next[keys[index]] = width
      return next
    })
  }
  const contentWidth = resolved.reduce((sum, width) => sum + width, expandWidth)
  const canvasWidth = Math.max(containerWidth, scrollFloor, contentWidth)
  const resizableColumns: ColumnType<RecordType>[] = leaves.map((column, index) => ({
    ...column,
    fixed: containerWidth >= 640 ? column.fixed : undefined,
    responsive: undefined,
    width: resolved[index],
    ellipsis: column.ellipsis ?? true,
    onHeaderCell: (): HeaderCellProps => ({
      columnLabel: typeof column.title === 'string' ? column.title : '当前',
      columnWidth: resolved[index],
      minWidth: Math.max(80, Math.round(defaults[index] * 0.65)),
      ...(column.fixed !== 'right' && index < leaves.length - 1 ? {
        onResizeColumn: (width: number) => resize(index, width),
        onResetColumn: () => resize(index),
      } : {}),
    }),
  }))
  // 独立空白列吸收缩窄后的空余，固定操作列始终贴右，业务列不被浏览器拉伸。
  const fixedRightIndex = leaves.findIndex((column) => column.fixed === 'right')
  resizableColumns.splice(fixedRightIndex < 0 ? leaves.length : fixedRightIndex, 0, {
    key: '__resize_space',
    width: Math.max(0, canvasWidth - contentWidth),
    className: 'ud-table-space',
    onHeaderCell: () => ({ className: 'ud-table-space', 'aria-hidden': true }),
    onCell: () => ({ 'aria-hidden': true }),
    render: () => null,
  })
  return (
    <div ref={container} className={`ud-resizable-table${manual ? ' ud-table-manual-widths' : ''}`}>
      <Table<RecordType>
        {...props}
        className={className}
        columns={resizableColumns}
        components={components}
        tableLayout="fixed"
        expandable={
          props.expandable ? { columnWidth: expandWidth, ...props.expandable } : undefined
        }
        scroll={{
          ...scroll,
          x: canvasWidth,
        }}
      />
    </div>
  )
}
