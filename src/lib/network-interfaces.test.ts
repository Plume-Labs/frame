import { describe, it, expect } from 'vitest'
import type { Machine } from './machines'
import { parseExposition } from './node-exporter'
import {
  bondBalance,
  bondMembership,
  bondModes,
  bySeries,
  countedInterfaces,
  heaviestLinks,
  interfaceAverages,
  key,
  missingWanted,
  nodeHealth,
  interfacesOf,
  peakResolution,
  podLoads,
  podQueries,
  promStatus,
  sumSeries,
  trafficQueries,
  trafficStep,
  type IfaceSeries,
  type NetIface,
} from './network-interfaces'

// A node with no eth0: a bond over two ports, a lone port, a port without
// link, and the devices a CNI adds. Names are generic.
const counters = (dev: string, rx: number, tx: number) =>
  [
    `node_network_receive_bytes_total{device="${dev}"} ${rx}`,
    `node_network_transmit_bytes_total{device="${dev}"} ${tx}`,
    `node_network_receive_errs_total{device="${dev}"} 0`,
    `node_network_transmit_errs_total{device="${dev}"} 0`,
    `node_network_receive_drop_total{device="${dev}"} 0`,
    `node_network_transmit_drop_total{device="${dev}"} 0`,
  ].join('\n')
const info = (dev: string, operstate: string) =>
  `node_network_info{address="00:00:00:00:00:00",adminstate="up",device="${dev}",duplex="full",operstate="${operstate}"} 1`

const TEXT = [
  '# HELP node_network_receive_bytes_total Network device statistic receive_bytes.',
  counters('bond0', 3000, 3000),
  counters('port-a', 2000, 1000),
  counters('port-b', 1000, 2000),
  counters('port-c', 500, 500),
  counters('port-d', 0, 0),
  counters('lo', 9999, 9999),
  counters('veth1234', 9999, 9999),
  counters('flannel.1', 700, 700),
  counters('cni0', 9999, 9999),
  'node_bonding_slaves{instance="x",master="bond0"} 2',
  info('bond0', 'up'),
  info('port-a', 'up'),
  info('port-d', 'down'),
  info('flannel.1', 'unknown'),
  'node_network_up{device="bond0"} 1',
  'node_network_up{device="port-d"} 0',
  'node_network_up{device="flannel.1"} 0',
  'node_network_speed_bytes{device="bond0"} 2.5e+08',
  'node_network_speed_bytes{device="port-a"} 1.25e+08',
  'node_network_speed_bytes{device="port-d"} -125000',
].join('\n')

const parseInterfaces = (text: string) => interfacesOf(parseExposition(text))
const machine = (network: Machine['network']) => ({ name: 'm', nodeRef: 'node-a', network }) as Machine
const ifaces = parseInterfaces(TEXT)
const byName = (d: string) => ifaces.find((i) => i.device === d)

