// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, createElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'

import { LiveStates } from './LiveStates'
import { ClusterNodesView } from './ClusterNodesView'
import { OSDReplacementView } from './OSDReplacementView'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

// A stale read must never enable a write: the two most destructive dialogs are
// opened on fresh data, then a refresh fails underneath them.
const refreshers: Array<() => void> = []
const api = vi.hoisted(() => ({ down: false, drain: vi.fn(), approvePurge: vi.fn() }))

vi.mock('@/lib/k8s-watch', () => ({
  watchPaths: (_paths: string[], onChange: () => void) => {
    refreshers.push(onChange)
    return () => {}
  },
  pollInterval: () => () => {},
}))

vi.mock('@/lib/auth', async (original) => ({ ...(await original<object>()), isAdminToken: () => true }))

vi.mock('@/lib/hearthrack-sdk', async (original) => {
  const read = async <T,>(value: T) => {
    if (api.down) throw new Error('503')
    return value
  }
  return {
    ...(await original<object>()),
    createHearthrackClient: () => ({
      machines: { watchPath: () => '/machines', list: () => read([]) },
      installs: { watchPath: () => '/installs', list: () => read([]) },
      cluster: {
        nodes: () =>
          read([
            { name: 'node-1', ready: true, roles: [], cpuCores: 4, memGiB: 8, kubeletVersion: 'v1', os: 'linux' },
          ]),
        drain: api.drain,
      },
      osdReplacements: {
        watchPath: () => '/osdreplacements',
        approvePurge: api.approvePurge,
        list: () =>
          read([
            {
              name: 'r', namespace: 'ns', osdID: 8, phase: 'AwaitingPurgeApproval', approvalArmed: true,
              cancel: false, purgeRequested: false, resume: 0, observedResume: 0, events: [],
              oldDisk: { byIdPath: '/dev/disk/by-id/wwn-0x1', serial: 'SERIAL' },
            },
          ]),
      },
    }),
  }
})

let container: HTMLDivElement
let root: Root

beforeEach(() => {
  api.down = false
  refreshers.length = 0
  ;(globalThis as Record<string, unknown>).__HEARTHRACK_TOKEN__ = 'token'
  container = document.body.appendChild(document.createElement('div'))
  root = createRoot(container)
})

afterEach(() => {
  act(() => root.unmount())
  document.body.innerHTML = ''
  delete (globalThis as Record<string, unknown>).__HEARTHRACK_TOKEN__
})

const step = (fn: () => void) =>
  act(async () => {
    fn()
    await Promise.resolve()
  })

function button(label: RegExp, scope: ParentNode = document.body): HTMLButtonElement {
  const found = [...scope.querySelectorAll('button')].find((b) => label.test(b.textContent ?? ''))
  if (!found) throw new Error(`no button ${label}`)
  return found
}

const dialog = () => document.querySelector('[role="alertdialog"]') as HTMLElement

async function goStale() {
  api.down = true
  await step(() => refreshers.forEach((refresh) => refresh()))
}

describe('a stale view', () => {
  it('keeps its data and says so, with the drain button and its open confirm disabled', async () => {
    await step(() => root.render(createElement(ClusterNodesView)))
    await step(() => button(/node-1/).click())
    await step(() => button(/^Drain$/).click())
    expect(button(/drain/i, dialog()).disabled).toBe(false)

    await goStale()

    expect(document.body.textContent).toContain('node-1')
    expect(document.body.textContent).toContain('refresh failed')
    expect(button(/^Drain$/, container).disabled).toBe(true)
    await step(() => button(/drain/i, dialog()).click())
    expect(button(/drain/i, dialog()).disabled).toBe(true)
    expect(api.drain).not.toHaveBeenCalled()
  })

  it('never lets a disk purge be approved', async () => {
    await step(() => root.render(createElement(OSDReplacementView)))
    const trigger = () => button(/osd\.8/, container)
    await step(() => trigger().click())
    const input = dialog().querySelector('input') as HTMLInputElement
    const confirm = () => button(/osd\.8/, dialog())
    expect(confirm().disabled).toBe(true)
    await step(() => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, 'SERIAL')
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
    expect(confirm().disabled).toBe(false)

    await goStale()

    expect(trigger().disabled).toBe(true)
    expect(confirm().disabled).toBe(true)
    await step(() => confirm().click())
    expect(api.approvePurge).not.toHaveBeenCalled()
  })
})

describe('LiveStates', () => {
  const html = (state: Parameters<typeof LiveStates>[0]['state']) =>
    renderToStaticMarkup(createElement(LiveStates, { state, emptyLabel: 'nothing' }))

  it('shows skeletons while loading and the error card when the first read fails', () => {
    expect(html({ phase: 'loading' })).toContain('data-slot="skeleton"')
    expect(html({ phase: 'error', message: 'boom' })).toContain('role="alert"')
  })

  it('renders the stale notice itself, on an empty list too', () => {
    expect(html({ phase: 'ready', data: [1], staleError: '503' })).toContain('503')
    expect(html({ phase: 'ready', data: [], staleError: '503' })).toMatch(/503[\s\S]*nothing/)
    expect(html({ phase: 'ready', data: [1] })).not.toContain('refresh failed')
  })
})
