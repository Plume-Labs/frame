// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { OverviewView } from './OverviewView'
import { NavigationContext } from '@/hooks/useNavigation'
import { translate } from '@/i18n'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

vi.mock('@/lib/k8s-watch', () => ({ watchPaths: () => () => {}, pollInterval: () => () => {} }))

afterEach(() => vi.unstubAllGlobals())

describe('OverviewView', () => {
  it('never says all is well when nothing could be read', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => Promise.reject(new Error('down'))))
    const container = document.createElement('div')
    const root = createRoot(container)
    await act(async () => {
      root.render(
        <NavigationContext.Provider value={{ screen: 'overview', navigate: () => {} }}>
          <OverviewView />
        </NavigationContext.Provider>,
      )
      await new Promise((resolve) => setTimeout(resolve, 50))
    })
    const text = container.textContent ?? ''
    expect(text).toContain(translate('en', 'ov.cannotSay', { note: '' }).split(':')[0])
    for (const key of ['ov.verdict.ok', 'ov.todo.none', 'ov.ongoing.none'] as const) {
      expect(text).not.toContain(translate('en', key))
    }
    act(() => root.unmount())
  })
})
