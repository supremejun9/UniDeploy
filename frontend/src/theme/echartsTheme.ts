import * as echarts from 'echarts'
import { colors, fontSans } from './tokens'

let registered = false

// 图表统一主题：品牌色系 + 统一字族 + 入场 stagger（60ms/系列项）。
// 页面一律 echarts.init(el, 'ud')，不得在 setOption 里私定品牌色。
export function ensureUdChartTheme(): void {
  if (registered) return
  echarts.registerTheme('ud', {
    color: [colors.primary, colors.success, colors.accent, colors.warning, colors.error],
    textStyle: { fontFamily: fontSans },
    animationDuration: 600,
    animationDelay: (idx: number) => idx * 60,
  })
  registered = true
}
