// The Network screen's figures, found in each node's node-exporter metrics and
// in Prometheus rather than taken from a fixed list of names (no node has to
// be called eth0). Pure: the SDK reads, this file judges.

import type { Machine } from './machines'
import type { PromSample } from './ceph-diagnostic'

/** A bond, a physical port, or a device the cluster's network adds (overlay, pod bridge). */
export type IfaceKind = 'bond' | 'physical' | 'virtual'

/** One interface as node-exporter reports it. A null is a series it did not give: unknown, never zero or down. */
export interface NetIface {
  device: string
  kind: IfaceKind
  /** From the kernel's operstate: true up, false down, null when it says neither (an overlay often reports "unknown"). */
  up: boolean | null
  speedMbps: number | null
  /** The bond this port is in, when node-exporter labels it so. */
  master: string | null
  /** Members node-exporter's bonding collector counts as active, else as enslaved (bonds only). */
  bondMembers: number | null
  /** Counters since the node booted. */
  rxBytes: number | null
  txBytes: number | null
  rxErrs: number | null
  txErrs: number | null
  rxDrop: number | null
  txDrop: number | null
}

/** One device per pod or per tunnel endpoint: the pod's traffic, already counted on the node. Never listed. */
const PER_POD = /^(lo|veth.*|cali.*|lxc.*|tap.*|[a-f0-9]{15})$/

/**
 * Devices the CNI or a container runtime creates for the whole node. shortcut:
 * a name pattern, not the kernel's device type; extend it when a CNI's devices
 * show up as physical.
 */
const VIRTUAL = /^(cni.*|flannel.*|cilium.*|vxlan.*|tunl.*|kube-.*|docker.*|br-.*|virbr.*|weave.*|genev.*|wg.*)$/

/**
 * Every series the interfaces are read from, per-pod devices left out, in one
 * selector whatever the number of nodes. Bonding series carry no `device` and
 * pass the matcher.
 */
export const INTERFACE_SELECTOR = `{__name__=~"node_network_(info|up|speed_bytes|(receive|transmit)_(bytes|errs|drop)_total)|node_bonding_(slaves|active)",device!~"${PER_POD.source.slice(2, -2)}"}`

const COUNTER: Record<string, 'rxBytes' | 'txBytes' | 'rxErrs' | 'txErrs' | 'rxDrop' | 'txDrop'> = {
  node_network_receive_bytes_total: 'rxBytes',
  node_network_transmit_bytes_total: 'txBytes',
  node_network_receive_errs_total: 'rxErrs',
  node_network_transmit_errs_total: 'txErrs',
  node_network_receive_drop_total: 'rxDrop',
  node_network_transmit_drop_total: 'txDrop',
}

const OPER_UP: Record<string, boolean> = { up: true, down: false, lowerlayerdown: false, notpresent: false }

/** Every interface in one node's node-exporter samples, per-pod devices left out. */
export function interfacesOf(samples: readonly PromSample[]): NetIface[] {
  const byDevice = new Map<string, NetIface>()
  const bonds = new Map<string, number>()
  const active = new Map<string, number>()
  for (const { labels, value: v } of samples) {
    const name = labels.__name__ ?? ''
    if (name === 'node_bonding_slaves' || name === 'node_bonding_active') {
      if (labels.master && Number.isFinite(v)) (name === 'node_bonding_slaves' ? bonds : active).set(labels.master, v)
      continue
    }
    if (!name.startsWith('node_network_')) continue
    const device = labels.device
    if (!device || PER_POD.test(device)) continue
    const i: NetIface = byDevice.get(device) ?? {
      device,
      kind: 'physical',
      up: null,
      speedMbps: null,
      master: null,
      bondMembers: null,
      rxBytes: null,
      txBytes: null,
      rxErrs: null,
      txErrs: null,
      rxDrop: null,
      txDrop: null,
    }
    if (COUNTER[name] && Number.isFinite(v)) i[COUNTER[name]] = v
    if (name === 'node_network_info') {
      i.up = OPER_UP[labels.operstate] ?? null
      if (labels.master) i.master = labels.master
    }
    // Only a 1 is an answer: 0 is also what an overlay reporting "unknown" gives.
    if (name === 'node_network_up' && v === 1) i.up = true
    // node-exporter gives bytes per second; the kernel's -1 (no link) is no speed, not a slow one.
    if (name === 'node_network_speed_bytes' && v > 0) i.speedMbps = (v * 8) / 1e6
    byDevice.set(device, i)
  }
  const order: Record<IfaceKind, number> = { bond: 0, physical: 1, virtual: 2 }
  return [...byDevice.values()]
    .map((i) => ({
      ...i,
      kind: (bonds.has(i.device) ? 'bond' : VIRTUAL.test(i.device) ? 'virtual' : 'physical') as IfaceKind,
      bondMembers: bonds.has(i.device) ? (active.get(i.device) ?? bonds.get(i.device)!) : null,
    }))
    .sort((a, b) => order[a.kind] - order[b.kind] || a.device.localeCompare(b.device))
}

