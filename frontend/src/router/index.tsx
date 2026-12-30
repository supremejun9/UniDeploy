import { lazy } from 'react'
import { Navigate, createBrowserRouter, useLocation } from 'react-router-dom'
import type { RecordsTab } from '../utils/params'
import ProtectedRoute from '../components/ProtectedRoute'
import PermRoute from '../components/PermRoute'
import FeatureRoute from '../components/FeatureRoute'
import LazyPage from '../components/LazyPage'
import { PERM } from '../auth/permissions'
import MainLayout from '../layouts/MainLayout'
import LoginPage from '../pages/LoginPage'
import OAuthCallbackPage from '../pages/OAuthCallbackPage'
import NotFoundPage from '../pages/NotFoundPage'

// 页面组件按路由懒加载：首屏只拉取当前页面代码，
// echarts/xterm/设置分区等重依赖随对应 chunk 分散加载
const DashboardPage = lazy(() => import('../pages/Dashboard'))
const ApplicationListPage = lazy(() => import('../pages/applications/ApplicationListPage'))
const ApplicationDetailPage = lazy(() => import('../pages/applications/ApplicationDetail'))
const DeploymentConsolePage = lazy(() => import('../pages/DeploymentConsole'))
const DeploymentDetailPage = lazy(() => import('../pages/DeploymentDetailPage'))
const BuildDetailPage = lazy(() => import('../pages/BuildDetailPage'))
const RecordsPage = lazy(() => import('../pages/RecordsPage'))
const TakeoverPage = lazy(() => import('../pages/takeover/TakeoverPage'))
const TakeoverPreviewPage = lazy(() => import('../pages/takeover/TakeoverPreviewPage'))
const TakeoverTaskPage = lazy(() => import('../pages/takeover/TakeoverTaskPage'))
const PendingApprovalsPage = lazy(() => import('../pages/PendingApprovals'))
const ArtifactsPage = lazy(() => import('../pages/Artifacts'))
const EnvironmentsPage = lazy(() => import('../pages/Environments'))
const SettingsPage = lazy(() => import('../pages/settings/SettingsPage'))
const PipelineDagEditorPage = lazy(() => import('../pages/PipelineDagEditorPage'))
const PipelineDagRunPage = lazy(() => import('../pages/PipelineDagRunPage'))
const ReleaseTrainsPage = lazy(() => import('../pages/ReleaseTrains'))
const HomePage = lazy(() => import('../pages/HomePage'))
const DocsPage = lazy(() => import('../pages/DocsPage'))

// eslint-disable-next-line react-refresh/only-export-components -- 保留在受保护路由内，只替换旧入口的历史项。
function LegacyRecordsRedirect({ tab }: { tab: RecordsTab }) {
  const { search } = useLocation()
  const params = new URLSearchParams(search)
  const deploymentId = tab === 'deploys' ? params.get('id') : null
  if (deploymentId) {
    return <Navigate to={`/deployments/${encodeURIComponent(deploymentId)}`} replace />
  }
  params.set('tab', tab)
  return <Navigate to={`/records?${params}`} replace />
}

