// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import { AlertsView } from './AlertsView'
import { translate } from '@/i18n'
import type { ActiveAlert, RegistryAlert } from '@/lib/frame-sdk'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

vi.mock('@/lib/k8s-watch', () => ({ watchPaths: () => () => {}, pollInterval: () => () => {} }))

const fake = vi.hoisted(() => ({ live: [] as unknown[] | null, registry: [] as unknown[] | null }))
vi.mock('@/lib/frame-sdk', () => ({
  alertRegistryPath: () => '/r',
  alertSubscriptionsPath: () => '/s',
  createFrameClient: () => ({
    cluster: {
      alerts: async () => fake.live && { alerts: fake.live },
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
  name: `fa-${fingerprint}`, fingerprint, alertName: 'PodDown', severity: 'warning', namespace: 'ns', state, startsAt: '', endsAt: '', deliveries: [], labels: {},
})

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

describe('AlertsView: the count is that of the alerts listed', () => {
  it('counts what only the registry holds, one per object, not the resolved ones', async () => {
    expect(await render([], [reg('a'), reg('b'), reg('c', 'Resolved')])).toContain(firing('2'))
  })

  it('counts once an alert both sources hold', async () => {
    expect(await render([live('a')], [reg('a'), reg('b')])).toContain(firing('2'))
  })

  it('counts the registry when there is no Alertmanager', async () => {
    expect(await render(null, [reg('a')])).toContain(firing('1'))
  })

  it('marks the count while the registry could not be read', async () => {
    expect(await render([], null)).toContain(firing('0?'))
  })
})