/** Names Settings asked for that this node does not have. */
export function missingWanted(ifaces: readonly NetIface[], wanted: readonly string[]): string[] {
  return wanted.filter((w) => !ifaces.some((i) => i.device === w))
}

/**
 * Port → bond. node-exporter's own label first, then the node's agent
 * (HearthMachine status). Null when neither names any member.
 */
export function bondMembership(ifaces: readonly NetIface[], machine: Machine | undefined): Map<string, string> | null {
  const out = new Map<string, string>()
  for (const i of ifaces) if (i.master) out.set(i.device, i.master)
  const n = machine?.network
  if (n && !n.error) {
    for (const i of n.interfaces ?? []) if (i.master && !out.has(i.name)) out.set(i.name, i.master)
    for (const b of n.bonds ?? []) for (const m of b.members ?? []) if (!out.has(m.name)) out.set(m.name, b.name)
  }
  return out.size ? out : null
}

/**
 * The interfaces whose traffic is the node's own, each byte once: bonds, and
 * ports no bond carries. A port inside a bond would count the bond's bytes a
 * second time. When a bond's members are not known, only the bonds count and
 * `partial` says the lone ports were left out.
 */
export function countedInterfaces(
  ifaces: readonly NetIface[],
  members: Map<string, string> | null,
): { devices: string[]; partial: boolean } {
  const named = new Set(members?.values() ?? [])
  const unknown = ifaces.some((i) => i.kind === 'bond' && !named.has(i.device))
  const devices = ifaces
    .filter((i) => i.kind === 'bond' || (i.kind === 'physical' && !unknown && !members?.has(i.device)))
    .map((i) => i.device)
  return { devices, partial: unknown && ifaces.some((i) => i.kind === 'physical') }
}

// ── Prometheus ────────────────────────────────────────────────────────────

const ifaceRate = (metric: string, window: string) =>
  `rate(${metric}{device!~"${PER_POD.source.slice(2, -2)}"}[${window}]) * on(instance) group_left(nodename) node_uname_info`

/**
 * How often, in seconds, a peak query samples the 5-minute rate inside each
 * step: every minute up to a day, every 5 minutes beyond. Never wider than
 * the rate's own window, so no 5-minute burst falls between two samples.
 */
export function peakResolution(step: number): number {
  return step > 1440 ? 300 : 60
}

/**
 * Per-interface series over a window. Each point is the highest 5-minute rate
 * inside its step, so a wide step does not skip a peak. Errors and drops only
 * when `losses`: the wide periods read rates alone.
 */
export function trafficQueries(step: number, losses: boolean): Partial<Record<'rx' | 'tx' | 'errs' | 'drops', string>> {
  const peak = (metric: string) => `max_over_time((${ifaceRate(metric, '5m')})[${step}s:${peakResolution(step)}s])`
  const rates = { rx: peak('node_network_receive_bytes_total'), tx: peak('node_network_transmit_bytes_total') }
  if (!losses) return rates
  return {
    ...rates,
    errs: `60 * (${ifaceRate('node_network_receive_errs_total', '5m')} + ${ifaceRate('node_network_transmit_errs_total', '5m')})`,
    drops: `60 * (${ifaceRate('node_network_receive_drop_total', '5m')} + ${ifaceRate('node_network_transmit_drop_total', '5m')})`,
  }
}

/** The step of a traffic read over `hours`: about sixty points whatever the window. */
export function trafficStep(hours: number): number {
  return Math.max(60, Math.round((hours * 3600) / 60))
}

/** Each interface's average over the whole period, for a bond's balance. */
export function averageQueries(hours: number): Record<'ifRx' | 'ifTx', string> {
  return {
    ifRx: ifaceRate('node_network_receive_bytes_total', `${hours}h`),
    ifTx: ifaceRate('node_network_transmit_bytes_total', `${hours}h`),
  }
}

/** Each pod's average over `window` (a PromQL duration: `1h`, `5m`). */
export function podQueries(window: string): Record<'podRx' | 'podTx', string> {
  // A host-network pod gone since is not in today's pod specs: kube_pod_info still knows it over the window.
  const pod = (metric: string) =>
    `sum by (namespace, pod, node) (rate(${metric}[${window}])) unless on (namespace, pod) last_over_time(kube_pod_info{host_network="true"}[${window}])`
  return { podRx: pod('container_network_receive_bytes_total'), podTx: pod('container_network_transmit_bytes_total') }
}

