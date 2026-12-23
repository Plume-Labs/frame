import { afterEach, describe, expect, it, vi } from 'vitest'
import { createFrameClient, type GpuInfo } from './frame-sdk'
import { gpusFromSamples, groupGpus } from './gpus'

const sample = (name: string, value: number, labels: Record<string, string>) => ({
  labels: { __name__: name, ...labels },
  value,
})

describe('gpusFromSamples', () => {
  it('keeps the same index on two nodes apart and reads the workload pod behind a scrape', () => {
    const gpus = gpusFromSamples(['a', 'b'].flatMap((node) => [
      sample('DCGM_FI_DEV_FB_USED', 10, { gpu: '0', Hostname: node, pod: 'dcgm-x', exported_pod: `chat-${node}` }),
      sample('DCGM_FI_DEV_FB_FREE', 30, { gpu: '0', Hostname: node }),
    ]))
    expect(gpus.map((g) => [g.node, g.pod, g.memTotalMB])).toEqual([['a', 'chat-a', 40], ['b', 'chat-b', 40]])
  })
})

describe('groupGpus', () => {
  const gpu = (node: string, index: number, utilPct: number, tempC = 40): GpuInfo => ({
    node, index: `${index}`, model: 'T4', utilPct, tempC,
    memUsedMB: 0, memTotalMB: 1, powerW: 0, encUtil: 0, decUtil: 0,
  })
  const fleet = Array.from({ length: 400 }, (_, i) => gpu(`n${Math.floor(i / 8)}`, i % 8, i % 90))
  fleet.push(gpu('hot', 0, 0, 90))

  it('never shows more than the limit, the throttling card first, and counts the rest', () => {
    const { groups, folded } = groupGpus(fleet, '', 12)
    const shown = groups.flatMap((g) => g.shown)
    expect(shown).toHaveLength(12)
    expect(shown[0].node).toBe('hot')
    expect(folded).toBe(fleet.length - shown.length)
  })

  it('finds a node beyond the first page', () => {
    expect(groupGpus(fleet, 'n49', 12).groups.map((g) => g.node)).toEqual(['n49'])
  })
})

describe('cluster.gpus()', () => {
  afterEach(() => vi.unstubAllGlobals())

  function stub(prometheus: boolean) {
    vi.stubGlobal('window', {})
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('/pods?labelSelector=')) {
        const items = !prometheus && url.includes('prometheus') ? [] : [{ metadata: { name: 'p' }, status: { phase: 'Running' } }]
        return new Response(JSON.stringify({ items }))
      }
      if (url.endsWith('/metrics')) return new Response('DCGM_FI_DEV_GPU_UTIL{gpu="0",Hostname="a"} 5\n')
      return new Response(JSON.stringify({ data: { result: ['a', 'b'].map((n) => ({
        metric: { __name__: 'DCGM_FI_DEV_GPU_UTIL', gpu: '0', Hostname: n }, value: [0, '5'],
      })) } }))
    }))
  }

  it('reads every node from Prometheus', async () => {
    stub(true)
    const gpus = await createFrameClient().cluster.gpus()
    expect(gpus.map((g) => g.node)).toEqual(['a', 'b'])
    expect(gpus.some((g) => g.oneNode)).toBe(false)
  })

  it('falls back to one exporter and says so when Prometheus is absent', async () => {
    stub(false)
    const gpus = await createFrameClient().cluster.gpus()
    expect(gpus.map((g) => [g.node, g.utilPct, g.oneNode])).toEqual([['a', 5, true]])
  })
})
