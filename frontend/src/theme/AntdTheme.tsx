import type { ReactNode } from 'react'
import { ConfigProvider, theme as antdTheme } from 'antd'
import type { ThemeConfig } from 'antd'
import zhCN from 'antd/locale/zh_CN'
import { alpha, colors, darkSemantic, fontMono, fontSans, radius, slate } from './tokens'
import { resolveTheme, useThemeStore } from '../stores/themeStore'
import type { Density } from '../stores/themeStore'

// antd 主题唯一封装：全局 token + 组件级 token 都在此处，
// 页面代码通过 antd 组件默认样式即可获得浅色玻璃观感。
// 暗色模式：切 darkAlgorithm + colorBgBase 锚定 slate-900 派生（P1-5），
// 实色白容器/浅灰表头等浅色专属覆盖在暗色下让位于算法派生值。
function buildTheme(isDark: boolean, density: Density = 'compact'): ThemeConfig {
  const comfortable = density === 'comfortable'
  return {
    algorithm: isDark ? antdTheme.darkAlgorithm : antdTheme.defaultAlgorithm,
    token: {
      colorPrimary: colors.primary,
      colorInfo: colors.primary,
      // 语义色/链接在暗色换 400 档，与 tokens.ts darkSemantic 对齐，保证深底小字对比度
      colorLink: isDark ? darkSemantic.primaryText : colors.primary,
      colorSuccess: isDark ? darkSemantic.success : colors.success,
      colorWarning: isDark ? darkSemantic.warning : colors.warning,
      colorError: isDark ? darkSemantic.error : colors.error,
      borderRadius: radius.control,
      fontFamily: fontSans,
      fontFamilyCode: fontMono,
      // 密度档位仅调节字号与表格行距；控件基准高度统一升级至 32px（舒适档 34px），消除 28px 局促感
      fontSize: comfortable ? 14 : 13,
      controlHeight: comfortable ? 34 : 32,
      wireframe: false,
      // 浅色：实色白容器（层次由卡片边框与中性阴影承担）+ 深色文字档；
      // 暗色：全部钉死中性灰（hue≈0）—— antd darkAlgorithm 默认从 slate-900(#0F172A)
      // 派生蓝灰背景，必须覆盖 colorBgBase/Layout/Container/Elevated/Spotlight 五个核心档
      // 才能让 Table/Card/Modal/Drawer 等组件不被染蓝
      ...(isDark
        ? {
            colorBgBase: '#141414',
            colorBgLayout: '#0a0a0a',
            colorBgContainer: '#1a1a1a',
            colorBgElevated: '#1f1f1f',
            colorBgSpotlight: '#262626',
            colorTextBase: '#e5e5e5',
            colorTextSecondary: '#a3a3a3',
            colorTextTertiary: '#8a8a8a',
            colorBorder: '#262626',
            colorBorderSecondary: '#1f1f1f',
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
      // 菜单选中态：左侧 2px 品牌蓝条 + 透明背景 + 文字加深
      // （activeBarPosition=right 但我们直接在 motion.css 里用 ::before 画 2px 左条，
      //   activeBarBorderWidth 改 2、itemSelectedBg 设 transparent 即可）
      Menu: {
        fontSize: comfortable ? 14 : 13.5,
        itemBorderRadius: 8,
        itemMarginInline: 8,
        itemSelectedBg: 'transparent',
        itemSelectedColor: isDark ? '#e5e5e5' : '#0f172a',
        activeBarBorderWidth: 0,
        itemHoverBg: isDark ? 'rgba(255,255,255,0.04)' : 'rgba(15,23,42,0.04)',
      },
      // 表格密度收紧：cellPaddingBlock 14→10，同屏多显示约 1 行
      // 表头 padding 由 motion.css .ant-table-thead > tr > th 覆盖（antd Table 5 无 headerPaddingBlock token）
      Table: {
        headerBg: isDark ? '#1f1f1f' : slate[50],
        headerColor: isDark ? '#a3a3a3' : colors.textTertiary,
        headerSplitColor: 'transparent',
        cellPaddingBlock: comfortable ? 14 : 10,
        cellPaddingInline: comfortable ? 16 : 14,
        rowHoverBg: isDark ? 'rgba(255,255,255,0.04)' : 'rgba(15,23,42,0.04)',
      },
      // 设置页 Info Bar：antd 默认蓝底太扎眼。改中性灰底 + 左侧 3px 品牌蓝条
      // （success/warning/error 保留 antd 默认饱和色，只动 info）
      Alert: {
        // antd 5 Alert 没有 type-specific token；用 class 覆盖，
        // 这里先把 border color 改成中性灰，左侧蓝条由 motion.css .ant-alert-info::before 画
        colorInfoBg: isDark ? '#171717' : '#f8fafc',
        colorInfoBorder: isDark ? '#262626' : '#e2e8f0',
        colorInfoText: isDark ? '#a3a3a3' : '#475569',
      },
      Card: { bodyPadding: 20, paddingLG: 20 },
      Checkbox: { borderRadiusSM: 4 },
      Modal: {
        contentBg: isDark ? '#1f1f1f' : '#ffffff',
        headerBg: isDark ? '#1f1f1f' : '#ffffff',
        footerBg: 'transparent',
      },
      Drawer: {
        colorBgElevated: isDark ? '#1f1f1f' : '#ffffff',
      },
    },
  }
}

// 静态 message / Modal.confirm 等命令式浮层不消费 React Context，
// 用 holderRender 包一层 ConfigProvider，确保暗色下浮层不再是浅色。
// 回调在每次打开时执行，读取当前主题，无需在切换主题时重新注册。
ConfigProvider.config({
  holderRender: (children) => (
    <ConfigProvider
      locale={zhCN}
      button={{ autoInsertSpace: false }}
      theme={buildTheme(
        resolveTheme(useThemeStore.getState().mode) === 'dark',
        useThemeStore.getState().density,
      )}
    >
      {children}
    </ConfigProvider>
  ),
})

export default function AntdTheme({ children }: { children: ReactNode }) {
  const mode = useThemeStore((s) => s.mode)
  const resolvedMode = useThemeStore((s) => s.resolvedMode)
  const density = useThemeStore((s) => s.density)
  // 跟随系统时用解析后的配色；手动浅/暗直接取 mode（保持既有测试语义）
  const isDark = mode === 'system' ? resolvedMode === 'dark' : mode === 'dark'
  return (
    <ConfigProvider locale={zhCN} button={{ autoInsertSpace: false }} theme={buildTheme(isDark, density)}>
      {children}
    </ConfigProvider>
  )
}
