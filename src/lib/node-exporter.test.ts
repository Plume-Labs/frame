import { afterEach, describe, expect, it, vi } from 'vitest'
import { createHearthrackClient } from './hearthrack-sdk'
import { interfacesOf } from './network-interfaces'
import { parseExposition, samplesByNode, valueOf } from './node-exporter'

const TEXT = [
  '# HELP node_ksmd_run whether ksmd runs',
  'node_ksmd_run 1',
  'node_ksmd_pages_sharing 2048',
  'node_timex_sync_status 1',
  'node_filesystem_size_bytes{device="/dev/x",mountpoint="/scratch"} 1000',
  'node_filesystem_avail_bytes{device="/dev/x",mountpoint="/scratch"} 400',
  'node_filesystem_size_bytes{device="/dev/y",mountpoint="/"} 9',
  'node_network_info{device="port-a",operstate="up"} 1',
  'node_network_speed_bytes{device="port-a"} 1.25e+08',
  'node_network_receive_bytes_total{device="port-a"} 5',
  'node_network_receive_bytes_total{device="veth1234"} 7',
  'node_bonding_slaves{master="bond0"} 2',
].join('\n')

/** What Prometheus answers for the same series, with the labels its scrape adds. */
const asProm = (node: string) =>
  parseExposition(TEXT).map((s) => ({ ...s, labels: { ...s.labels, instance: `${node}:9100`, job: 'node-exporter' } }))
const uname = (node: string) => ({ labels: { __name__: 'node_uname_info', instance: `${node}:9100`, nodename: node }, value: 1 })

describe('parseExposition', () => {
  it('reads series with and without labels, and skips comments', () => {
    const samples = parseExposition(TEXT)
    expect(samples.every((s) => s.labels.__name__ && !s.labels.__name__.startsWith('#'))).toBe(true)
    expect(valueOf(samples, 'node_ksmd_run')).toBe(1)
    expect(valueOf(samples, 'node_filesystem_size_bytes', { mountpoint: '/scratch' })).toBe(1000)
    expect(valueOf(samples, 'node_filesystem_size_bytes', { mountpoint: '/none' })).toBeUndefined()
  })

  it('gives the same interfaces as the series Prometheus holds for that node', () => {
    const fromProm = samplesByNode(asProm('a'), [uname('a')]).get('a')!
    expect(interfacesOf(fromProm)).toEqual(interfacesOf(parseExposition(TEXT)))
  })
})

describe('samplesByNode', () => {
  it('names each series by the node its instance reports, and keeps a node that matched nothing', () => {
    const byNode = samplesByNode([...asProm('a'), ...asProm('b')], [uname('a'), uname('b'), uname('c')])
    expect([...byNode.keys()].sort()).toEqual(['a', 'b', 'c'])
    expect(byNode.get('a')!.every((s) => s.labels.instance === 'a:9100')).toBe(true)
    expect(byNode.get('c')).toEqual([])
  })

  it('drops a series whose instance no node_uname_info names', () => {
    expect([...samplesByNode(asProm('z'), [uname('a')]).values()].flat()).toEqual([])
  })
})

describe('node-exporter reads', () => {
  afterEach(() => vi.unstubAllGlobals())

  const NODES = ['a', 'b', 'c']

  /** `prom`: what Prometheus does. Counts the exporters' own /metrics reads. */
  function stub(prom: 'up' | 'absent' | 'no-node-exporter' | 'other-names' | 'partial' | 'uname-only') {
    const scrapes = { count: 0 }
    vi.stubGlobal('window', {})
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = decodeURIComponent(String(input))
      if (url.includes('/pods?labelSelector=')) {
        if (url.includes('prometheus')) {
          const items = prom === 'absent' ? [] : [{ metadata: { name: 'p' }, status: { phase: 'Running' } }]
          return new Response(JSON.stringify({ items }))
        }
        return new Response(JSON.stringify({ items: NODES.map((n) => ({ metadata: { name: `ne-${n}` }, spec: { nodeName: n } })) }))
      }
      if (url.endsWith('/metrics')) {
        scrapes.count++
        return new Response(TEXT)
      }
      const names = prom === 'other-names' ? NODES.map((n) => `host-${n}`) : prom === 'partial' ? NODES.slice(0, 2) : NODES
      const samples = url.includes('query=node_uname_info')
        ? names.map(uname)
        : prom === 'uname-only' ? [] : names.flatMap(asProm)
      const result = samples.map((s) => ({ metric: s.labels, value: [0, String(s.value)] }))
      return new Response(JSON.stringify({ data: { result: prom === 'no-node-exporter' ? [] : result } }))
    }))
    return scrapes
  }

  it('reads every node from Prometheus without scraping a single exporter', async () => {
    const scrapes = stub('up')
    const cluster = createHearthrackClient().cluster
    const [ksm, ptp, net] = await Promise.all([cluster.ksm(), cluster.ptp(), cluster.network()])
    expect(scrapes.count).toBe(0)
    expect(ksm.nodes.map((n) => n.node)).toEqual(NODES)
    expect(ksm.enabledNodes).toBe(NODES.length)
    expect(ptp.every((n) => n.synced)).toBe(true)
    expect(net.every((n) => !n.unread && n.ifaces.some((i) => i.device === 'port-a'))).toBe(true)
    expect(net.flatMap((n) => n.ifaces).some((i) => i.device.startsWith('veth'))).toBe(false)
  })

  // Every exporter here says KSM runs and the clock is synced: a node Prometheus
  // holds nothing for must still say so, read from its exporter, never default to zero.
  it('reads from its exporter exactly each node Prometheus holds no series for, with the same result', async () => {
    const fromProm = await (stub('up'), createHearthrackClient().cluster.ksm())
    vi.unstubAllGlobals()
    const scraped = { absent: 3, 'no-node-exporter': 3, 'other-names': 3, 'uname-only': 3, partial: 1 } as const
    for (const [prom, count] of Object.entries(scraped) as Array<[keyof typeof scraped, number]>) {
      const scrapes = stub(prom)
      const cluster = createHearthrackClient().cluster
      expect(await cluster.ksm(), prom).toEqual(fromProm)
      expect((await cluster.ptp()).map((n) => [n.node, n.synced]), prom).toEqual(NODES.map((n) => [n, true]))
      expect(scrapes.count, prom).toBe(2 * count)
      vi.unstubAllGlobals()
    }
  })
})
