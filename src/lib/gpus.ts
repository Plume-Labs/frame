import type { PromSample } from '@/lib/ceph-diagnostic'
import type { GpuInfo } from '@/lib/frame-sdk'

/** Every series the GPU screens read, in one query whatever the number of nodes. */
export const DCGM_QUERY =
  '{__name__=~"DCGM_FI_DEV_(GPU_UTIL|FB_USED|FB_FREE|GPU_TEMP|POWER_USAGE|ENC_UTIL|DEC_UTIL)"}'

/** DCGM samples, from Prometheus or an exporter's own text, one entry per device. */
export function gpusFromSamples(samples: PromSample[]): GpuInfo[] {
  const byDevice = new Map<string, GpuInfo & { fbFree: number }>()
  for (const { labels: l, value } of samples) {
    // `node` is a scrape relabeling; the exporter's own `Hostname` otherwise.
    const node = l.node || l.Hostname || l.instance || ''
    const index = l.GPU_I_ID ? `${l.gpu}.${l.GPU_I_ID}` : (l.gpu ?? '0')
    const key = `${node}/${index}`
    const g: GpuInfo & { fbFree: number } = byDevice.get(key) ?? {
      index, node, model: 'GPU', utilPct: 0, memUsedMB: 0, memTotalMB: 0, fbFree: 0,
      tempC: 0, powerW: 0, encUtil: 0, decUtil: 0,
    }
    g.model = l.modelName || g.model
    // Without honorLabels, Prometheus moves the workload's labels to `exported_*`.
    g.namespace = l.exported_namespace || l.namespace || g.namespace
    g.pod = l.exported_pod || l.pod || g.pod
    const name = l.__name__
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
    .map(({ fbFree, ...g }) => ({ ...g, memTotalMB: g.memUsedMB + fbFree }))
    .sort((a, b) => a.node.localeCompare(b.node) || a.index.localeCompare(b.index, undefined, { numeric: true }))
}

/** Tesla-class cards throttle in the mid-80s: from here a card comes first. */
export const TEMP_OK_C = 85

/** Worst first: throttling heat, then the busiest, then the fullest. */
function byConcern(a: GpuInfo, b: GpuInfo): number {
  const full = (g: GpuInfo) => (g.memTotalMB ? g.memUsedMB / g.memTotalMB : 0)
  return Number(b.tempC >= TEMP_OK_C) - Number(a.tempC >= TEMP_OK_C) || b.utilPct - a.utilPct || full(b) - full(a)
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
  const groups: { node: string; total: number; meanUtil: number; shown: GpuInfo[] }[] = []
  for (const [node, all] of nodes) {
    if (room <= 0) break
    const shown = all.slice(0, room)
    room -= shown.length
    groups.push({ node, total: all.length, meanUtil: all.reduce((s, g) => s + g.utilPct, 0) / all.length, shown })
  }
  return { groups, matched: found.length, folded: Math.max(0, found.length - limit) }
}