describe('interfacesOf', () => {
  it('finds bonds, ports and cluster devices without any configured name, never per-pod plumbing', () => {
    expect(ifaces.map((i) => i.device).sort()).toEqual(['bond0', 'cni0', 'flannel.1', 'port-a', 'port-b', 'port-c', 'port-d'])
    expect(byName('bond0')).toMatchObject({ kind: 'bond', bondMembers: 2 })
    expect(byName('flannel.1')?.kind).toBe('virtual')
    expect(byName('port-c')?.kind).toBe('physical')
  })

  it('counts the members a bond has active when node-exporter says, whatever the line order', () => {
    const slaves = 'node_bonding_slaves{instance="x",master="bond0"} 2'
    const active = 'node_bonding_active{master="bond0"} 1'
    for (const text of [TEXT.replace(slaves, `${slaves}\n${active}`), `${active}\n${TEXT}`]) {
      expect(parseInterfaces(text).find((i) => i.device === 'bond0')).toMatchObject({ kind: 'bond', bondMembers: 1 })
    }
  })

  it('keeps a port that has moved nothing: no traffic is not no interface', () => {
    expect(byName('port-d')).toBeDefined()
  })

  it('reads state from operstate, and never turns an unknown into down', () => {
    expect(byName('port-a')?.up).toBe(true)
    expect(byName('port-d')?.up).toBe(false)
    // An overlay reports operstate "unknown" and node_network_up 0: it is not down.
    expect(byName('flannel.1')?.up).toBeNull()
    expect(byName('port-c')?.up).toBeNull()
  })

  it('takes speed as bytes per second, and a missing or negative one as unknown', () => {
    expect(byName('port-a')?.speedMbps).toBe(1000)
    expect(byName('bond0')?.speedMbps).toBe(2000)
    expect(byName('port-d')?.speedMbps).toBeNull()
    expect(byName('port-c')?.speedMbps).toBeNull()
  })

  it('leaves a counter node-exporter did not give as unknown, not zero', () => {
    const [only] = parseInterfaces('node_network_receive_bytes_total{device="port-x"} 5')
    expect(only.rxBytes).toBe(5)
    expect(only.txBytes).toBeNull()
  })

  it('reads nothing from text with no network series', () => {
    expect(parseInterfaces('node_load1 0.5\n')).toEqual([])
  })

  it('says which names Settings asked for and this node lacks', () => {
    expect(missingWanted(ifaces, ['flannel.1', 'eth0'])).toEqual(['eth0'])
  })
})

describe('bond membership', () => {
  const bytes = (devices: string[]) => ifaces.filter((i) => devices.includes(i.device)).reduce((s, i) => s + (i.rxBytes ?? 0), 0)

  it('counts a bond once, never with the ports it carries', () => {
    const members = bondMembership(ifaces, machine({ bonds: [{ name: 'bond0', members: [{ name: 'port-a' }, { name: 'port-b' }] }] }))
    const { devices, partial } = countedInterfaces(ifaces, members)
    expect(partial).toBe(false)
    expect(devices).toContain('bond0')
    expect(devices.filter((d) => members!.has(d))).toEqual([])
    expect(devices).toContain('port-c')
    expect(devices).not.toContain('flannel.1')
    expect(bytes(devices)).toBe(bytes(['bond0', 'port-c', 'port-d']))
  })

  it('takes membership from a master label node-exporter gives, without the agent', () => {
    const labelled = parseInterfaces(TEXT.replace(info('port-a', 'up'), info('port-a', 'up').replace('operstate="up"', 'master="bond0",operstate="up"')))
    expect(bondMembership(labelled, undefined)?.get('port-a')).toBe('bond0')
  })

  it('counts only the bond, and says so, when its members are not known', () => {
    const noBond = bondMembership(ifaces, machine({ interfaces: [{ name: 'port-a' }] }))
    for (const members of [null, bondMembership(ifaces, machine(null)), bondMembership(ifaces, machine({ error: 'x' })), noBond]) {
      const { devices, partial } = countedInterfaces(ifaces, members)
      expect(devices).toEqual(['bond0'])
      expect(partial).toBe(true)
    }
  })

  it('needs no membership on a node without a bond', () => {
    const plain = ifaces.filter((i) => i.kind === 'physical')
    const { devices, partial } = countedInterfaces(plain, null)
    expect(partial).toBe(false)
    expect(devices.sort()).toEqual(plain.map((i) => i.device).sort())
  })
})

