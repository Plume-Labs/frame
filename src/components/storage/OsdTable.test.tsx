// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it } from 'vitest'

import { OsdTable } from './OsdTable'
import type { OsdRow } from '@/lib/ceph-diagnostic'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const row = (id: number, more: Partial<OsdRow> = {}) =>
  ({ id, name: `osd.${id}`, host: 'node', state: 'up-in', pod: null, pgs: 10, slowOps: 0, bluestoreSlow: 0, crushWeight: 1, usePct: 40, devices: [], deviceIds: [], stateDetail: '', disk: { kind: 'unknown', reason: { key: 'osd.pod.none' } }, ...more }) as OsdRow

describe('OsdTable on many OSDs', () => {
  it('does not fold a down or warning OSD', () => {
    const osds = Array.from({ length: 60 }, (_, i) => row(i))
    osds[55] = row(55, { slowOps: 5 })
    osds[58] = row(58, { state: 'down' })
    const c = document.createElement('div')
    act(() => createRoot(c).render(<OsdTable osds={osds} />))
    for (const name of ['osd.55', 'osd.58']) expect(c.textContent).toContain(name)
    expect(c.textContent).not.toContain('osd.59')
  })
})
