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
          // 菜单选中底用主色极淡档（antd 默认蓝 #E6F4FF 与 indigo 体系冲突），圆角与控件一致（radius.control=8）
          Menu: {
            itemBorderRadius: 8,
            itemMarginInline: 8,
            itemSelectedBg: 'rgba(79, 70, 229, 0.08)',
            itemSelectedColor: colors.primary,
            activeBarBorderWidth: 0,
          },
          // 信息密度：表格与卡片统一中密度（B 端信息密集场景），与 pill/圆角同体系
          Table: {
            headerBg: alpha.primarySoftBg,
            headerSplitColor: 'transparent',
            cellPaddingBlock: 12,
            cellPaddingInline: 12,
          },
          Card: { bodyPadding: 20, paddingLG: 20 },
        },
      }}
    >
      {children}
    </ConfigProvider>
  )
}
