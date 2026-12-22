// Every link of every machine as its agent measures it, busiest first: what
// the Network screen ranks when Prometheus cannot. Pure.

import type { LinkTraffic, Machine } from './machines'
import { agentFreshness } from './disk-inventory'
import { fixed } from '@/i18n'

export interface BottleneckRow {
  node: string
  name: string
  /** A bond, or the port of one, which reads differently from a lone port. */
  kind: 'bond' | 'member' | 'port'
  traffic: LinkTraffic
  /** The agent stopped reporting: these are the last figures, not current ones. */
  stale: boolean
}

function score(t: LinkTraffic): number {
  return t.peakUtilizationPercent ?? -1
}

/**
 * Links with a figure to compare come first, by their peak over 15 minutes; links
 * that give no speed follow, by bytes, since their percentage is unknown and not
 * zero. Links with no rates yet are left out: nothing to rank.
 */
export function rankLinks(machines: Machine[], now: number): BottleneckRow[] {
  const rows: BottleneckRow[] = []
  for (const m of machines) {
    const node = m.nodeRef || m.name
    const { stale } = agentFreshness(m.network?.observedAt ?? null, now)
    for (const b of m.network?.bonds ?? []) if (b.traffic) rows.push({ node, name: b.name, kind: 'bond', traffic: b.traffic, stale })
    for (const i of m.network?.interfaces ?? []) {
      if (i.traffic) rows.push({ node, name: i.name, kind: i.master ? 'member' : 'port', traffic: i.traffic, stale })
    }
  }
  const peakBytes = (t: LinkTraffic) => Math.max(t.peakRxBytesPerSecond, t.peakTxBytesPerSecond)
  return rows.sort((a, b) => score(b.traffic) - score(a.traffic) || peakBytes(b.traffic) - peakBytes(a.traffic))
}

export function rateLabel(bytesPerSecond: number): string {
  const bits = bytesPerSecond * 8
  if (bits >= 1e9) return `${fixed(bits / 1e9, 1)} Gb/s`
  if (bits >= 1e6) return `${fixed(bits / 1e6, 1)} Mb/s`
  return `${Math.round(bits / 1e3)} kb/s`
}

export function percentLabel(p: number | undefined): string {
  return p === undefined ? '—' : `${p} %`
}
