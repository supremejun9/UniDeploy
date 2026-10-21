import { useLayoutEffect, type ReactNode } from 'react'
import { ConfigProvider, theme } from 'antd'
import zhCN from 'antd/locale/zh_CN'
import { alpha, colors, darkColors, fontSans, radius } from './tokens'
import { useThemeStore } from '../stores/themeStore'

// antd 主题唯一封装：全局 token + 组件级 token 都在此处，
// 页面代码通过 antd 组件默认样式即可获得浅色玻璃观感
export default function AntdTheme({ children }: { children: ReactNode }) {
  const mode = useThemeStore((state) => state.mode)
  const dark = mode === 'dark'
  useLayoutEffect(() => {
    document.documentElement.dataset.theme = mode
    document.documentElement.style.colorScheme = mode
  }, [mode])
  return (
    <ConfigProvider
      locale={zhCN}
      theme={{
        algorithm: dark ? theme.darkAlgorithm : theme.defaultAlgorithm,
        token: {
          colorPrimary: colors.primary,
          colorInfo: colors.primary,
          colorLink: colors.primary,
          colorSuccess: colors.success,
          colorWarning: colors.warning,
          colorError: colors.error,
          colorTextBase: dark ? darkColors.textPrimary : colors.textPrimary,
          colorTextSecondary: dark ? darkColors.textSecondary : colors.textSecondary,
          colorTextTertiary: dark ? darkColors.textTertiary : colors.textTertiary,
          colorTextDisabled: dark ? '#80808C' : '#718096',
          colorBgContainerDisabled: dark ? '#2A2A31' : '#E9EEF4',
          borderRadius: radius.control,
          fontFamily: fontSans,
          // 实色白容器：层次由卡片边框与中性阴影承担
          ...(dark ? { colorBgLayout: darkColors.page, colorBorder: darkColors.border } : {}),
          colorBgContainer: dark ? darkColors.container : alpha.container,
          colorBgElevated: dark ? darkColors.elevated : alpha.elevated,
          wireframe: false,
        },
        components: {
          // 菜单选中底用主色极淡档（antd 默认蓝 #E6F4FF 与 indigo 体系冲突），圆角与控件一致（radius.control=8）
          Menu: {
            itemBorderRadius: 8,
            itemMarginInline: 8,
            itemSelectedBg: 'rgba(79, 70, 229, 0.08)',
            itemSelectedColor: dark ? '#7AA7FF' : colors.primary,
            activeBarBorderWidth: 0,
          },
          Table: {
            headerBg: dark ? darkColors.tableHeader : alpha.primarySoftBg,
            headerSplitColor: 'transparent',
          },
          Card: { paddingLG: 20 },
        },
      }}
    >
      {children}
    </ConfigProvider>
  )
}