describe('traffic from Prometheus', () => {
  const pts = (...v: number[]): Array<[number, number]> => v.map((x, i) => [i * 60_000, x])
  const sample = (device: string, points: Array<[number, number]>) => ({ labels: { nodename: 'node-a', device }, points })
  const series = bySeries({
    rx: [sample('port-a', pts(1e6, 1e8, 2e6)), sample('bond0', pts(1e6, 5e7, 1e6))],
    tx: [sample('port-a', pts(1e6, 1e6, 1e6))],
  })
  const nodes = [{ node: 'node-a', ifaces }]

  it('ranks links by peak share of their own speed, and says when the peak was', () => {
    const peaks = heaviestLinks(nodes, series)
    expect(peaks[0]).toMatchObject({ device: 'port-a', at: 60_000 })
    // 1e8 B/s on a 1 Gb/s port is 80 %.
    expect(peaks[0].percent).toBeCloseTo(80)
    for (let i = 1; i < peaks.length; i++) expect(peaks[i - 1].percent).toBeGreaterThanOrEqual(peaks[i].percent)
  })

  it('never ranks a link without a speed, or a virtual one', () => {
    const speedless = bySeries({ rx: [sample('port-c', pts(9e9)), sample('flannel.1', pts(9e9))] })
    expect(heaviestLinks(nodes, speedless)).toEqual([])
  })

  it('leaves a failed query absent, not a zero series', () => {
    expect(series.get(key('node-a', 'bond0'))?.tx).toBeUndefined()
  })

  it('sums series only where they all have a point', () => {
    expect(sumSeries([pts(1, 2, 3), pts(10, 20)])).toEqual([
      [0, 11],
      [60_000, 22],
    ])
    expect(sumSeries([undefined])).toEqual([])
  })

  it('gives no sum when one of the series is missing, rather than a partial one passed off as the total', () => {
    expect(sumSeries([pts(1, 2), undefined])).toEqual([])
    expect(sumSeries([pts(1, 2), []])).toEqual([])
  })

  it('keeps the highest rate inside each step, so a wide step does not skip a peak', () => {
    expect(trafficQueries(3600, true).rx).toMatch(/^max_over_time\(.*\[3600s:\d+s\]\)$/)
    expect(trafficQueries(3600, true).rx).toContain('group_left(nodename) node_uname_info')
  })

  it('samples a peak no wider than its 5-minute rate, and more coarsely over a week than over an hour', () => {
    for (const hours of [1, 24, 168]) {
      const step = trafficStep(hours)
      expect(peakResolution(step)).toBeLessThanOrEqual(300)
      expect(peakResolution(step)).toBeLessThanOrEqual(step)
    }
    expect(peakResolution(trafficStep(168))).toBeGreaterThan(peakResolution(trafficStep(1)))
  })

  it('asks for errors and drops only when they are read', () => {
    expect(Object.keys(trafficQueries(60, true)).sort()).toEqual(['drops', 'errs', 'rx', 'tx'])
    expect(Object.keys(trafficQueries(10080, false)).sort()).toEqual(['rx', 'tx'])
  })
})

describe('node health', () => {
  const NOW = 10 * 60_000
  const zero = (at = NOW): Array<[number, number]> => [[at, 0]]
  const iface = (device: string, kind: NetIface['kind'], up: boolean | null = true) =>
    ({ device, kind, up }) as NetIface
  const node = (...list: NetIface[]) => ({ node: 'node-a', ifaces: list, unread: false })
  const clean: IfaceSeries = { rx: zero(), tx: zero(), errs: zero(), drops: zero() }
  const all = (devices: string[], s: IfaceSeries = clean) => new Map(devices.map((d) => [key('node-a', d), s]))
  const healthy = (n: ReturnType<typeof node>, series: Map<string, IfaceSeries> | null, alert: boolean | null = false) =>
    nodeHealth(n, series, alert, NOW).healthy

  it('is healthy when every port is up with a recent zero for errors and drops, and no check alerts', () => {
    const n = node(iface('bond0', 'bond'), iface('port-a', 'physical'), iface('flannel.1', 'virtual', null))
    expect(healthy(n, all(['bond0', 'port-a']))).toBe(true)
  })

  it('is not healthy when errors or drops were not read: Prometheus down, a failed query, or a node without series', () => {
    const n = node(iface('port-a', 'physical'))
    expect(healthy(n, null)).toBe(false)
    expect(healthy(n, all(['port-a'], { rx: zero(), tx: zero(), drops: zero() }))).toBe(false)
    expect(healthy(n, all(['port-a'], { rx: zero(), tx: zero(), errs: zero() }))).toBe(false)
    expect(healthy(n, new Map([[key('node-b', 'port-a'), clean]]))).toBe(false)
  })

  it('is not healthy on a stale series', () => {
    const old = NOW - 30 * 60_000
    expect(healthy(node(iface('port-a', 'physical')), all(['port-a'], { ...clean, errs: zero(old), drops: zero(old) }))).toBe(false)
  })

  it('sees errors on a lone port even when the bond members are unknown', () => {
    const n = node(iface('bond0', 'bond'), iface('port-c', 'physical'))
    const series = all(['bond0'])
    series.set(key('node-a', 'port-c'), { ...clean, errs: [[NOW, 3]] })
    expect(nodeHealth(n, series, false, NOW)).toEqual({ losses: true, healthy: false })
  })

  it('is not healthy beside a controller alert, or when the checks are unknown, or with a port whose state is unknown', () => {
    const n = node(iface('port-a', 'physical'))
    expect(healthy(n, all(['port-a']), true)).toBe(false)
    expect(healthy(n, all(['port-a']), null)).toBe(false)
    expect(healthy(node(iface('port-a', 'physical', null)), all(['port-a']))).toBe(false)
    expect(healthy({ ...n, unread: true }, all(['port-a']))).toBe(false)
  })
})

