import { StagedFlowContext } from './useStagedFlow'
import type { StagedFlowApi } from './useStagedFlow'

/** 泳道操作下发：仅导出组件，满足 react-refresh 约束 */
export function StagedFlowProvider({
  value,
  children,
}: {
  value: StagedFlowApi
  children: React.ReactNode
}) {
  return <StagedFlowContext.Provider value={value}>{children}</StagedFlowContext.Provider>
}
