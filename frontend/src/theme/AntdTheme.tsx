import type { ReactNode } from 'react'
import { ConfigProvider } from 'antd'
import zhCN from 'antd/locale/zh_CN'
import { alpha, colors, fontSans, radius } from './tokens'

// antd 主题唯一封装：全局 token + 组件级 token 都在此处，
// 页面代码通过 antd 组件默认样式即可获得浅色玻璃观感
export default function AntdTheme({ children }: { children: ReactNode }) {
  return (
    <ConfigProvider
      locale={zhCN}
      theme={{
        token: {
          colorPrimary: colors.primary,
          colorInfo: colors.primary,
          colorLink: colors.primary,
          colorSuccess: colors.success,
          colorWarning: colors.warning,
          colorError: colors.error,
          colorTextBase: colors.textPrimary,
          colorTextSecondary: colors.textSecondary,
          colorTextTertiary: colors.textTertiary,
          borderRadius: radius.control,
          fontFamily: fontSans,
          // 实色白容器：层次由卡片边框与中性阴影承担
          colorBgContainer: alpha.container,
          colorBgElevated: alpha.elevated,
          wireframe: false,
        },
        components: {
          // 菜单项圆角与控件圆角一致（radius.control=8）
          Menu: { itemBorderRadius: 8, itemMarginInline: 8 },
          Table: { headerBg: alpha.primarySoftBg, headerSplitColor: 'transparent' },
          Card: { paddingLG: 20 },
        },
      }}
    >
      {children}
    </ConfigProvider>
  )
}
