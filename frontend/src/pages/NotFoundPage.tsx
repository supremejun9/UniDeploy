import { useNavigate } from 'react-router-dom'
import { Button, Result, Typography } from 'antd'
import { gradients } from '../theme/tokens'

export default function NotFoundPage() {
  const navigate = useNavigate()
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
              background: gradients.brandWide,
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
