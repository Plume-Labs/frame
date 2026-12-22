// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { TopBar } from '@/components/TopBar'
import { SidebarProvider } from '@/components/ui/sidebar'
import { NavigationContext } from '@/hooks/useNavigation'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

afterEach(() => vi.unstubAllGlobals())

describe('TopBar', () => {
  it('reads each source once for the pill and the tray, and no config audit', async () => {
    const urls: string[] = []
    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
    vi.stubGlobal('fetch', vi.fn(async (url: RequestInfo | URL) => {
      urls.push(String(url))
      return new Response(JSON.stringify({ items: [] }), { status: 200 })
    }))
    const root = createRoot(document.createElement('div'))
    await act(async () => {
      root.render(
        <NavigationContext.Provider value={{ screen: 'overview', navigate: () => {} }}>
          <SidebarProvider>
            <TopBar title="t" description="d" onPasskeys={() => {}} onSignOut={() => {}} />
          </SidebarProvider>
        </NavigationContext.Provider>,
      )
      await new Promise((resolve) => setTimeout(resolve, 50))
    })
    act(() => root.unmount())
    for (const kind of ['frameinstalls', 'frameosdreplacements', 'frameupdates', 'vulnerabilityreports']) {
      expect(urls.filter((u) => u.includes(kind)), kind).toHaveLength(1)
    }
    expect(urls.filter((u) => u.includes('configauditreports'))).toEqual([])
  })
})
