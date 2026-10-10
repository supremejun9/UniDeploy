import { Navigate, createBrowserRouter } from 'react-router-dom'
import ProtectedRoute from '../components/ProtectedRoute'
import PermRoute from '../components/PermRoute'
import { PERM } from '../auth/permissions'
import MainLayout from '../layouts/MainLayout'
import LoginPage from '../pages/LoginPage'
import OAuthCallbackPage from '../pages/OAuthCallbackPage'
import DashboardPage from '../pages/Dashboard'
import NotFoundPage from '../pages/NotFoundPage'
import ApplicationListPage from '../pages/applications/ApplicationListPage'
import ApplicationDetailPage from '../pages/applications/ApplicationDetail'
import DeploymentConsolePage from '../pages/DeploymentConsole'
import RecordsPage from '../pages/RecordsPage'
import TakeoverPreviewPage from '../pages/takeover/TakeoverPreviewPage'
import TakeoverTaskPage from '../pages/takeover/TakeoverTaskPage'
import PendingApprovalsPage from '../pages/PendingApprovals'
import ArtifactsPage from '../pages/Artifacts'
import EnvironmentsPage from '../pages/Environments'
import SettingsPage from '../pages/settings/SettingsPage'

export const router = createBrowserRouter([
  { path: '/login', element: <LoginPage /> },
  { path: '/oauth2/callback', element: <OAuthCallbackPage /> },
  {
    path: '/',
    element: <ProtectedRoute />,
    children: [
      {
        element: <MainLayout />,
        children: [
          { index: true, element: <DashboardPage /> },
          { path: 'dashboard', element: <DashboardPage /> },
          { path: 'applications', element: <ApplicationListPage /> },
          { path: 'applications/:id', element: <ApplicationDetailPage /> },
          { path: 'deployments', element: <DeploymentConsolePage /> },
          // 旧路由兼容：部署历史与构建记录合并为发布记录聚合页
          { path: 'deployments/history', element: <Navigate to="/records?tab=deploys" replace /> },
          { path: 'pipelines', element: <Navigate to="/records?tab=builds" replace /> },
          { path: 'records', element: <RecordsPage /> },
          {
            path: 'takeover/tasks/:id',
            element: <PermRoute perm={PERM.DeploymentsView} />,
            children: [{ index: true, element: <TakeoverTaskPage /> }],
          },
          {
            path: 'deployments/pending-approvals',
            element: <PermRoute perm={PERM.ApprovalsView} />,
            children: [{ index: true, element: <PendingApprovalsPage /> }],
          },
          { path: 'artifacts', element: <ArtifactsPage /> },
          {
            path: 'environments',
            element: <PermRoute perm={PERM.EnvironmentsView} />,
            children: [{ index: true, element: <EnvironmentsPage /> }],
          },
          {
            path: 'settings',
            // 聚合页任一分区可见即可进入：设置管理、用户管理、接管存量（deployments:create）
            element: (
              <PermRoute
                perms={[PERM.SettingsManage, PERM.UsersManage, PERM.DeploymentsCreate]}
              />
            ),
            children: [{ index: true, element: <SettingsPage /> }],
          },
          // 旧接管独立入口保留重定向：书签/旧链接收敛到系统设置分区；
          // preview 等子页面仍走独立路由（由设置分区内的工作台跳转进入）
          {
            path: 'takeover',
            element: <PermRoute perm={PERM.DeploymentsCreate} />,
            children: [
              { index: true, element: <Navigate to="/settings?tab=takeover" replace /> },
              { path: 'preview', element: <TakeoverPreviewPage /> },
            ],
          },
          // 旧设置子路径保留重定向：书签/分享链接统一收敛到聚合页对应分区
          {
            path: 'settings/notifications',
            element: <Navigate to="/settings?tab=notifications" replace />,
          },
          { path: 'settings/ldap', element: <Navigate to="/settings?tab=ldap" replace /> },
          { path: 'settings/roles', element: <Navigate to="/settings?tab=roles" replace /> },
          { path: 'settings/swr', element: <Navigate to="/settings?tab=swr" replace /> },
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
