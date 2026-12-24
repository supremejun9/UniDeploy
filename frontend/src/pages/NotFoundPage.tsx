import { useNavigate } from 'react-router-dom'
import { Button, Result, Typography } from 'antd'
import { useThemeStore } from '../stores/themeStore'
import { gradients } from '../theme/tokens'

export default function NotFoundPage() {
  const navigate = useNavigate()
  const isDark = useThemeStore((s) => s.resolvedMode) === 'dark'
  return (
    <div
      className="ud-page-bg"
      style={{ minHeight: '100vh', display: 'flex', alignItems: 'center', justifyContent: 'center' }}
    >
      <Result
        icon={
          <Typography.Title
            data-testid="notfound-404"
            aria-hidden
            style={{
              fontSize: 96,
              margin: 0,
              background: isDark
                ? 'linear-gradient(90deg, #60A5FA 0%, #34D399 100%)'
                : gradients.brandWide,
              WebkitBackgroundClip: 'text',
              WebkitTextFillColor: 'transparent',
            }}
          >
            404
          </Typography.Title>
        }
        title="页面不存在或已被移动"
        subTitle="检查地址是否正确，或返回仪表盘继续工作"
        extra={
          <Button
            type="primary"
            size="large"
            className="ud-primary-btn"
            onClick={() => navigate('/dashboard')}
          >
            返回首页
          </Button>
        }
      />
    </div>
  )
}
