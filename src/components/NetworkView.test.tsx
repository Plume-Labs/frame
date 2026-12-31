// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { NetworkInterfacesView, NetworkView } from './NetworkView'
import { NavigationContext } from '@/hooks/useNavigation'
import { translate } from '@/i18n'
import type { Machine } from '@/lib/machines'
import type { IfaceSeries } from '@/lib/network-interfaces'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

vi.mock('@/lib/k8s-watch', () => ({ watchPaths: () => () => {}, pollInterval: () => () => {} }))

// What the fake cluster answers; each test sets its own.
const fake = vi.hoisted(() => ({
  machines: [] as unknown[],
  traffic: (() => Promise.resolve(null)) as () => Promise<Map<string, unknown> | null>,
}))
vi.mock('@/lib/hearthrack-sdk', () => ({
  createHearthrackClient: () => ({
    cluster: {
      network: async () => [
        {
          node: 'node-a',
          ifaces: [{ device: 'port-a', kind: 'physical', up: true, speedMbps: 1000, master: null, bondMembers: null, rxErrs: 0, txErrs: 0, rxDrop: 0, txDrop: 0 }],
          missing: [],
          unread: false,
        },
      ],
      networkTraffic: () => fake.traffic(),
      // Prometheus answers every read alike: all, or none, or not yet.
      networkAverages: () => fake.traffic().then((t) => t && { ifaces: new Map(), pods: [] }),
      networkPods: () => fake.traffic().then((t) => t && { pods: [] }),
    },
    machines: { list: async () => fake.machines, watchPath: () => '/machines' },
    networkHealthPolicy: {
      get: async () => ({ minLinkSpeedMbps: 1000, linkSaturatedPercent: 80, linkErrorsPerMinute: 1, links: [] }),
      watchPath: () => '/policy',
    },
  }),
}))

afterEach(() => vi.restoreAllMocks())

const cleanSeries = (): Map<string, IfaceSeries> => {
  const at = Date.now()
  return new Map([['node-a/port-a', { rx: [[at, 1]], tx: [[at, 1]], errs: [[at, 0]], drops: [[at, 0]] }]])
}
const machine = (status: 'True' | 'False' | 'Unknown', traffic = false) =>
  ({
    name: 'm',
    nodeRef: 'node-a',
    storageConditions: ['NetworkDegraded', 'LinkSpeedLow', 'LinkSaturated', 'LinkErrorsRising'].map((type) => ({
      type,
      status: type === 'LinkErrorsRising' ? status : 'False',
    })),
    network: traffic
      ? {
          observedAt: new Date().toISOString(),
          interfaces: [
            {
              name: 'port-a',
              traffic: {
                historySeconds: 900,
                rxBytesPerSecond: 1,
                txBytesPerSecond: 1,
                peakRxBytesPerSecond: 1,
                peakTxBytesPerSecond: 1,
                errorsPerMinute: 0,
                dropsPerMinute: 0,
              },
            },
          ],
        }
      : null,
  }) as unknown as Machine

async function render(view: React.ReactElement): Promise<{ text: string; unmount: () => void }> {
  const container = document.createElement('div')
  const root = createRoot(container)
  await act(async () => {
    root.render(<NavigationContext.Provider value={{ screen: 'network', navigate: () => {} }}>{view}</NavigationContext.Provider>)
    await new Promise((resolve) => setTimeout(resolve, 50))
  })
  return { text: container.textContent ?? '', unmount: () => act(() => root.unmount()) }
}

const healthy = translate('en', 'net.card.healthy')

describe('NetworkView', () => {
  it('says healthy only when the controller has read the node and raises nothing', async () => {
    fake.traffic = async () => cleanSeries()
    for (const [machines, want] of [
      [[machine('False')], true],
      [[machine('True')], false],
      [[machine('Unknown')], false],
      [[{ ...machine('False'), storageConditions: [] } as ReturnType<typeof machine>], false],
      [[], false],
    ] as const) {
      fake.machines = [...machines]
      const { text, unmount } = await render(<NetworkView />)
      expect(text.includes(healthy), JSON.stringify(machines.map((m) => m.storageConditions))).toBe(want)
      unmount()
    }
  })

  it('does not say Prometheus is down while it is still answering', async () => {
    fake.machines = [machine('False')]
    fake.traffic = () => new Promise(() => {})
    const { text, unmount } = await render(<NetworkView />)
    expect(text).not.toContain(translate('en', 'net.src.noProm'))
    expect(text).not.toContain(healthy)
    unmount()
  })
})

describe('NetworkInterfacesView', () => {
  it('keeps the agents’ per-link table when Prometheus answers', async () => {
    fake.machines = [machine('False', true)]
    fake.traffic = async () => cleanSeries()
    const { text, unmount } = await render(<NetworkInterfacesView />)
    expect(text).toContain(translate('en', 'net.agent.title'))
    expect(text).toContain(translate('en', 'net.agent.peak15'))
    unmount()
  })
})
