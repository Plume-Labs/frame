// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import { AlertsView } from './AlertsView'
import { translate } from '@/i18n'
import type { ActiveAlert, RegistryAlert } from '@/lib/hearthrack-sdk'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const polls = vi.hoisted(() => [] as (() => void)[])
vi.mock('@/lib/k8s-watch', () => ({
  watchPaths: () => () => {},
  pollInterval: (_ms: number, load: () => void) => {
    polls.push(load)
    return () => {}
  },
}))

const fake = vi.hoisted(() => ({ live: [] as unknown[] | null, down: false, registry: [] as unknown[] | null }))
vi.mock('@/lib/hearthrack-sdk', () => ({
  alertRegistryPath: () => '/r',
  alertSubscriptionsPath: () => '/s',
  createHearthrackClient: () => ({
    cluster: {
      alerts: async () => {
        if (fake.down) throw new Error('down')
        return fake.live && { alerts: fake.live }
      },
      silences: async () => [],
      alertRegistry: async () => {
        if (!fake.registry) throw new Error('down')
        return fake.registry
      },
      alertSubscriptions: async () => [],
    },
  }),
}))

const live = (fingerprint: string): ActiveAlert => ({
  fingerprint, name: 'PodDown', severity: 'warning', state: 'active', summary: '', namespace: 'ns', startsAt: '', labels: {},
})
const reg = (fingerprint: string, state: RegistryAlert['state'] = 'Firing'): RegistryAlert => ({
  name: `fa-${fingerprint}`, fingerprint, alertName: 'PodDown', severity: 'warning', namespace: 'ns', state, startsAt: '', endsAt: '', lastReceivedAt: '', deliveries: [], labels: {},
})

/** An alert of the manager's own: its fingerprint has 32 digits. */
const own = (c: string) => c.repeat(32)

async function render(alerts: ActiveAlert[] | null, registry: RegistryAlert[] | null) {
  fake.live = alerts
  fake.registry = registry
  const host = document.createElement('div')
  const root = createRoot(host)
  await act(async () => root.render(<AlertsView />))
  const text = host.textContent ?? ''
  act(() => root.unmount())
  return text
}
const firing = (n: string) => `${translate('en', 'al.firing')}${n}`

describe('AlertsView: the count is that of the alerts listed as active', () => {
  it('counts the alerts the manager raised itself, not the resolved ones', async () => {
    expect(await render([], [reg(own('a')), reg(own('b')), reg(own('c'), 'Resolved')])).toContain(firing('2'))
  })

  it('counts once an alert both sources hold', async () => {
    expect(await render([live('a')], [reg('a'), reg(own('b'))])).toContain(firing('2'))
  })

  it('neither counts nor lists as active what only the registry keeps open, and says so', async () => {
    const text = await render([], [reg('a'), reg('b')])
    expect(text).toContain(firing('0'))
    expect(text).toContain(translate('en', 'al.unconfirmed.other', { count: 2 }))
    expect(text).toContain(translate('en', 'al.registryNoActive'))
  })

  it('counts what the manager raised when there is no Alertmanager', async () => {
    expect(await render(null, [reg(own('a'))])).toContain(firing('1'))
  })

  it('marks the count while the registry could not be read', async () => {
    expect(await render([], null)).toContain(firing('0?'))
  })

  it('does not take the list from before a failed refresh for an answer', async () => {
    fake.live = []
    fake.registry = [{ ...reg('a'), lastReceivedAt: new Date().toISOString() }]
    polls.length = 0
    const host = document.createElement('div')
    const root = createRoot(host)
    await act(async () => root.render(<AlertsView />))
    expect(host.textContent).toContain(firing('0'))
    fake.down = true
    await act(async () => polls.forEach((load) => load()))
    fake.down = false
    expect(host.textContent).toContain(firing('1?'))
    act(() => root.unmount())
  })
})