export const router = createBrowserRouter(
  [
    { path: '/home', element: <LazyPage><HomePage /></LazyPage> },
    { path: '/docs', element: <LazyPage><DocsPage /></LazyPage> },
    { path: '/docs/:slug', element: <LazyPage><DocsPage /></LazyPage> },
    { path: '/login', element: <LoginPage /> },
    { path: '/oauth2/callback', element: <OAuthCallbackPage /> },
  {
    path: '/',
    element: <ProtectedRoute />,
    children: [
      {
        element: <MainLayout />,
        children: [
          { index: true, element: <LazyPage><DashboardPage /></LazyPage> },
          { path: 'dashboard', element: <LazyPage><DashboardPage /></LazyPage> },
          {
            path: 'applications',
            element: <PermRoute perm={PERM.ApplicationsView} />,
            children: [{ index: true, element: <LazyPage><ApplicationListPage /></LazyPage> }],
          },
          {
            path: 'applications/:id',
            element: <PermRoute perm={PERM.ApplicationsView} />,
            children: [{ index: true, element: <LazyPage><ApplicationDetailPage /></LazyPage> }],
          },
          {
            path: 'deployments',
            element: <PermRoute perm={PERM.DeploymentsView} />,
            children: [{ index: true, element: <LazyPage><DeploymentConsolePage /></LazyPage> }],
          },
          {
            path: 'deployments/:id',
            element: <PermRoute perm={PERM.DeploymentsView} />,
            children: [{ index: true, element: <LazyPage><DeploymentDetailPage /></LazyPage> }],
          },
          {
            path: 'release-trains',
            element: <PermRoute perm={PERM.DeploymentsView} />,
            children: [{ index: true, element: <LazyPage><ReleaseTrainsPage /></LazyPage> }],
          },
          {
            path: 'builds/:id',
            element: <PermRoute perm={PERM.PipelinesView} />,
            children: [{ index: true, element: <LazyPage><BuildDetailPage /></LazyPage> }],
          },
          {
            path: 'pipelines/dag/:pipelineId/edit',
            element: <PermRoute perm={PERM.PipelinesConfigure} />,
            children: [{ index: true, element: <LazyPage><PipelineDagEditorPage /></LazyPage> }],
          },
          {
            path: 'pipelines/dag-runs/:runId',
            element: <PermRoute perm={PERM.PipelinesView} />,
            children: [{ index: true, element: <LazyPage><PipelineDagRunPage /></LazyPage> }],
          },
          { path: 'deployments/history', element: <LegacyRecordsRedirect tab="deploys" /> },
          { path: 'pipelines', element: <LegacyRecordsRedirect tab="builds" /> },
          {
            path: 'records',
            element: <PermRoute perms={[PERM.PipelinesView, PERM.DeploymentsView]} />,
            children: [{ index: true, element: <LazyPage><RecordsPage /></LazyPage> }],
          },
          {
            path: 'takeover/tasks/:id',
            element: <PermRoute perm={PERM.DeploymentsView} opsOrEnvManageOnly />,
            children: [{ index: true, element: <LazyPage><TakeoverTaskPage /></LazyPage> }],
          },
          {
            path: 'approvals',
            element: <Navigate to="/deployments/pending-approvals" replace />,
          },
          {
            path: 'deployments/pending-approvals',
            element: <PermRoute perm={PERM.ApprovalsView} />,
            children: [{ index: true, element: <LazyPage><PendingApprovalsPage /></LazyPage> }],
          },
          {
            path: 'artifacts',
            element: (
              <FeatureRoute
                feature="artifacts_enabled"
                title="制品管理未开启"
                description="当前平台未启用内置制品库（artifacts_enabled = false），如需使用请联系管理员开启。"
              />
            ),
            children: [
              {
                element: <PermRoute perm={PERM.ArtifactsView} />,
                children: [{ index: true, element: <LazyPage><ArtifactsPage /></LazyPage> }],
              },
            ],
          },
          {
            path: 'environments',
            element: <PermRoute perm={PERM.EnvironmentsView} opsOrEnvManageOnly />,
            children: [{ index: true, element: <LazyPage><EnvironmentsPage /></LazyPage> }],
          },
          {
            path: 'settings',
            // 聚合页任一分区可见即可进入：设置管理、用户管理、审计日志查看（settings:view）
            element: (
              <PermRoute perms={[PERM.SettingsManage, PERM.UsersManage, PERM.SettingsView]} />
            ),
            children: [{ index: true, element: <LazyPage><SettingsPage /></LazyPage> }],
          },
          // 接管工作台独立入口（S1 从系统设置迁出）：deployments:create 即可见；
          // preview/tasks 子页面由工作台跳转进入
          {
            path: 'takeover',
            element: <PermRoute perm={PERM.DeploymentsCreate} opsOrEnvManageOnly />,
            children: [
              { index: true, element: <LazyPage><TakeoverPage /></LazyPage> },
              { path: 'preview', element: <LazyPage><TakeoverPreviewPage /></LazyPage> },
            ],
          },
          // 旧设置子路径保留重定向：书签/分享链接统一收敛到聚合页对应分区
          {
            path: 'settings/notifications',
            element: <Navigate to="/settings?tab=notifications" replace />,
          },
          { path: 'settings/ldap', element: <Navigate to="/settings?tab=ldap" replace /> },
          { path: 'settings/roles', element: <Navigate to="/settings?tab=roles" replace /> },
          // 华为云 SWR 独立设置已下线，统一收敛到镜像凭证
          { path: 'settings/swr', element: <Navigate to="/settings?tab=credentials" replace /> },
          { path: 'settings/jenkins', element: <Navigate to="/settings?tab=jenkins" replace /> },
          {
            path: 'settings/credentials',
            element: <Navigate to="/settings?tab=credentials" replace />,
          },
          {
            path: 'settings/gitlab',
            element: <Navigate to="/settings?tab=gitlab" replace />,
          },
          {
            path: 'settings/users',
            element: <PermRoute perm={PERM.UsersManage} />,
            children: [{ index: true, element: <Navigate to="/settings?tab=users" replace /> }],
          },
        ],
      },
    ],
  },
  { path: '*', element: <NotFoundPage /> },
])
