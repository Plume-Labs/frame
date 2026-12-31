import { afterEach, describe, expect, it, vi } from 'vitest'
import { createHearthrackClient, type GpuInfo } from './hearthrack-sdk'
import { cardsOf, gpusFromSamples, groupGpus, memoryOf, sum } from './gpus'
import { summarizeTops } from './tops'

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

describe('MIG, unknown readings and node names', () => {
  it('counts MIG instances of one card once, without multiplying power or peak TOPS', () => {
    const gpus = gpusFromSamples(['1', '2'].flatMap((i) => {
      const labels = { gpu: '0', UUID: 'GPU-a', GPU_I_ID: i, Hostname: 'n', modelName: 'A100' }
      return [
        sample('DCGM_FI_DEV_POWER_USAGE', 200, labels),
        sample('DCGM_FI_DEV_FB_USED', 10, labels),
        sample('DCGM_FI_DEV_FB_FREE', 30, labels),
      ]
    }))
    const cards = cardsOf(gpus)
    expect(gpus).toHaveLength(2)
    expect(cards).toHaveLength(1)
    expect(sum(cards.map((g) => g.powerW))).toBe(200)
    expect(memoryOf(cards)).toEqual({ used: 20, total: 80 })
    expect(summarizeTops(cards)).toMatchObject({ known: 1, used: null })
    expect(groupGpus(gpus, '', 12).groups[0].total).toBe(1)
  })

  it('leaves a missing reading unknown, out of averages and last in order', () => {
    const gpus = gpusFromSamples([
      sample('DCGM_FI_DEV_GPU_TEMP', 40, { gpu: '0', Hostname: 'n' }),
      sample('DCGM_FI_DEV_GPU_UTIL', 0, { gpu: '1', Hostname: 'n' }),
      sample('DCGM_FI_DEV_FB_USED', 10, { gpu: '1', Hostname: 'n' }),
    ])
    expect([gpus[0].utilPct, gpus[0].powerW, gpus[1].memTotalMB]).toEqual([undefined, undefined, undefined])
    const [group] = groupGpus(gpus, '', 12).groups
    expect(group.meanUtil).toBe(0)
    expect(group.shown.map((g) => g.index)).toEqual(['1', '0'])
  })

  it('finds the node of an exporter by its pod name or IP', () => {
    const nodes = new Map([['dcgm-x', 'a'], ['10.0.0.2', 'b']])
    const gpus = gpusFromSamples([
      sample('DCGM_FI_DEV_GPU_UTIL', 1, { gpu: '0', Hostname: 'dcgm-x' }),
      sample('DCGM_FI_DEV_GPU_UTIL', 1, { gpu: '0', Hostname: 'dcgm-y', instance: '10.0.0.2:9400' }),
    ], nodes)
    expect(gpus.map((g) => g.node)).toEqual(['a', 'b'])
  })
})

describe('groupGpus', () => {
  const gpu = (node: string, index: number, utilPct: number, tempC = 40): GpuInfo => ({
    node, card: `${node}/${index}`, index: `${index}`, model: 'T4', utilPct, tempC,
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
    const gpus = await createHearthrackClient().cluster.gpus()
    expect(gpus.map((g) => g.node)).toEqual(['a', 'b'])
    expect(gpus.some((g) => g.oneNode)).toBe(false)
  })

  it('falls back to one exporter and says so when Prometheus is absent', async () => {
    stub(false)
    const gpus = await createHearthrackClient().cluster.gpus()
    expect(gpus.map((g) => [g.node, g.utilPct, g.oneNode])).toEqual([['a', 5, true]])
  })
})