export interface RangeSample {
  labels: Record<string, string>
  points: Array<[number, number]>
}

/** One interface's series, by `node/device`. A metric whose query failed is absent. */
export interface IfaceSeries {
  rx?: Array<[number, number]>
  tx?: Array<[number, number]>
  errs?: Array<[number, number]>
  drops?: Array<[number, number]>
}

export const key = (node: string, device: string) => `${node}/${device}`

export function bySeries(res: Partial<Record<keyof IfaceSeries, RangeSample[]>>): Map<string, IfaceSeries> {
  const out = new Map<string, IfaceSeries>()
  for (const field of ['rx', 'tx', 'errs', 'drops'] as const) {
    for (const s of res[field] ?? []) {
      const k = key(s.labels.nodename ?? '', s.labels.device ?? '')
      out.set(k, { ...out.get(k), [field]: s.points.filter(([, v]) => Number.isFinite(v)) })
    }
  }
  return out
}

export const last = (points: Array<[number, number]> | undefined): number | null =>
  points?.length ? points[points.length - 1][1] : null

/** The last value, when its point is at most `maxAgeMs` old at `now`; else unknown. */
export function lastFresh(points: Array<[number, number]> | undefined, now: number, maxAgeMs: number): number | null {
  const p = points?.[points.length - 1]
  return p && now - p[0] <= maxAgeMs ? p[1] : null
}

/**
 * Point-by-point sum of several series, over the timestamps they share. Empty
 * when one of them is missing: a sum without it would read as the total.
 */
export function sumSeries(series: Array<Array<[number, number]> | undefined>): Array<[number, number]> {
  if (!series.length || series.some((s) => !s?.length)) return []
  const present = series as Array<Array<[number, number]>>
  const maps = present.map((s) => new Map(s))
  return present[0].filter(([t]) => maps.every((m) => m.has(t))).map(([t]) => [t, maps.reduce((s, m) => s + m.get(t)!, 0)])
}

/** A loss figure older than this is not the current state. */
export const FRESH_MS = 5 * 60_000

/**
 * What a node card may say. `losses` when any bond or port shows errors or
 * drops. `healthy` only when everything that word claims is known: the node
 * was read, every bond and port is up, Prometheus gave each of them a recent
 * zero for both errors and drops, and the controller's network checks
 * (`alert`, null when unknown) raise nothing.
 */
export function nodeHealth(
  view: { node: string; ifaces: readonly NetIface[]; unread: boolean },
  series: Map<string, IfaceSeries> | null,
  alert: boolean | null,
  now: number,
): { losses: boolean; healthy: boolean } {
  const ports = view.ifaces.filter((i) => i.kind !== 'virtual')
  const of = (d: string) => series?.get(key(view.node, d))
  const losses = ports.some((i) => (last(of(i.device)?.errs) ?? 0) > 0 || (last(of(i.device)?.drops) ?? 0) > 0)
  const clean = (i: NetIface) =>
    i.up === true && lastFresh(of(i.device)?.errs, now, FRESH_MS) === 0 && lastFresh(of(i.device)?.drops, now, FRESH_MS) === 0
  return { losses, healthy: !view.unread && !losses && alert === false && !!series && ports.length > 0 && ports.every(clean) }
}

/** Why the Prometheus figures are missing, if they are: never "does not answer" while it is loading or when it did answer. */
export type PromStatus = 'loading' | 'down' | 'unmatched' | 'ok'

export function promStatus(
  state: { phase: string; data?: Map<string, IfaceSeries> | null },
  nodes: ReadonlyArray<{ node: string; ifaces: readonly NetIface[] }>,
): PromStatus {
  if (state.phase === 'loading') return 'loading'
  if (state.phase !== 'ready' || !state.data) return 'down'
  const series = state.data
  // Answered, but none of its series carries a node name the cluster knows.
  return nodes.length > 0 && !nodes.some((n) => n.ifaces.some((i) => series.has(key(n.node, i.device)))) ? 'unmatched' : 'ok'
}

export interface LinkPeak {
  node: string
  device: string
  kind: IfaceKind
  /** Of the link's speed, in its busier direction. */
  percent: number
  at: number
  /** Busier direction at that moment, bytes per second. */
  bytesPerSecond: number
}

/**
 * The busiest links by their peak share of link speed. A link with no speed
 * has no share and is left out rather than ranked as idle.
 */
