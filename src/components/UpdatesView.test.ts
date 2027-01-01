// @vitest-environment jsdom
import { act, createElement, type ReactElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { OneClickUpdateCard } from '@/components/OneClickUpdateCard'
import { UpdatesView } from '@/components/UpdatesView'

const live = vi.hoisted(() => ({ data: undefined as unknown }))
vi.mock('@/lib/hearthrack-sdk', () => ({
  createHearthrackClient: () => ({}),
  coreListPath: () => '',
  HEARTHRACK_SYSTEM_NAMESPACE: 'hearthrack-system',
  UPDATE_WATCH_PATHS: [],
  HearthrackAPIError: class extends Error {},
}))
vi.mock('@/lib/hearthrack-config', () => ({
  config: () => ({ updates: { apps: [{ name: 'app-a', namespace: 'ns-a' }], gitopsUrl: '', prepareCommands: '' } }),
}))
vi.mock('@/hooks/useLiveResource', () => ({
  isStaleRead: () => false,
  isBusy: () => false,
  useLiveResource: () => ({ state: { phase: 'ready', data: live.data }, reload: () => {} }),
}))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let root: Root
function render(el: ReactElement) {
  if (!root) root = createRoot(document.body.appendChild(document.createElement('div')))
  act(() => root.render(el))
}
afterEach(() => {
  act(() => root.unmount())
  root = undefined as unknown as Root
  document.body.innerHTML = ''
})

const details = (summary: string) =>
  [...document.querySelectorAll('details')].find((d) => d.querySelector('summary')!.textContent!.startsWith(summary))!

const request = (name: string, phase: string) =>
  ({ name, phase, message: `message of ${name}`, step: '', targetVersion: '2.0.0', fromVersion: '1.0.0', components: [] }) as never

const card = (requests: never[], releases: never[] = []) =>
  createElement(OneClickUpdateCard, {
    releases,
    requests,
    reasons: [],
    runningImages: [],
    error: '',
    onChanged: () => {},
  })

describe('recent updates', () => {
  it.each(['Failed', 'Refused', 'RolledBack'])('is open when the newest finished request is %s', (phase) => {
    render(card([])) // the list arrives after the first render
    render(card([request('new', 'Pending'), request('bad', phase)]))
    expect(details('Recent updates').open).toBe(true)
    expect(details('Recent updates').textContent).toContain('message of bad')
  })

  it('stays folded after a success', () => {
    render(card([request('good', 'Succeeded'), request('older', 'Failed')]))
    expect(details('Recent updates').open).toBe(false)
  })

  it('opens again for a new failure after it was closed', () => {
    render(card([request('first', 'Failed')]))
    details('Recent updates').open = false
    render(card([request('second', 'Failed'), request('first', 'Failed')]))
    expect(details('Recent updates').open).toBe(true)
  })
})

describe('an unknown running version', () => {
  it('does not claim the release offers no rollback', () => {
    render(card([], [{ version: '2.0.0', channel: 'stable', verified: true, rollbackSafeTo: '', images: {} } as never]))
    expect(document.body.textContent).toContain('Reversible: unknown')
    expect(document.body.textContent).not.toContain('offers no rollback')
  })
})

describe('other applications', () => {
  const component = (name: string, version: string) => ({
    kind: 'Deployment',
    name,
    image: `${name}:${version}`,
    readyReplicas: 1,
    desiredReplicas: 1,
  })

  it.each([
    ['1', '2', true],
    ['1', '1', false],
  ])('with versions %s and %s is open: %s', (a, b, open) => {
    live.data = {
      components: [],
      apps: [{ app: { name: 'app-a', namespace: 'ns-a' }, components: [component('x', a), component('y', b)] }],
      activity: { runningJobs: 0, installsInProgress: 0, osdReplacementsActive: 0, unreadyComponents: 0 },
    }
    render(createElement(UpdatesView))
    expect(details('Other applications').open).toBe(open)
  })
})

describe('nodes', () => {
  const base = {
    components: [],
    apps: [],
    activity: { runningJobs: 0, installsInProgress: 0, osdReplacementsActive: 0, unreadyComponents: 0 },
  }
  const row = (node: string, over: object) => ({ node, state: 'unknown', packages: [], security: 0, held: null, reboot: null, listsAgeSeconds: null, ...over })
  const cells = (node: string) => [...document.querySelectorAll('tr')].find((tr) => tr.querySelector('td')?.textContent === node)!

  it('shows an unread node as unknown, never as up to date', () => {
    live.data = { ...base, nodeUpdates: { prometheus: false, rows: [row('node-a', { reason: 'noReading' })] } }
    render(createElement(UpdatesView))
    expect(document.body.textContent).toContain('Prometheus does not answer')
    expect(cells('node-a').textContent).toContain('Unknown: no reading')
    expect(cells('node-a').textContent).not.toContain('Up to date')
  })

  it('opens a node on its pending packages', () => {
    const pkg = { name: 'libc6', installed: '1', candidate: '2', security: true }
    live.data = {
      ...base,
      nodeUpdates: { prometheus: true, rows: [row('node-b', { state: 'pending', packages: [pkg], security: 1, held: [], reboot: true, listsAgeSeconds: 60 })] },
    }
    render(createElement(UpdatesView))
    const toggle = document.querySelector<HTMLButtonElement>('button[aria-expanded]')!
    expect(document.body.textContent).not.toContain('libc6 1 → 2')
    act(() => toggle.click())
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
    expect(document.body.textContent).toContain('libc6 1 → 2')
  })
})
