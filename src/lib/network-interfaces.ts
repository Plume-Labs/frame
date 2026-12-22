// The Network screen's interfaces, found in each node's node-exporter metrics
// rather than taken from a fixed list of names (no node has to be called
// eth0). Pure.

import type { Machine } from './machines'

export type IfaceKind = 'bond' | 'physical' | 'virtual'

/** One interface's counters since the node booted (node-exporter netdev). */
export interface NetIface {
  device: string
  kind: IfaceKind
  rxBytes: number
  txBytes: number
  rxPackets: number
  txPackets: number
  rxErrs: number
  txErrs: number
  rxDrop: number
  txDrop: number
}

/**
 * Pod plumbing and overlays the CNI creates: listed only when Settings names
 * them. shortcut: a name pattern, not the kernel's device type; extend it when
 * a CNI's devices show up as physical.
 */
const VIRTUAL = /^(lo|veth.*|cali.*|cni.*|flannel.*|cilium.*|lxc.*|vxlan.*|tunl.*|kube-.*|docker.*|br-.*|virbr.*|tap.*|[a-f0-9]{15})$/

const SERIES = /^(node_network_(?:receive|transmit)_(?:bytes|packets|errs|drop)_total|node_bonding_slaves)\{([^}]*)\}\s+(\S+)/gm
const LABEL = /(\w+)="((?:[^"\\]|\\.)*)"/g

const FIELD: Record<string, keyof Omit<NetIface, 'device' | 'kind'>> = {
  node_network_receive_bytes_total: 'rxBytes',
  node_network_transmit_bytes_total: 'txBytes',
  node_network_receive_packets_total: 'rxPackets',
  node_network_transmit_packets_total: 'txPackets',
  node_network_receive_errs_total: 'rxErrs',
  node_network_transmit_errs_total: 'txErrs',
  node_network_receive_drop_total: 'rxDrop',
  node_network_transmit_drop_total: 'txDrop',
}

/**
 * Every interface in one node's node-exporter text: bonds and physical ports
 * always, a virtual device only when `wanted` names it.
 */
export function parseInterfaces(text: string, wanted: readonly string[] = []): NetIface[] {
  const byDevice = new Map<string, NetIface>()
  const bonds = new Set<string>()
  for (const m of text.matchAll(SERIES)) {
    const labels = Object.fromEntries([...m[2].matchAll(LABEL)].map((l) => [l[1], l[2]]))
    if (m[1] === 'node_bonding_slaves') {
      if (labels.master) bonds.add(labels.master)
      continue
    }
    const device = labels.device
    if (!device) continue
    const i = byDevice.get(device) ?? {
      device,
      kind: 'physical',
      rxBytes: 0,
      txBytes: 0,
      rxPackets: 0,
      txPackets: 0,
      rxErrs: 0,
      txErrs: 0,
      rxDrop: 0,
      txDrop: 0,
    }
    const v = Number(m[3])
    i[FIELD[m[1]]] = Number.isFinite(v) ? v : 0
    byDevice.set(device, i)
  }
  const order: Record<IfaceKind, number> = { bond: 0, physical: 1, virtual: 2 }
  return [...byDevice.values()]
    .map((i) => ({ ...i, kind: (bonds.has(i.device) ? 'bond' : VIRTUAL.test(i.device) ? 'virtual' : 'physical') as IfaceKind }))
    .filter((i) => i.kind !== 'virtual' || wanted.includes(i.device))
    .sort((a, b) => order[a.kind] - order[b.kind] || a.device.localeCompare(b.device))
}

/** Names Settings asked for that this node does not have. */
export function missingWanted(ifaces: readonly NetIface[], wanted: readonly string[]): string[] {
  return wanted.filter((w) => !ifaces.some((i) => i.device === w))
}

/**
 * Port → bond, from the node's agent (FrameMachine status): node-exporter
 * counts a bond's members but does not name them. Null when the agent has not
 * reported this node's links.
 */
export function bondMembership(machine: Machine | undefined): Map<string, string> | null {
  const n = machine?.network
  if (!n || n.error || (!n.interfaces && !n.bonds)) return null
  const out = new Map<string, string>()
  for (const i of n.interfaces ?? []) if (i.master) out.set(i.name, i.master)
  for (const b of n.bonds ?? []) for (const m of b.members ?? []) out.set(m.name, b.name)
  return out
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
  // Known only when every bond has named members: an agent that reports no bond leaves its ports unplaced.
  const named = new Set(members?.values() ?? [])
  const unknown = ifaces.some((i) => i.kind === 'bond' && !named.has(i.device))
  const devices = ifaces
    .filter((i) => i.kind === 'bond' || (i.kind === 'physical' && !unknown && !members?.has(i.device)))
    .map((i) => i.device)
  return { devices, partial: unknown && ifaces.some((i) => i.kind === 'physical') }
}

/** A PromQL regex (inside a double-quoted string) matching exactly these device names. */
export function deviceMatcher(devices: readonly string[]): string {
  return [...new Set(devices)]
    .map((d) => d.replace(/[.*+?^${}()|[\]\\]/g, '\\\\$&'))
    .sort()
    .join('|')
}