describe('promStatus', () => {
  const nodes = [{ node: 'node-a', ifaces }]
  it('says Prometheus is down only when it is', () => {
    expect(promStatus({ phase: 'loading' }, nodes)).toBe('loading')
    expect(promStatus({ phase: 'error' }, nodes)).toBe('down')
    expect(promStatus({ phase: 'ready', data: null }, nodes)).toBe('down')
    expect(promStatus({ phase: 'ready', data: new Map([['other/port-a', {}]]) }, nodes)).toBe('unmatched')
    expect(promStatus({ phase: 'ready', data: new Map([[key('node-a', 'port-a'), {}]]) }, nodes)).toBe('ok')
  })
})

describe('bond balance', () => {
  const ports = ['port-a', 'port-b', 'port-c', 'port-d']
  const setup = (values: number[], mode: string | undefined) => {
    const members = new Map(values.map((_, i) => [ports[i], 'bond0']))
    const avg = interfaceAverages(
      values.map((value, i) => ({ labels: { nodename: 'node-a', device: ports[i] }, value })),
      [],
    )
    const modes = bondModes(machine({ bonds: [{ name: 'bond0', mode }] }))
    return bondBalance([{ node: 'node-a', members, modes }], avg)
  }

  it('flags a member carrying most of a load-sharing bond, and not an even split', () => {
    expect(setup([90, 10], '802.3ad')[0]).toMatchObject({ top: 'port-a', share: 0.9, uneven: true })
    expect(setup([90, 10, 10, 10], '802.3ad')[0]).toMatchObject({ top: 'port-a', uneven: true })
    expect(setup([50, 50], '802.3ad')[0].uneven).toBe(false)
  })

  it('does not judge an active-backup bond, or one whose mode is unknown', () => {
    expect(setup([100, 0], 'active-backup')).toEqual([])
    expect(setup([90, 10], undefined)).toEqual([])
  })

  it('says nothing without traffic', () => {
    expect(setup([0, 0], '802.3ad')).toEqual([])
  })
})

describe('podLoads', () => {
  const s = (pod: string, value: number) => ({ labels: { namespace: 'ns', pod, node: 'node-a' }, value })

  it('leaves host-network pods out and ranks the rest by received + sent', () => {
    const pods = podLoads([s('a', 10), s('host', 1000), s('b', 1)], [s('a', 1), s('b', 50)], new Set(['ns/host']))!
    expect(pods.map((p) => p.pod)).toEqual(['b', 'a'])
  })

  it('also leaves out, in the query, host-network pods gone since and so missing from the pod specs', () => {
    for (const q of [podQueries('24h').podRx, podQueries('24h').podTx]) {
      expect(q).toContain('unless on (namespace, pod) last_over_time(kube_pod_info{host_network="true"}[24h])')
    }
  })

  it('is unknown, not empty, when a query failed', () => {
    expect(podLoads(undefined, [], new Set())).toBeNull()
  })
})
