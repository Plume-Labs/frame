import type { PromSample } from '@/lib/ceph-diagnostic'

/** What hearthrack-node-updates publishes (docs/specs/2026-12-26-mises-a-jour-des-noeuds.md). */
export const NODE_UPDATE_QUERIES = {
  success: 'hearthrack_node_updates_read_success',
  pending: 'hearthrack_node_update_pending',
  held: 'hearthrack_node_update_held',
  reboot: 'hearthrack_node_reboot_required',
  listsAge: 'hearthrack_node_apt_lists_age_seconds',
} as const

export type NodeUpdateKey = keyof typeof NODE_UPDATE_QUERIES
export type NodeUpdateSamples = Partial<Record<NodeUpdateKey, PromSample[]>> | null

/**
 * Past this the node's view of the archive is too old to say "up to date". The age
 * is the oldest security index's, counted from its publication, so it is never
 * zero; a week leaves room for a node that updates its lists daily.
 */
export const STALE_LISTS_SECONDS = 7 * 24 * 3600

export interface PendingPackage {
  name: string
  installed: string
  candidate: string
  security: boolean
}

/**
 * upToDate only with nothing pending, nothing held, no reboot needed and a
 * reading to trust. held: the updates of a held package are not computed, so
 * the node cannot be called up to date.
 * unknown: no reading, a failed one, security lists too old (or not known), or
 * nothing pending but the need for a reboot not known.
 */
export type NodeUpdateState = 'upToDate' | 'pending' | 'reboot' | 'held' | 'unknown'
export type UnknownReason = 'noReading' | 'readFailed' | 'staleLists' | 'rebootUnknown'

export interface NodeUpdateRow {
  node: string
  state: NodeUpdateState
  reason?: UnknownReason
  /** Empty unless the reading succeeded. */
  packages: PendingPackage[]
  security: number
  held: string[] | null
  reboot: boolean | null
  listsAgeSeconds: number | null
}

const byNode = (samples: PromSample[] | undefined) => {
  const m = new Map<string, PromSample[]>()
  for (const s of samples ?? []) {
    const n = s.labels.node
    if (n) m.set(n, [...(m.get(n) ?? []), s])
  }
  return m
}

/**
 * One row per node. `nodes` is the cluster's Node list, so a node with no series
 * at all is a row, unknown; null when it could not be read (the series' nodes are
 * used). Two scrapes of one pod (annotations and a PodMonitor) give duplicate
 * series: a failure on either wins, packages are counted once.
 */
export function nodeUpdateRows(nodes: string[] | null, res: NodeUpdateSamples): NodeUpdateRow[] {
  const success = byNode(res?.success)
  const pending = byNode(res?.pending)
  const held = byNode(res?.held)
  const reboot = byNode(res?.reboot)
  const age = byNode(res?.listsAge)
  const names = nodes ?? [...success.keys()]
  return [...new Set(names)].sort().map((node): NodeUpdateRow => {
    const ok = success.get(node)
    const ages = age.get(node)
    const listsAgeSeconds = res?.listsAge && ages?.length ? Math.max(...ages.map((s) => s.value)) : null
    const reboots = reboot.get(node)
    const row: NodeUpdateRow = {
      node,
      state: 'unknown',
      packages: [],
      security: 0,
      held: null,
      reboot: res?.reboot && reboots?.length ? reboots.some((s) => s.value === 1) : null,
      listsAgeSeconds,
    }
    if (!res?.success || !ok?.length) return { ...row, reason: 'noReading' }
    if (ok.some((s) => s.value !== 1)) return { ...row, reason: 'readFailed' }
    // Without the package list or the held list the reading cannot be shown either.
    if (!res.pending || !res.held) return { ...row, reason: 'noReading' }
    const packages = [...new Map((pending.get(node) ?? []).map((s) => [s.labels.package, toPackage(s)])).values()]
      .filter((p) => p.name)
      .sort((a, b) => a.name.localeCompare(b.name))
    const full = {
      ...row,
      packages,
      security: packages.filter((p) => p.security).length,
      held: [...new Set((held.get(node) ?? []).map((s) => s.labels.package).filter(Boolean))].sort(),
    }
    if (listsAgeSeconds === null || !(listsAgeSeconds <= STALE_LISTS_SECONDS)) return { ...full, state: 'unknown', reason: 'staleLists' }
    if (packages.length) return { ...full, state: 'pending' }
    if (full.reboot === null) return { ...full, state: 'unknown', reason: 'rebootUnknown' }
    if (full.reboot) return { ...full, state: 'reboot' }
    return { ...full, state: full.held.length ? 'held' : 'upToDate' }
  })
}

const toPackage = (s: PromSample): PendingPackage => ({
  name: s.labels.package ?? '',
  installed: s.labels.installed ?? '',
  candidate: s.labels.candidate ?? '',
  security: s.labels.security === 'true',
})

/** Problems first in a long list: security, then a reboot or anything pending, then unknown. */
export function nodeUpdateRank(r: NodeUpdateRow): number {
  if (r.security > 0) return 3
  if (r.reboot || r.packages.length > 0) return 2
  return r.state === 'unknown' || r.state === 'held' ? 1 : 0
}
