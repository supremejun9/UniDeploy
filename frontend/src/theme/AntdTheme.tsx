import type { ReactNode } from 'react'
import { ConfigProvider, theme as antdTheme } from 'antd'
import zhCN from 'antd/locale/zh_CN'
import { alpha, colors, fontSans, radius, sidebar, slate } from './tokens'
import { useThemeStore } from '../stores/themeStore'

// antd 主题唯一封装：全局 token + 组件级 token 都在此处，
// 页面代码通过 antd 组件默认样式即可获得浅色玻璃观感。
// 暗色模式：切 darkAlgorithm + colorBgBase 锚定 slate-900 派生（P1-5），
// 实色白容器/浅灰表头等浅色专属覆盖在暗色下让位于算法派生值。
export default function AntdTheme({ children }: { children: ReactNode }) {
  const mode = useThemeStore((s) => s.mode)
  const isDark = mode === 'dark'
  return (
    <ConfigProvider
      locale={zhCN}
      theme={{
        algorithm: isDark ? antdTheme.darkAlgorithm : antdTheme.defaultAlgorithm,
        token: {
          colorPrimary: colors.primary,
          colorInfo: colors.primary,
          colorLink: colors.primary,
          colorSuccess: colors.success,
          colorWarning: colors.warning,
          colorError: colors.error,
          borderRadius: radius.control,
          fontFamily: fontSans,
          // 信息密度基准对齐设计原型：正文 12px、控件高度 28px（原 text-xs + py-1.5）
          fontSize: 12,
          controlHeight: 28,
          wireframe: false,
          // 浅色：实色白容器（层次由卡片边框与中性阴影承担）+ 深色文字档；
          // 暗色：容器/文字底色都交给 darkAlgorithm 从 slate-900/浅色基底派生
          // （colorTextBase 若钉死深色，暗底下 antd 全部文字不可见）
          ...(isDark
            ? {
                colorBgBase: slate[900],
                colorTextBase: slate[200],
                colorTextSecondary: slate[400],
                colorTextTertiary: slate[500],
              }
            : {
                colorBgContainer: alpha.container,
                colorBgElevated: alpha.elevated,
                colorTextBase: colors.textPrimary,
                colorTextSecondary: colors.textSecondary,
                colorTextTertiary: colors.textTertiary,
              }),
        },
        components: {
          // 菜单选中底用主色极淡档（对齐 sidebar.selected 的 blue-50），圆角与控件一致（radius.control=8）
          Menu: {
            fontSize: 14,
            itemBorderRadius: 8,
            itemMarginInline: 8,
            itemSelectedBg: isDark ? 'rgba(37, 99, 235, 0.25)' : sidebar.selected,
            itemSelectedColor: colors.primary,
            activeBarBorderWidth: 0,
          },
          // 信息密度：表格行距对齐原型 p-3.5，表头灰底 + slate-400 小字（规范 bg-slate-50 text-slate-400）
          Table: {
            headerBg: isDark ? 'rgba(255, 255, 255, 0.04)' : slate[50],
            headerColor: colors.textTertiary,
            headerSplitColor: 'transparent',
            cellPaddingBlock: 14,
            cellPaddingInline: 14,
          },
          Card: { bodyPadding: 20, paddingLG: 20 },
        },
      }}
    >
      {children}
    </ConfigProvider>
  )
}