export function heaviestLinks(
  nodes: ReadonlyArray<{ node: string; ifaces: readonly NetIface[] }>,
  series: Map<string, IfaceSeries>,
): LinkPeak[] {
  const out: LinkPeak[] = []
  for (const n of nodes) {
    for (const i of n.ifaces) {
      if (i.kind === 'virtual' || !i.speedMbps) continue
      const s = series.get(key(n.node, i.device))
      const tx = new Map(s?.tx ?? [])
      let best: LinkPeak | null = null
      for (const [t, rx] of s?.rx ?? []) {
        const busier = Math.max(rx, tx.get(t) ?? 0)
        const percent = (busier * 8 * 100) / (i.speedMbps * 1e6)
        if (!best || percent > best.percent) best = { node: n.node, device: i.device, kind: i.kind, percent, at: t, bytesPerSecond: busier }
      }
      if (best) out.push(best)
    }
  }
  return out.sort((a, b) => b.percent - a.percent)
}

export interface BondBalance {
  node: string
  bond: string
  members: number
  /** The member carrying the most, and its share of what the members carried. */
  top: string
  share: number
}

/**
 * How evenly each load-sharing bond spreads its traffic over the period, for
 * bonds whose members are known and carried anything. `modes` is the agent's
 * bond mode: an active-backup bond puts everything on one port by design, and
 * a bond whose mode is unknown is not judged. `uneven` when one member carries
 * at least halfway between its even share and everything (a choice of this
 * screen, not a policy): 75 % of two, 62.5 % of four.
 */
export function bondBalance(
  nodes: ReadonlyArray<{ node: string; members: Map<string, string> | null; modes: Map<string, string> }>,
  avg: Map<string, number>,
): Array<BondBalance & { uneven: boolean }> {
  const out: Array<BondBalance & { uneven: boolean }> = []
  for (const n of nodes) {
    const byBond = new Map<string, Array<[string, number]>>()
    for (const [port, bond] of n.members ?? []) {
      const v = avg.get(key(n.node, port))
      if (v === undefined) continue
      byBond.set(bond, [...(byBond.get(bond) ?? []), [port, v]])
    }
    for (const [bond, ports] of byBond) {
      const mode = n.modes.get(bond)
      if (!mode || mode === 'active-backup' || mode === 'broadcast') continue
      const total = ports.reduce((s, [, v]) => s + v, 0)
      if (ports.length < 2 || total <= 0) continue
      const [top, v] = ports.reduce((a, b) => (b[1] > a[1] ? b : a))
      const share = v / total
      const even = 1 / ports.length
      out.push({ node: n.node, bond, members: ports.length, top, share, uneven: share >= even + (1 - even) / 2 })
    }
  }
  return out.sort((a, b) => b.share - a.share)
}

/** Bond → mode, as the node's agent reads it. */
export function bondModes(machine: Machine | undefined): Map<string, string> {
  return new Map((machine?.network?.bonds ?? []).filter((b) => b.mode).map((b) => [b.name, b.mode!]))
}

/** rx + tx averages per `node/device`. */
export function interfaceAverages(rx: PromSample[] | undefined, tx: PromSample[] | undefined): Map<string, number> {
  const out = new Map<string, number>()
  for (const s of [...(rx ?? []), ...(tx ?? [])]) {
    if (!Number.isFinite(s.value)) continue
    const k = key(s.labels.nodename ?? '', s.labels.device ?? '')
    out.set(k, (out.get(k) ?? 0) + s.value)
  }
  return out
}

export interface PodLoad {
  namespace: string
  pod: string
  node: string
  rxBytesPerSecond: number
  txBytesPerSecond: number
}

/**
 * Pods by what they received and sent, host-network pods left out: their
 * counters are the whole node's. Null when either query failed.
 */
export function podLoads(
  rx: PromSample[] | undefined,
  tx: PromSample[] | undefined,
  hostNetwork: ReadonlySet<string>,
): PodLoad[] | null {
  if (!rx || !tx) return null
  const out = new Map<string, PodLoad>()
  const add = (s: PromSample, field: 'rxBytesPerSecond' | 'txBytesPerSecond') => {
    const { namespace = '', pod = '', node = '' } = s.labels
    if (!pod || hostNetwork.has(`${namespace}/${pod}`) || !Number.isFinite(s.value)) return
    const k = `${namespace}/${pod}`
    const cur = out.get(k) ?? { namespace, pod, node, rxBytesPerSecond: 0, txBytesPerSecond: 0 }
    cur[field] += s.value
    out.set(k, cur)
  }
  for (const s of rx) add(s, 'rxBytesPerSecond')
  for (const s of tx) add(s, 'txBytesPerSecond')
  const total = (p: PodLoad) => p.rxBytesPerSecond + p.txBytesPerSecond
  return [...out.values()].filter((p) => total(p) > 0).sort((a, b) => total(b) - total(a))
}
