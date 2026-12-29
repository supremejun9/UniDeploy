import { Tooltip } from 'antd'
import dayjs from 'dayjs'
import relativeTime from 'dayjs/plugin/relativeTime'
import 'dayjs/locale/zh-cn'
import { useEffect, useState } from 'react'

dayjs.extend(relativeTime)
dayjs.locale('zh-cn')

type TickFn = () => void
let subscribers: TickFn[] = []
let timer: ReturnType<typeof setInterval> | null = null

// 单例 60s ticker：N 个实例共享一个定时器，最后一个注销时清理
function subscribe(fn: TickFn): () => void {
  subscribers.push(fn)
  if (!timer) timer = setInterval(() => subscribers.forEach((f) => f()), 60_000)
  return () => {
    subscribers = subscribers.filter((f) => f !== fn)
    if (!subscribers.length && timer) {
      clearInterval(timer)
      timer = null
    }
  }
}

/** 相对时间 + Tooltip 绝对值 + 60s 自动刷新（批次 4.1）：替代散落的裸 format 与无 Tooltip 的 fromNow */
export default function RelativeTime({ value, suffix = '' }: { value: string; suffix?: string }) {
  const [, setTick] = useState(0)
  useEffect(() => subscribe(() => setTick((t) => t + 1)), [])
  const parsed = value ? dayjs(value) : null
  if (!parsed || !parsed.isValid()) {
    return <span>-</span>
  }
  return (
    <Tooltip title={parsed.format('YYYY-MM-DD HH:mm:ss')}>
      <span>
        {parsed.fromNow()}
        {suffix}
      </span>
    </Tooltip>
  )
}
