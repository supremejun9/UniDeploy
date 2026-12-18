import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import axios from 'axios'
import { Alert, Button, Descriptions, Input, Modal, Space, Tag, Typography, Skeleton } from 'antd'
import {
  getApplicationValues,
  saveApplicationValues,
  listApplicationMembers,
} from '../../api/applications'
import type { ApplicationValues } from '../../api/applications'
import type { Application } from '../../types/application'
import { extractErrorMessage } from '../../api/client'
import { useAuthStore } from '../../stores/authStore'
import { hasPerm, isAdminUser, PERM } from '../../auth/permissions'

export default function DeploymentTemplatePanel({
  app,
  environmentId,
  environmentName,
  onDirtyChange,
}: {
  app: Application
  /** 环境上下文：传入后读写该环境的 values 文件（apps/<env>/<app>/values.yaml） */
  environmentId?: string
  environmentName?: string
  onDirtyChange?: (dirty: boolean) => void
}) {
  const user = useAuthStore((s) => s.user)
  const queryClient = useQueryClient()
  const permissions = useAuthStore((s) => s.permissions)
  const [snapshot, setSnapshot] = useState<ApplicationValues>()
  const [content, setContent] = useState('')
  const [editing, setEditing] = useState(false)
  const [review, setReview] = useState(false)
  const [commitMessage, setCommitMessage] = useState('')
  const [commit, setCommit] = useState('')
  const [loadError, setLoadError] = useState('')
  const valid = !app.takeover || app.takeover.status === 'registered'
  const query = useQuery({
    queryKey: ['application-values', user?.id, app.id, environmentId ?? ''],
    queryFn: () => getApplicationValues(app.id, environmentId),
    enabled: valid,
    // S8：环境未初始化 values.yaml 时返回业务 404，禁止指数退避重试 3 次导致骨架屏卡顿 ~7s
    retry: false,
    refetchOnWindowFocus: false,
  })
  const members = useQuery({
    queryKey: ['application-members', app.id, user?.id],
    queryFn: () => listApplicationMembers(app.id),
    enabled: valid && !isAdminUser(user),
  })
  const permitted =
    hasPerm(user, permissions, PERM.ApplicationsEdit) &&
    hasPerm(user, permissions, PERM.DeploymentsCreate) &&
    (isAdminUser(user) ||
      members.data?.some((m) => m.user_id === user?.id && m.role === 'owner'))
  useEffect(() => {
    if (
      query.data &&
      (!snapshot ||
        (!editing &&
          content === snapshot.content &&
          query.data.last_commit_id !== snapshot.last_commit_id))
    ) {
      setSnapshot(query.data)
      setContent(query.data.content)
    }
  }, [query.data, snapshot, editing, content])
  const dirty = !!snapshot && content !== snapshot.content
  useEffect(() => {
    onDirtyChange?.(dirty)
  }, [dirty, onDirtyChange])
  // 面板卸载（切环境/tab）时清除父级脏标记，避免残留误提示
  useEffect(() => () => onDirtyChange?.(false), [onDirtyChange])
  useEffect(() => {
    const warn = (e: BeforeUnloadEvent) => {
      if (dirty) {
        e.preventDefault()
        e.returnValue = ''
      }
    }
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [dirty])
  const mutation = useMutation({
    mutationFn: () =>
      saveApplicationValues(
        app.id,
        {
          content,
          last_commit_id: snapshot!.last_commit_id,
          message: commitMessage,
        },
        environmentId,
      ),
    onSuccess: async (result) => {
      setCommit(result.commit_id)
      setReview(false)
      setEditing(false)
      // Record our committed snapshot before refreshing repository-backed summaries.
      setSnapshot((s) => (s ? { ...s, content, last_commit_id: result.commit_id } : s))
      queryClient.setQueryData(['application-values', user?.id, app.id, environmentId ?? ''], {
        ...snapshot,
        content,
        last_commit_id: result.commit_id,
      })
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['application', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['applications'] }),
        queryClient.invalidateQueries({ queryKey: ['application-values'] }),
      ])
    },
  })
  const reload = async () => {
    const result = await query.refetch()
    if (result.data && !result.error) {
      setSnapshot(result.data)
      setContent(result.data.content)
      setEditing(false)
      setCommit('')
      setLoadError('')
      mutation.reset()
    } else setLoadError(extractErrorMessage(result.error))
  }
  if (!valid)
    return (
      <Alert
        type="info"
        showIcon
        message="尚未绑定部署模板"
        description="接管绑定已失效，请先核对 GitOps 仓库和登记状态。"
      />
    )
  if (query.isLoading && !snapshot) return <Skeleton active paragraph={{ rows: 4 }} title={false} />
  if (!snapshot) {
    // 404/409 是「该环境未绑定模板 / values 尚未生成」的业务性缺失，不是故障：
    // 用中性提示替代红色报错，避免存量环境被误读为平台异常
    const status = axios.isAxiosError(query.error) ? query.error.response?.status : undefined
    if (status === 404 || status === 409)
      return (
        <Alert
          type="info"
          showIcon
          message="该环境暂无可编辑的部署配置"
          description={extractErrorMessage(query.error)}
        />
      )
    return (
      <Alert
        type="error"
        message="读取部署模板失败"
        description={extractErrorMessage(query.error)}
        action={<Button onClick={() => void query.refetch()}>重试</Button>}
      />
    )
  }
  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Alert
        type="info"
        showIcon
        message={
          environmentId
            ? `编辑 GitOps 部署配置${environmentName ? `（环境：${environmentName}）` : ''}`
            : '编辑 GitOps 部署配置'
        }
        description="同步 GitLab 只提交该环境的 values 文件，不主动执行 ArgoCD 同步。若 ArgoCD 已开启自动同步，本次提交可能自动部署到集群。"
      />
      {snapshot.env_note ? <Alert type="warning" showIcon message={snapshot.env_note} /> : null}
      {/* 固定两列：antd 响应式 column 对象在桌面断点回退默认 3 列，span=2 的长内容会被压缩错位 */}
      <Descriptions bordered size="small" column={2}>
        <Descriptions.Item label="GitOps 仓库" span={2}>
          {snapshot.repo_url}
        </Descriptions.Item>
        <Descriptions.Item label="分支">{snapshot.branch}</Descriptions.Item>
        <Descriptions.Item label="Chart 路径">{snapshot.chart_path}</Descriptions.Item>
        <Descriptions.Item label="Values 路径">{snapshot.file_path}</Descriptions.Item>
        <Descriptions.Item label="文件版本">
          <Typography.Text copyable>{snapshot.last_commit_id}</Typography.Text>
        </Descriptions.Item>
      </Descriptions>
      {snapshot.read_only_reason ? (
        <Alert type="warning" showIcon message={snapshot.read_only_reason} />
      ) : null}
      {!permitted ? (
        <Typography.Text type="secondary">
          仅有应用编辑和部署权限的应用负责人（owner）或管理员可提交。
        </Typography.Text>
      ) : null}
      {loadError ? <Alert type="error" message={loadError} /> : null}
      {commit ? (
        <Alert
          type="success"
          showIcon
          message="已提交到 GitLab"
          description={
            <>
              提交版本：<Typography.Text copyable>{commit}</Typography.Text>。集群同步结果请在
              ArgoCD 查看。
            </>
          }
        />
      ) : null}
      <Space wrap>
        {!editing ? (
          <Button
            disabled={!permitted || !!snapshot.read_only_reason}
            onClick={() => {
              setEditing(true)
              setCommit('')
            }}
          >
            编辑 values
          </Button>
        ) : (
          <>
            <Button
              type="primary"
              disabled={!dirty || !permitted || !!snapshot.read_only_reason}
              onClick={() => {
                mutation.reset()
                setReview(true)
              }}
            >
              同步 GitLab
            </Button>
            <Button
              onClick={() => {
                if (dirty)
                  Modal.confirm({
                    title: '放弃未提交的修改？',
                    onOk: () => {
                      setContent(snapshot.content)
                      setEditing(false)
                    },
                  })
                else setEditing(false)
              }}
            >
              取消编辑
            </Button>
          </>
        )}
        <Button
          loading={query.isFetching}
          disabled={mutation.isPending}
          onClick={() => {
            if (dirty)
              Modal.confirm({ title: '重新加载会丢弃未提交修改，是否继续？', onOk: reload })
            else void reload()
          }}
        >
          重新加载
        </Button>
        {dirty ? <Tag color="orange">未提交修改</Tag> : <Tag>与已加载版本一致</Tag>}
      </Space>
      {/* 原型：暗色主题 YAML 代码块，预览与编辑共用同一视觉 */}
      <Input.TextArea
        aria-label="values YAML"
        className="ud-yaml-dark"
        value={content}
        readOnly={!editing || mutation.isPending}
        spellCheck={false}
        onChange={(e) => setContent(e.target.value)}
        autoSize={{ minRows: 22, maxRows: 40 }}
        style={{ tabSize: 2 }}
      />
      <Modal
        title="确认同步 GitLab"
        open={review}
        width={1000}
        okText="确认提交"
        cancelText="返回编辑"
        confirmLoading={mutation.isPending}
        closable={!mutation.isPending}
        maskClosable={false}
        cancelButtonProps={{ disabled: mutation.isPending }}
        onCancel={() => setReview(false)}
        onOk={() => mutation.mutate()}
      >
        <Space direction="vertical" style={{ width: '100%' }} size={16}>
          <Alert
            type="warning"
            showIcon
            message={`提交到 ${snapshot.branch} 分支：${snapshot.file_path}`}
            description="开启 ArgoCD 自动同步时，此操作可能触发部署。服务端会校验 YAML、Helm 渲染及文件版本。"
          />
          <Input
            aria-label="提交说明"
            placeholder={`Update ${app.name} values`}
            value={commitMessage}
            maxLength={500}
            onChange={(e) => setCommitMessage(e.target.value)}
            disabled={mutation.isPending}
          />
          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(2,minmax(0,1fr))', gap: 12 }}>
            <div>
              <Typography.Text strong>修改前</Typography.Text>
              <Input.TextArea
                aria-label="修改前"
                readOnly
                value={snapshot.content}
                rows={14}
                style={{ fontFamily: 'monospace' }}
              />
            </div>
            <div>
              <Typography.Text strong>修改后</Typography.Text>
              <Input.TextArea
                aria-label="修改后"
                readOnly
                value={content}
                rows={14}
                style={{ fontFamily: 'monospace' }}
              />
            </div>
          </div>
          {mutation.isError ? (
            <Alert
              type="error"
              showIcon
              message={extractErrorMessage(mutation.error)}
              description="编辑内容已保留。若版本冲突，请先复制修改内容，再重新加载并合并。"
            />
          ) : null}
        </Space>
      </Modal>
    </Space>
  )
}
