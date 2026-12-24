import type { ReactNode } from 'react'
import {
  CopyOutlined,
  DownloadOutlined,
  DownOutlined,
  MenuOutlined,
  NumberOutlined,
  ReloadOutlined,
  SearchOutlined,
  UpOutlined,
} from '@ant-design/icons'
import { Button, Input, Segmented, Space, Switch, Tooltip, Typography } from 'antd'
import type { LogLevelFilter, LogViewerHandle } from './LogViewer'
import { fontMono, ui } from '../theme/tokens'

export interface LogModalToolbarProps {
  leading?: ReactNode
  extraSwitches?: ReactNode
  levelFilter: LogLevelFilter
  onLevelFilterChange: (next: LogLevelFilter) => void
  searchKw: string
  onSearchKwChange: (kw: string) => void
  matchInfo: { count: number; capped: boolean }
  errorCount: number
  follow: boolean
  onFollowChange: (next: boolean) => void
  wrap: boolean
  onWrapToggle: () => void
  showLineNumbers: boolean
  onShowLineNumbersToggle: () => void
  reloading?: boolean
  onReload: () => void
  hasLines: boolean
  viewerRef: React.RefObject<LogViewerHandle | null>
}

/**
 * K8s Pod 日志与 Docker 主机容器日志共用的统一工具栏：
 * 消除两处弹窗间 200+ 行重复工具栏代码，保持快捷键、匹配定位与过滤体验完全一致。
 */
export default function LogModalToolbar({
  leading,
  extraSwitches,
  levelFilter,
  onLevelFilterChange,
  searchKw,
  onSearchKwChange,
  matchInfo,
  errorCount,
  follow,
  onFollowChange,
  wrap,
  onWrapToggle,
  showLineNumbers,
  onShowLineNumbersToggle,
  reloading = false,
  onReload,
  hasLines,
  viewerRef,
}: LogModalToolbarProps) {
  return (
    <div
      style={{
        display: 'flex',
        alignItems: 'center',
        gap: 8,
        flexWrap: 'wrap',
        padding: '10px 16px',
        borderBottom: '1px solid var(--ud-border)',
        flexShrink: 0,
      }}
    >
      {leading}
      <Segmented
        size="small"
        value={levelFilter}
        onChange={(v) => onLevelFilterChange(v as LogLevelFilter)}
        options={[
          { label: '全部', value: 'all' },
          { label: '仅错误', value: 'error' },
          { label: '告警+错误', value: 'warn_error' },
        ]}
      />
      <Input
        size="small"
        allowClear
        prefix={<SearchOutlined style={{ color: ui.textTertiary }} />}
        placeholder="搜索日志，Enter 跳转"
        style={{ width: 200 }}
        value={searchKw}
        onChange={(e) => onSearchKwChange(e.target.value)}
        onPressEnter={() => viewerRef.current?.jumpToNextMatch()}
      />
      {searchKw.trim() !== '' && (
        <Space size={4}>
          <span
            style={{
              fontSize: 12,
              color: ui.textTertiary,
              fontFamily: fontMono,
              whiteSpace: 'nowrap',
            }}
          >
            {matchInfo.count} 行匹配{matchInfo.capped ? '（前 50000 行）' : ''}
          </span>
          {matchInfo.count > 0 && (
            <Space.Compact size="small">
              <Tooltip title="上一处匹配">
                <Button
                  size="small"
                  aria-label="上一处匹配"
                  icon={<UpOutlined />}
                  onClick={() => viewerRef.current?.jumpToPrevMatch()}
                />
              </Tooltip>
              <Tooltip title="下一处匹配">
                <Button
                  size="small"
                  aria-label="下一处匹配"
                  icon={<DownOutlined />}
                  onClick={() => viewerRef.current?.jumpToNextMatch()}
                />
              </Tooltip>
            </Space.Compact>
          )}
        </Space>
      )}
      {errorCount > 0 && levelFilter === 'all' && (
        <Button
          size="small"
          danger
          onClick={() => viewerRef.current?.jumpToNextError()}
          title="跳到下一条错误日志"
        >
          错误 {errorCount}
        </Button>
      )}
      {extraSwitches}
      <Typography.Text
        type="secondary"
        style={{ fontSize: 12, display: 'inline-flex', alignItems: 'center', gap: 6 }}
      >
        <Switch size="small" checked={follow} onChange={onFollowChange} />
        自动滚动
      </Typography.Text>
      <Tooltip title="切换自动换行">
        <Button
          size="small"
          type={wrap ? 'primary' : 'default'}
          icon={<MenuOutlined />}
          onClick={onWrapToggle}
        >
          换行
        </Button>
      </Tooltip>
      <Tooltip title="切换行号">
        <Button
          size="small"
          type={showLineNumbers ? 'primary' : 'default'}
          icon={<NumberOutlined />}
          aria-label="切换行号"
          onClick={onShowLineNumbersToggle}
        />
      </Tooltip>
      <Button size="small" icon={<ReloadOutlined />} loading={reloading} onClick={onReload}>
        刷新
      </Button>
      <div style={{ flex: 1 }} />
      <Button
        size="small"
        icon={<CopyOutlined />}
        disabled={!hasLines}
        onClick={() => viewerRef.current?.copyAll()}
      >
        复制全部
      </Button>
      <Button
        size="small"
        icon={<DownloadOutlined />}
        disabled={!hasLines}
        onClick={() => viewerRef.current?.download()}
      >
        下载日志
      </Button>
    </div>
  )
}
