// echarts 按需注册：仅折线/柱状图 + 用到的组件，替代全量引入（全量 min 后约占 1MB）
import * as echarts from 'echarts/core'
import { BarChart, LineChart } from 'echarts/charts'
import {
  GridComponent,
  LegendComponent,
  TooltipComponent,
} from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { chartTheme, fontSans } from './tokens'

echarts.use([LineChart, BarChart, GridComponent, LegendComponent, TooltipComponent, CanvasRenderer])

export type ChartThemeMode = 'light' | 'dark'

// 亮/暗各注册一套主题名。canvas 不吃 CSS 变量，主题色必须直接给 hex，
// 由调用方按当前 data-theme 选择主题名：echarts.init(el, chartThemeName(mode))。
const THEME_NAME: Record<ChartThemeMode, string> = { light: 'ud-light', dark: 'ud-dark' }

// 图表统一主题：克制中性色板 + 卡片同色 tooltip + 淡化轴系 + 入场 stagger（60ms/系列项）。
// 所有色值统一取 chartTheme[mode]（tokens.ts 的单一来源），此处不再手写 hex。
function buildTheme(mode: ChartThemeMode) {
  const t = chartTheme[mode]
  return {
    color: t.series,
    textStyle: { fontFamily: fontSans },
    animationDuration: 600,
    animationDelay: (idx: number) => idx * 60,
    // 卡片同色 tooltip：亮色白卡、暗色深卡，与实色卡片体系同语言
    tooltip: {
      backgroundColor: t.tooltipBg,
      borderColor: t.tooltipBorder,
      borderWidth: 1,
      padding: [8, 12],
      textStyle: { color: t.tooltipText, fontSize: 12 },
      extraCssText: 'box-shadow: 0 4px 12px rgba(0, 0, 0, 0.08); border-radius: 8px;',
    },
    // 轴系淡化：亮色 zinc-200/100，暗色中性深灰
    xAxis: {
      axisLine: { lineStyle: { color: t.axisLine } },
      axisTick: { show: false },
      axisLabel: { color: t.axisLabel, fontSize: 11 },
      splitLine: { show: false },
    },
    yAxis: {
      axisLine: { show: false },
      axisTick: { show: false },
      axisLabel: { color: t.axisLabel, fontSize: 11 },
      splitLine: { lineStyle: { color: t.splitLine } },
    },
    legend: { textStyle: { color: t.legendText, fontSize: 12 } },
  }
}

const registered = new Set<ChartThemeMode>()

// 幂等注册指定主题；图表 init 前调用。切换主题时用另一套主题名重新 init。
export function ensureUdChartTheme(mode: ChartThemeMode = 'light'): void {
  if (registered.has(mode)) return
  echarts.registerTheme(THEME_NAME[mode], buildTheme(mode))
  registered.add(mode)
}

/** 当前模式对应的 echarts 主题名，供 echarts.init(el, name) 使用。 */
export function chartThemeName(mode: ChartThemeMode): string {
  return THEME_NAME[mode]
}

export { echarts }
