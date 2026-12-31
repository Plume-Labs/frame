// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { StatusPill } from '@/components/StatusPill'
import { useFindingSources } from '@/hooks/useFindingSources'
import { NavigationContext } from '@/hooks/useNavigation'
import { translate, translatePlural } from '@/i18n'
import { I18nContext } from '@/i18n/context'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

afterEach(() => vi.unstubAllGlobals())

const Pill = () => <StatusPill sources={useFindingSources(true)} />

describe('StatusPill', () => {
  it('reads what only the Overview used to: a failed update is not ok', async () => {
    const failed = {
      metadata: { name: 'u', namespace: 'n', creationTimestamp: '2026-01-01T00:00:00Z' },
      spec: { version: '9.9.9' },
      status: { phase: 'Failed' },
    }
    let updates: object[] = []
    vi.stubGlobal('fetch', vi.fn(async (url: RequestInfo | URL) =>
      new Response(JSON.stringify({ items: String(url).includes('hearthupdates') ? updates : [] }), { status: 200 })))
    // The other empty answers carry findings of their own: what counts is the one more.
    const issues = async () => {
      const container = document.createElement('div')
      const root = createRoot(container)
      await act(async () => {
        root.render(
          <NavigationContext.Provider value={{ screen: 'overview', navigate: () => {} }}>
            <Pill />
          </NavigationContext.Provider>,
        )
        await new Promise((resolve) => setTimeout(resolve, 50))
      })
      const text = container.querySelector('button')?.textContent ?? ''
      act(() => root.unmount())
      return Number(text.match(/^\d+/)?.[0] ?? 0)
    }
    const before = await issues()
    updates = [failed]
    expect(await issues()).toBe(before + 1)
  })

  it('describes an unknown status with its reasons, not in title alone', () => {
    const html = renderToStaticMarkup(
      <I18nContext.Provider
        value={{
          locale: 'en',
          setLocale: () => {},
          t: (k, p) => translate('en', k, p),
          tm: (m) => translate('en', m.key, m.params),
          tn: (b, c, p) => translatePlural('en', b, c, p),
        }}
      >
        <NavigationContext.Provider value={{ screen: 'overview', navigate: () => {} }}>
          <Pill />
        </NavigationContext.Provider>
      </I18nContext.Provider>,
    )
    const id = html.match(/aria-describedby="([^"]+)"/)![1]
    const described = html.split(`id="${id}"`)[1]
    expect(described).toContain(translate('en', 'ov.unread.loading', { list: '' }))
  })
})
