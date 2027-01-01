// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'

import { useStorageDiagnostic } from './useStorageDiagnostic'
import type { AttentionItem } from '@/lib/storage-attention'

const list = vi.hoisted(() => vi.fn())
vi.mock('@/lib/hearthrack-sdk', async (original) => ({
  ...(await original<object>()),
  createHearthrackClient: () => ({
    cluster: { cephDiagnostic: async () => ({ prom: {}, pods: [], health: 'HEALTH_OK', healthDetails: {}, cephDevices: [] }) },
    machines: { list, watchPath: () => '' },
  }),
}))
Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

async function attention(): Promise<AttentionItem[]> {
  let out: AttentionItem[] = []
  function Probe() {
    out = useStorageDiagnostic(null).attention
    return null
  }
  const root = createRoot(document.createElement('div'))
  await act(async () => root.render(<Probe />))
  act(() => root.unmount())
  return out
}

it('counts a machine list that could not be read, and stays quiet when it could', async () => {
  list.mockResolvedValue([])
  expect(await attention()).toEqual([])
  list.mockRejectedValue(new Error('HTTP 503'))
  expect(await attention()).toMatchObject([{ severity: 'warning', code: 'machines-unreadable' }])
})
