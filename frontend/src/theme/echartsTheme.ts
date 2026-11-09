// echarts 按需注册：仅折线/柱状图 + 用到的组件，替代全量引入（全量 min 后约占 1MB）
import * as echarts from 'echarts/core'
import { BarChart, LineChart } from 'echarts/charts'
import {
  GridComponent,
  LegendComponent,
  TooltipComponent,
} from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { colors, fontSans } from './tokens'

echarts.use([LineChart, BarChart, GridComponent, LegendComponent, TooltipComponent, CanvasRenderer])

let registered = false

// 图表统一主题：克制中性色板 + 白卡 tooltip + 淡化轴系 + 入场 stagger（60ms/系列项）。
// 页面一律 echarts.init(el, 'ud')，不得在 setOption 里私定品牌色。
export function ensureUdChartTheme(): void {
  if (registered) return
  echarts.registerTheme('ud', {
    color: [colors.primary, colors.success, colors.warning, colors.error, colors.neutral],
    textStyle: { fontFamily: fontSans },
    animationDuration: 600,
    animationDelay: (idx: number) => idx * 60,
    // 白卡 tooltip：与实色卡片体系同语言（细边 + 中性投影 + 8px 圆角）
    tooltip: {
      backgroundColor: '#FFFFFF',
      borderColor: '#E4E4E7',
      borderWidth: 1,
      padding: [8, 12],
      textStyle: { color: colors.textPrimary, fontSize: 12 },
      extraCssText: 'box-shadow: 0 4px 12px rgba(0, 0, 0, 0.08); border-radius: 8px;',
    },
    // 轴系淡化：轴线 zinc-200、刻度字 zinc-400、网格线 zinc-100
    xAxis: {
      axisLine: { lineStyle: { color: '#E4E4E7' } },
      axisTick: { show: false },
      axisLabel: { color: colors.textTertiary, fontSize: 11 },
      splitLine: { show: false },
    },
    yAxis: {
      axisLine: { show: false },
      axisTick: { show: false },
      axisLabel: { color: colors.textTertiary, fontSize: 11 },
      splitLine: { lineStyle: { color: '#F4F4F5' } },
    },
    legend: { textStyle: { color: colors.textSecondary, fontSize: 12 } },
  })
  registered = true
}

export { echarts }
