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
          // 信息密度基准对齐设计原型：正文 12px、控件高度 28px（原 text-xs + py-1.5）
          fontSize: 12,
          controlHeight: 28,
          // 实色白容器：层次由卡片边框与中性阴影承担
          colorBgContainer: alpha.container,
          colorBgElevated: alpha.elevated,
          wireframe: false,
        },
        components: {
          // 菜单选中底用主色极淡档（antd 默认蓝 #E6F4FF 与 indigo 体系冲突），圆角与控件一致（radius.control=8）
          Menu: {
            fontSize: 14,
            itemBorderRadius: 8,
            itemMarginInline: 8,
            itemSelectedBg: 'rgba(79, 70, 229, 0.08)',
            itemSelectedColor: colors.primary,
            activeBarBorderWidth: 0,
          },
          // 信息密度：表格行距对齐原型 p-3.5，表头灰底次级色（原 bg-slate-50 text-slate-500）
          Table: {
            headerBg: '#F8FAFC',
            headerColor: colors.textSecondary,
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
