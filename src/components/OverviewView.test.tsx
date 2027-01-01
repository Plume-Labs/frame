// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { OverviewView } from './OverviewView'
import { NavigationContext } from '@/hooks/useNavigation'
import { translate } from '@/i18n'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const watched = vi.hoisted(() => new Map<string, () => void>())
vi.mock('@/lib/k8s-watch', () => ({
  watchPaths: (paths: string[], changed: () => void) => {
    for (const p of paths) watched.set(p, changed)
    return () => {}
  },
  pollInterval: () => () => {},
}))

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

  it('does not say all is well over a source that is not there', async () => {
    // Every list answers empty, so no Alertmanager pod is serving.
    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ items: [] }), { status: 200 })))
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
    const verdict = container.querySelector('[role="status"]')?.textContent ?? ''
    expect(verdict).toContain(translate('en', 'ov.src.alerts'))
    expect(verdict).not.toContain(translate('en', 'ov.verdict.ok'))
    act(() => root.unmount())
  })

  it('keeps the error of a stale source, marked, and drops it once the read is refused', async () => {
    let status = 200
    const nodes = { items: [{ metadata: { name: 'node-a' }, status: { conditions: [{ type: 'Ready', status: 'False' }] } }] }
    vi.stubGlobal('fetch', vi.fn(async (url: RequestInfo | URL) => {
      if (!String(url).endsWith('/api/v1/nodes')) throw new Error('down')
      return new Response(JSON.stringify(status === 200 ? nodes : {}), { status })
    }))
    const container = document.createElement('div')
    const root = createRoot(container)
    const settle = () => new Promise((resolve) => setTimeout(resolve, 50))
    // A watch event: the silent refresh, the one that can leave data stale.
    const refresh = () =>
      act(async () => {
        watched.get('/api/v1/nodes')!()
        await settle()
      })
    await act(async () => {
      root.render(
        <NavigationContext.Provider value={{ screen: 'overview', navigate: () => {} }}>
          <OverviewView />
        </NavigationContext.Provider>,
      )
      await settle()
    })
    const finding = translate('en', 'find.nodesNotReady', { count: 1 })
    const outdated = translate('en', 'ov.outdated')
    expect(container.textContent).toContain(finding)
    expect(container.textContent).not.toContain(outdated)

    status = 503
    await refresh()
    expect(container.textContent).toContain(finding)
    expect(container.textContent).toContain(outdated)
    expect(container.textContent).not.toContain(translate('en', 'ov.verdict.ok'))

    status = 403
    await refresh()
    expect(container.textContent).not.toContain(finding)
    act(() => root.unmount())
  })

  async function renderWith(answers: (path: string) => unknown) {
    vi.stubGlobal('fetch', vi.fn(async (url: RequestInfo | URL) => {
      const body = answers(String(url).split('?')[0])
      return body === undefined ? new Response('{}', { status: 500 }) : new Response(JSON.stringify(body), { status: 200 })
    }))
    const container = document.createElement('div')
    const root = createRoot(container)
    await act(async () => {
      root.render(
        <NavigationContext.Provider value={{ screen: 'overview', navigate: () => {} }}>
          <OverviewView />
        </NavigationContext.Provider>,
      )
      await new Promise((resolve) => setTimeout(resolve, 100))
    })
    const text = container.textContent ?? ''
    act(() => root.unmount())
    return text
  }

  it('names the models served by a HearthService, in any namespace', async () => {
    const names = ['chat-a', 'chat-b']
    const text = await renderWith((path) => {
      if (path.endsWith('/hearthservices')) {
        return { items: names.map((name) => ({ metadata: { name, namespace: `ns-${name}` }, spec: { type: 'inference', parameters: { model: name } } })) }
      }
      const name = names.find((n) => path.includes(`/namespaces/ns-${n}/`))
      if (name && path.endsWith('/deployments')) {
        return { items: [{ metadata: { name }, spec: { replicas: 1, selector: { matchLabels: { app: name } } }, status: { readyReplicas: 1 } }] }
      }
      if (name && path.endsWith('/pods')) {
        return { items: [{ metadata: { name: `${name}-0`, labels: { app: name } }, status: { phase: 'Running', conditions: [{ type: 'Ready', status: 'True' }] } }] }
      }
      return { items: [] }
    })
    for (const name of names) expect(text).toContain(`${name}${translate('en', 'inf.pod.ready')}`)
    expect(text).not.toContain(translate('en', 'mgr.none'))
  })

  it('says no model is running only once the servers were read', async () => {
    expect(await renderWith(() => ({ items: [] }))).toContain(translate('en', 'mgr.none'))
    const unread = await renderWith((path) => (path.endsWith('/hearthservices') ? undefined : { items: [] }))
    expect(unread).not.toContain(translate('en', 'mgr.none'))
    expect(unread).toContain(translate('en', 'ov.serving.error'))
  })
})
