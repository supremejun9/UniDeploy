import { describe, expect, it, beforeEach } from 'vitest'
import { memo, useState } from 'react'
import { render, screen, fireEvent } from '@testing-library/react'
import { StagedFlowContext, useOptionalStagedFlow, useStagedFlow } from './useStagedFlow'

const counts = new Map<string, number>()

const ProbeNode = memo(function ProbeNode({ nodeName }: { nodeName: string }) {
  useOptionalStagedFlow()
  counts.set(nodeName, (counts.get(nodeName) ?? 0) + 1)
  return <div data-testid={`probe-${nodeName}`}>{nodeName}</div>
})

function Harness() {
  const flow = useStagedFlow()
  const [modalOpen, setModalOpen] = useState(false)
  return (
    <StagedFlowContext.Provider value={flow}>
      <button type="button" data-testid="toggle-ui" onClick={() => setModalOpen((v) => !v)}>
        {modalOpen ? 'close' : 'open'}
      </button>
      <ProbeNode nodeName="a-1" />
      <ProbeNode nodeName="c-1" />
    </StagedFlowContext.Provider>
  )
}

beforeEach(() => {
  counts.clear()
})

describe('StagedFlow context 稳定壳渲染探针', () => {
  it('纯 UI 重渲染不通过 StagedFlowContext 广播触发无关 memo 节点重渲染', () => {
    render(<Harness />)
    expect(screen.getByTestId('probe-a-1')).toBeInTheDocument()
    const before = new Map(counts)
    expect(before.get('a-1')).toBe(1)
    expect(before.get('c-1')).toBe(1)

    fireEvent.click(screen.getByTestId('toggle-ui'))
    expect(counts.get('a-1')).toBe(before.get('a-1'))
    expect(counts.get('c-1')).toBe(before.get('c-1'))

    fireEvent.click(screen.getByTestId('toggle-ui'))
    expect(counts.get('a-1')).toBe(before.get('a-1'))
    expect(counts.get('c-1')).toBe(before.get('c-1'))
  })
})
