import { describe, expect, it } from 'vitest'

import { joinFleet } from './fleet'

const machine = (name: string, nodeRef = '') => ({ name, nodeRef }) as never
const node = (name: string) => ({ name }) as never

describe('joinFleet', () => {
  const machines = [machine('m-linked', 'n-linked'), machine('m-bare'), machine('m-lost', 'n-gone')]
  const nodes = [node('n-linked'), node('n-bare')]
  const rows = joinFleet(machines, nodes)

  it('keeps every machine and every node', () => {
    for (const m of machines) expect(rows.some((r) => r.machine === m)).toBe(true)
    for (const n of nodes) expect(rows.some((r) => r.node === n)).toBe(true)
  })

  it('joins only on nodeRef, and never shows a joined node twice', () => {
    for (const r of rows) if (r.machine && r.node) expect((r.machine as { nodeRef: string }).nodeRef).toBe(r.node.name)
    expect(rows.filter((r) => r.node === nodes[0])).toHaveLength(1)
  })

  it('gives each machine naming the same node its own row', () => {
    const shared = [machine('m-a', 'n-linked'), machine('m-b', 'n-linked')]
    const joined = joinFleet(shared, nodes).filter((r) => r.node === nodes[0])
    expect(joined.map((r) => r.machine)).toEqual(shared)
  })

  it('attaches only an install still under way, to its own machine', () => {
    const install = (machineRef: string, phase: string) => ({ machineRef, phase }) as never
    const joined = joinFleet(machines, nodes, [
      install('m-bare', 'Preparing'),
      install('m-linked', 'Ready'),
      install('m-lost', 'Failed'),
    ])
    expect(joined.filter((r) => r.install).map((r) => (r.machine as { name: string }).name)).toEqual(['m-bare'])
  })
})
