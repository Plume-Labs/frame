// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { MachineDisksPanel } from './MachineDisksPanel'
import { translate } from '@/i18n'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

vi.mock('@/lib/k8s-watch', () => ({ watchPaths: () => () => {}, pollInterval: () => () => {} }))

afterEach(() => vi.unstubAllGlobals())

describe('MachineDisksPanel', () => {
  it('never claims agreement when the BMC lists no drive', async () => {
    const machine = {
      metadata: { name: 'node-a', namespace: 'hearthrack' },
      status: { inventory: { drives: [] }, storage: { observed: [], divergences: [] } },
    }
    vi.stubGlobal('fetch', vi.fn(async (url: RequestInfo | URL) =>
      new Response(JSON.stringify({ items: String(url).includes('hearthmachines') ? [machine] : [] }), { status: 200 }),
    ))
    const container = document.createElement('div')
    const root = createRoot(container)
    const settle = () => new Promise((resolve) => setTimeout(resolve, 50))
    await act(async () => {
      root.render(<MachineDisksPanel />)
      await settle()
    })
    await act(async () => {
      Array.from(container.querySelectorAll('button')).find((b) => b.textContent?.includes('node-a'))!.click()
      await settle()
    })
    const text = container.textContent ?? ''
    expect(text).toContain(translate('en', 'mdp.noBmcDisk'))
    expect(text).toContain(translate('en', 'mdp.noBmcDiskDetail'))
    expect(text).not.toContain(translate('en', 'mdp.noDivergenceDetail'))
    expect(text).not.toContain(translate('en', 'mdp.noDivergence'))
    act(() => root.unmount())
  })
})
