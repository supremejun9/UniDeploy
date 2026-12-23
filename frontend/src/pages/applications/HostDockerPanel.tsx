import { useCallback, useMemo, useRef, useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  ContainerOutlined,
  CopyOutlined,
  DownloadOutlined,
  DownOutlined,
  FileTextOutlined,
  MenuOutlined,
  NumberOutlined,
  ReloadOutlined,
  SearchOutlined,
  SyncOutlined,
  UpOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Input,
  Modal,
  Popconfirm,
  Segmented,
  Select,
  Skeleton,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import {
  getHostDockerContainerLogs,
  listHostDockerContainers,
  restartHostDockerContainer,
  type HostDockerContainer,
} from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import LogViewer, { type LogLevelFilter, type LogViewerHandle } from '../../components/LogViewer'
import StatusPill from '../../components/ui/StatusPill'
import { fontMono, ui } from '../../theme/tokens'

const DOCKER_LOG_ERROR_KEYWORDS = ['error', 'fatal', 'panic', 'exception', 'traceback', 'failed']

interface HostDockerPanelProps {
  applicationId: string
  environmentId?: string
  environmentName?: string
}

export default function HostDockerPanel({
  applicationId,
  environmentId,
  environmentName,
}: HostDockerPanelProps) {
  const [logTarget, setLogTarget] = useState<HostDockerContainer | null>(null)
  const [tail, setTail] = useState<number>(500)
  const [autoRefresh, setAutoRefresh] = useState<boolean>(false)
  const [follow, setFollow] = useState<boolean>(true)
  const [wrap, setWrap] = useState<boolean>(false)
  const [showLineNumbers, setShowLineNumbers] = useState<boolean>(true)
  const [levelFilter, setLevelFilter] = useState<LogLevelFilter>('all')
  const [searchKw, setSearchKw] = useState<string>('')
  const [matchInfo, setMatchInfo] = useState<{ count: number; capped: boolean }>({
    count: 0,
    capped: false,
  })
  const [errorCount, setErrorCount] = useState(0)
  const viewerRef = useRef<LogViewerHandle>(null)
  const handleMatchCount = useCallback((count: number, capped: boolean) => {
    setMatchInfo((prev) => (prev.count === count && prev.capped === capped ? prev : { count, capped }))
  }, [])

  const containersQuery = useQuery({
    queryKey: ['host-docker-containers', applicationId, environmentId ?? ''],
    queryFn: () => listHostDockerContainers(applicationId, environmentId!),
    enabled: !!environmentId,
    refetchInterval: 30_000,
    retry: false,
  })

  const logsQuery = useQuery({
    queryKey: ['host-docker-logs', applicationId, environmentId ?? '', logTarget?.host_id ?? '', logTarget?.name ?? '', tail],
    queryFn: () =>
      getHostDockerContainerLogs(applicationId, {
        environment_id: environmentId!,
        host_id: logTarget!.host_id,
        container: logTarget!.name,
        tail,
      }),
    enabled: !!environmentId && !!logTarget,
    refetchInterval: autoRefresh && !!logTarget ? 10_000 : false,
    retry: false,
  })

  const logLines = useMemo(() => {
    const raw = logsQuery.data?.logs ?? ''
    return raw.length > 0 ? raw.replace(/\n$/, '').split('\n') : []
  }, [logsQuery.data?.logs])

  const restartMutation = useMutation({
    mutationFn: (record: HostDockerContainer) =>
      restartHostDockerContainer(applicationId, {
        environment_id: environmentId!,
        host_id: record.host_id,
        container: record.name,
      }),
    onSuccess: (_, record) => {
      message.success(`已重启容器 ${record.name}（${record.host_name}）`)
      void containersQuery.refetch()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const columns: ColumnsType<HostDockerContainer> = [
    {
      title: '容器名称',
      dataIndex: 'name',
      width: 150,
      ellipsis: true,
      render: (name: string, r) => (
        <div>
          <Tooltip title={name}>
            <Typography.Text strong ellipsis style={{ display: 'block' }}>{name}</Typography.Text>
          </Tooltip>
          <div className="ud-mono" style={{ fontSize: 11, color: 'var(--ud-text-secondary)' }}>
            {r.container_id.slice(0, 12)}
          </div>
        </div>
      ),
    },
    {
      title: '所在主机',
      key: 'host',
      width: 164,
      render: (_, r) => (
        <div>
          <Tag color="geekblue" style={{ margin: 0 }}>{r.host_name}</Tag>
          <Tooltip title={r.host_addr}>
            <div
              style={{
                fontSize: 11.5,
                color: 'var(--ud-text-secondary)',
                marginTop: 2,
                fontVariantNumeric: 'tabular-nums',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
            >
              {r.host_addr}
            </div>
          </Tooltip>
        </div>
      ),
    },
    {
      title: '镜像',
      dataIndex: 'image',
      width: 204,
      ellipsis: { showTitle: false },
      render: (v: string) => (
        <Tooltip title={v}>
          <Typography.Text
            code
            style={{
              fontSize: 12,
              display: 'inline-block',
              maxWidth: '100%',
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
              verticalAlign: 'bottom',
            }}
          >
            {v}
          </Typography.Text>
        </Tooltip>
      ),
    },
    {
      title: '运行状态',
      key: 'state',
      width: 144,
      render: (_, r) => {
        const tone =
          r.state === 'running'
            ? 'success'
            : r.state === 'restarting'
              ? 'running'
              : r.state === 'exited' || r.state === 'dead'
                ? 'error'
                : 'neutral'
        return (
          <div>
            <StatusPill tone={tone} pulsing={r.state === 'restarting'}>
              {r.state === 'running' ? '运行中' : r.state}
            </StatusPill>
            <div style={{ fontSize: 11.5, color: 'var(--ud-text-secondary)', marginTop: 2 }}>{r.status}</div>
          </div>
        )
      },
    },
    {
      title: '资源占用',
      key: 'resources',
      width: 176,
      render: (_, r) =>
        r.cpu_percent || r.mem_usage ? (
          <div style={{ fontSize: 12, lineHeight: 1.55, fontVariantNumeric: 'tabular-nums' }}>
            <div>
              <span style={{ color: 'var(--ud-text-secondary)' }}>CPU </span>
              <span style={{ color: 'var(--ud-text-primary)', fontWeight: 500 }}>{r.cpu_percent || '-'}</span>
            </div>
            <div style={{ color: 'var(--ud-text-secondary)' }}>
              <span>内存 </span>
              <span style={{ color: 'var(--ud-text-primary)' }}>{r.mem_usage || '-'}</span>
              {r.mem_percent ? <span> ({r.mem_percent})</span> : null}
            </div>
          </div>
        ) : (
          <Typography.Text type="secondary">-</Typography.Text>
        ),
    },
    {
      title: '端口映射',
      dataIndex: 'ports',
      width: 172,
      ellipsis: { showTitle: false },
      render: (v: string) =>
        v ? (
          <Tooltip title={v}>
            <span
              style={{
                fontSize: 12,
                color: 'var(--ud-text-primary)',
                fontVariantNumeric: 'tabular-nums',
                display: 'inline-block',
                maxWidth: '100%',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
                verticalAlign: 'bottom',
              }}
            >
              {v}
            </span>
          </Tooltip>
        ) : (
          '-'
        ),
    },
    {
      title: '操作',
      key: 'actions',
      width: 144,
      render: (_, record) => (
        <Space size={6}>
          <Button
            size="small"
            icon={<FileTextOutlined />}
            onClick={() => {
              setSearchKw('')
              setLevelFilter('all')
              setFollow(true)
              setLogTarget(record)
            }}
          >
            日志
          </Button>
          <Popconfirm
            title={`确认重启容器「${record.name}」？`}
            description={`将在主机 ${record.host_name} 上执行 docker restart`}
            okText="确认重启"
            cancelText="取消"
            onConfirm={() => restartMutation.mutate(record)}
          >
            <Button
              size="small"
              icon={<SyncOutlined />}
              loading={restartMutation.isPending && restartMutation.variables?.container_id === record.container_id}
            >
              重启
            </Button>
          </Popconfirm>
        </Space>
      ),
    },
  ]

  const containers = containersQuery.data?.containers ?? []
  const hostErrors = containersQuery.data?.host_errors ?? []

  return (
    <div>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 10, flexWrap: 'wrap', gap: 8 }}>
        <Space size={6}>
          <ContainerOutlined style={{ color: 'var(--ud-text-secondary)' }} />
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            {environmentName ? `${environmentName} · ` : ''}共 {containers.length} 个容器
          </Typography.Text>
        </Space>
        <Button size="small" icon={<ReloadOutlined />} onClick={() => void containersQuery.refetch()} loading={containersQuery.isFetching}>
          刷新
        </Button>
      </div>

      {hostErrors.length > 0 && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 12 }}
          message={`有 ${hostErrors.length} 台主机查询失败`}
          description={hostErrors.map((e) => `${e.host_name} (${e.host_addr}): ${e.error}`).join('；')}
        />
      )}

      {containersQuery.isLoading ? (
        <Skeleton active paragraph={{ rows: 4 }} />
      ) : containersQuery.isError ? (
        <Alert type="error" showIcon message={extractErrorMessage(containersQuery.error)} />
      ) : containers.length === 0 ? (
        <Alert
          type="info"
          showIcon
          message="目标主机上暂未检测到该应用的 Docker 容器"
          description="首次发布完成后容器会在此自动展示；如容器名称与应用名不同，请在「部署配置」中确认容器名称。"
        />
      ) : (
        <Table
          rowKey={(r) => `${r.host_id}:${r.container_id}`}
          columns={columns}
          dataSource={containers}
          pagination={false}
          tableLayout="fixed"
          scroll={{ x: 960 }}
        />
      )}

      <Modal
        title={
          logTarget ? (
            <Space size={10} wrap>
              <Typography.Text strong style={{ fontSize: 14 }}>
                Docker 容器日志 · <span className="ud-mono">{logTarget.name}</span>
              </Typography.Text>
              <Tag color="geekblue" style={{ margin: 0 }}>
                {logTarget.host_name} ({logTarget.host_addr})
              </Tag>
              <StatusPill tone={logTarget.state === 'running' ? 'success' : 'error'}>
                {logTarget.state === 'running' ? '运行中' : logTarget.state}
              </StatusPill>
            </Space>
          ) : (
            '容器日志'
          )
        }
        open={!!logTarget}
        onCancel={() => {
          setAutoRefresh(false)
          setLogTarget(null)
        }}
        centered
        footer={null}
        width="84%"
        destroyOnHidden
        styles={{ body: { padding: 0, height: '82vh', display: 'flex', flexDirection: 'column' } }}
      >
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
          <Select
            size="small"
            style={{ width: 116 }}
            value={tail}
            onChange={(v) => setTail(v)}
            options={[
              { value: 100, label: '最近 100 行' },
              { value: 200, label: '最近 200 行' },
              { value: 500, label: '最近 500 行' },
              { value: 1000, label: '最近 1000 行' },
              { value: 2000, label: '最近 2000 行' },
            ]}
          />
          <Segmented
            size="small"
            value={levelFilter}
            onChange={(v) => setLevelFilter(v as LogLevelFilter)}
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
            onChange={(e) => setSearchKw(e.target.value)}
            onPressEnter={() => viewerRef.current?.jumpToNextMatch()}
          />
          {searchKw.trim() !== '' && (
            <Space size={4}>
              <span style={{ fontSize: 12, color: ui.textTertiary, fontFamily: fontMono }}>
                {matchInfo.count} 行匹配
              </span>
              {matchInfo.count > 0 && (
                <Space.Compact size="small">
                  <Tooltip title="上一处匹配">
                    <Button size="small" icon={<UpOutlined />} onClick={() => viewerRef.current?.jumpToPrevMatch()} />
                  </Tooltip>
                  <Tooltip title="下一处匹配">
                    <Button size="small" icon={<DownOutlined />} onClick={() => viewerRef.current?.jumpToNextMatch()} />
                  </Tooltip>
                </Space.Compact>
              )}
            </Space>
          )}
          {errorCount > 0 && levelFilter === 'all' && (
            <Button size="small" danger onClick={() => viewerRef.current?.jumpToNextError()}>
              错误 {errorCount}
            </Button>
          )}
          <Typography.Text
            type="secondary"
            style={{ fontSize: 12, display: 'inline-flex', alignItems: 'center', gap: 5 }}
          >
            <Switch size="small" checked={autoRefresh} onChange={setAutoRefresh} />
            10s 自动刷新
          </Typography.Text>
          <Typography.Text
            type="secondary"
            style={{ fontSize: 12, display: 'inline-flex', alignItems: 'center', gap: 5 }}
          >
            <Switch size="small" checked={follow} onChange={setFollow} />
            自动滚动
          </Typography.Text>
          <Tooltip title="切换自动换行">
            <Button
              size="small"
              type={wrap ? 'primary' : 'default'}
              icon={<MenuOutlined />}
              onClick={() => setWrap((v) => !v)}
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
              onClick={() => setShowLineNumbers((v) => !v)}
            />
          </Tooltip>
          <Button
            size="small"
            icon={<ReloadOutlined />}
            loading={logsQuery.isFetching}
            onClick={() => void logsQuery.refetch()}
          >
            刷新
          </Button>
          <div style={{ flex: 1 }} />
          <Button
            size="small"
            icon={<CopyOutlined />}
            disabled={logLines.length === 0}
            onClick={() => viewerRef.current?.copyAll()}
          >
            复制全部
          </Button>
          <Button
            size="small"
            icon={<DownloadOutlined />}
            disabled={logLines.length === 0}
            onClick={() => viewerRef.current?.download()}
          >
            下载日志
          </Button>
        </div>

        {logsQuery.isError && (
          <Alert
            type="error"
            showIcon
            style={{ margin: '10px 16px 0', flexShrink: 0 }}
            message={extractErrorMessage(logsQuery.error)}
          />
        )}

        <div style={{ flex: 1, minHeight: 0 }}>
          {logsQuery.isLoading && logLines.length === 0 ? (
            <div style={{ padding: 20 }}>
              <Skeleton active paragraph={{ rows: 10 }} />
            </div>
          ) : (
            <LogViewer
              ref={viewerRef}
              lines={logLines}
              height="100%"
              toolbar={false}
              keyword={searchKw}
              levelFilter={levelFilter}
              wrap={wrap}
              showLineNumbers={showLineNumbers}
              showTimestamp
              follow={follow}
              errorKeywords={DOCKER_LOG_ERROR_KEYWORDS}
              downloadName={`docker-${logTarget?.name ?? 'container'}.log`}
              onMatchCount={handleMatchCount}
              onErrorCount={setErrorCount}
              emptyText="（暂无容器日志输出）"
            />
          )}
        </div>

        <div
          style={{
            display: 'flex',
            justifyContent: 'flex-end',
            alignItems: 'center',
            gap: 12,
            padding: '8px 16px',
            borderTop: '1px solid var(--ud-border)',
            flexShrink: 0,
          }}
        >
          <Typography.Text type="secondary" style={{ fontSize: 12, fontFamily: fontMono }}>
            共 {logLines.length} 行{errorCount > 0 ? ` · 错误 ${errorCount} 条` : ''}
          </Typography.Text>
        </div>
      </Modal>
    </div>
  )
}
