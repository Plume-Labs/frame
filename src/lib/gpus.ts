import type { PromSample } from '@/lib/ceph-diagnostic'
import type { GpuInfo } from '@/lib/hearthrack-sdk'

/** Every series the GPU screens read, in one query whatever the number of nodes. */
export const DCGM_QUERY =
  '{__name__=~"DCGM_FI_DEV_(GPU_UTIL|FB_USED|FB_FREE|GPU_TEMP|POWER_USAGE|ENC_UTIL|DEC_UTIL)"}'

/** The values that were read: a missing one is unknown, never zero. */
const read = (values: (number | undefined)[]) => values.filter((v): v is number => v !== undefined)
export const sum = (values: (number | undefined)[]) => {
  const v = read(values)
  return v.length ? v.reduce((a, b) => a + b, 0) : undefined
}
export const mean = (values: (number | undefined)[]) => {
  const total = sum(values)
  return total === undefined ? undefined : total / read(values).length
}
export const max = (values: (number | undefined)[]) => {
  const v = read(values)
  return v.length ? Math.max(...v) : undefined
}

/**
 * DCGM samples, from Prometheus or an exporter's own text, one entry per device
 * (a whole card or a MIG instance). `exporterNodes` gives the node of an exporter
 * pod, by pod name or IP: without a relabeling, `Hostname` may be the pod's name.
 */
export function gpusFromSamples(samples: PromSample[], exporterNodes: ReadonlyMap<string, string> = new Map()): GpuInfo[] {
  const byDevice = new Map<string, GpuInfo & { fbFree?: number }>()
  for (const { labels: l, value } of samples) {
    // `node` is a scrape relabeling; `instance` is the exporter's IP:port.
    const node = l.node || exporterNodes.get(l.Hostname) || exporterNodes.get(l.instance?.replace(/:\d+$/, ''))
      || l.Hostname || l.instance || ''
    const index = l.GPU_I_ID ? `${l.gpu}.${l.GPU_I_ID}` : (l.gpu ?? '0')
    const key = `${node}/${index}`
    const g: GpuInfo & { fbFree?: number } = byDevice.get(key) ?? {
      index, node, card: `${node}/${l.UUID || (l.gpu ?? '0')}`, model: 'GPU', mig: !!l.GPU_I_ID,
    }
    g.model = l.modelName || g.model
    // Without honorLabels, Prometheus moves the workload's labels to `exported_*`.
    g.namespace = l.exported_namespace || l.namespace || g.namespace
    g.pod = l.exported_pod || l.pod || g.pod
    const name = Number.isFinite(value) ? l.__name__ : ''
    if (name === 'DCGM_FI_DEV_GPU_UTIL') g.utilPct = value
    else if (name === 'DCGM_FI_DEV_FB_USED') g.memUsedMB = value
    else if (name === 'DCGM_FI_DEV_FB_FREE') g.fbFree = value
    else if (name === 'DCGM_FI_DEV_GPU_TEMP') g.tempC = value
    else if (name === 'DCGM_FI_DEV_POWER_USAGE') g.powerW = value
    else if (name === 'DCGM_FI_DEV_ENC_UTIL') g.encUtil = value
    else if (name === 'DCGM_FI_DEV_DEC_UTIL') g.decUtil = value
    byDevice.set(key, g)
  }
  return Array.from(byDevice.values())
    .map(({ fbFree, ...g }) => ({
      ...g,
      memTotalMB: g.memUsedMB === undefined || fbFree === undefined ? undefined : g.memUsedMB + fbFree,
    }))
    .sort((a, b) => a.node.localeCompare(b.node) || a.index.localeCompare(b.index, undefined, { numeric: true }))
}

/**
 * One entry per physical card. MIG instances share their card's temperature and
 * power (never added up); their memory adds up.
 */
export function cardsOf(gpus: GpuInfo[]): GpuInfo[] {
  const byCard = new Map<string, GpuInfo[]>()
  for (const g of gpus) byCard.set(g.card, [...(byCard.get(g.card) ?? []), g])
  return Array.from(byCard.values(), (all) => ({
    ...all[0],
    index: all[0].index.split('.')[0],
    utilPct: mean(all.map((g) => g.utilPct)),
    tempC: max(all.map((g) => g.tempC)),
    powerW: max(all.map((g) => g.powerW)),
    memUsedMB: sum(all.map((g) => g.memUsedMB)),
    memTotalMB: sum(all.map((g) => g.memTotalMB)),
  }))
}

/** Used over total memory of the cards where both were read. */
export function memoryOf(gpus: GpuInfo[]): { used?: number; total?: number } {
  const both = gpus.filter((g) => g.memUsedMB !== undefined && g.memTotalMB !== undefined)
  return { used: sum(both.map((g) => g.memUsedMB)), total: sum(both.map((g) => g.memTotalMB)) }
}

/** Tesla-class cards throttle in the mid-80s: from here a card comes first. */
export const TEMP_OK_C = 85

/** Worst first: throttling heat, then the busiest, then the fullest. */
function byConcern(a: GpuInfo, b: GpuInfo): number {
  // Unknown sorts after any reading.
  const full = (g: GpuInfo) => (g.memTotalMB && g.memUsedMB !== undefined ? g.memUsedMB / g.memTotalMB : -1)
  const hot = (g: GpuInfo) => Number((g.tempC ?? 0) >= TEMP_OK_C)
  return hot(b) - hot(a) || (b.utilPct ?? -1) - (a.utilPct ?? -1) || full(b) - full(a)
}

/**
 * The GPUs matching `query` (node, model or pod), grouped by node, worst node
 * and worst card first, cut after `limit` cards so the page stays bounded.
 */
export function groupGpus(gpus: GpuInfo[], query: string, limit: number) {
  const q = query.trim().toLowerCase()
  const found = gpus
    .filter((g) => !q || [g.node, g.model, g.pod].some((s) => s?.toLowerCase().includes(q)))
    .sort(byConcern)
  const nodes = new Map<string, GpuInfo[]>()
  for (const g of found) nodes.set(g.node, [...(nodes.get(g.node) ?? []), g])
  let room = limit
  const groups: { node: string; total: number; meanUtil?: number; shown: GpuInfo[] }[] = []
  for (const [node, all] of nodes) {
    if (room <= 0) break
    const shown = all.slice(0, room)
    room -= shown.length
    const cards = cardsOf(all)
    groups.push({ node, total: cards.length, meanUtil: mean(cards.map((g) => g.utilPct)), shown })
  }
  return { groups, matched: found.length, folded: Math.max(0, found.length - limit) }
}
