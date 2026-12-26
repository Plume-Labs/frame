import { describe, expect, it } from 'vitest'
import { STALE_LISTS_SECONDS, nodeUpdateRank, nodeUpdateRows, type NodeUpdateSamples } from '@/lib/node-updates'

const s = (labels: Record<string, string>, value = 1) => ({ labels, value })
const fresh = 3600

/** A full answer for node a: one pending security package, nothing else. */
const answer = (over: NodeUpdateSamples = {}): NodeUpdateSamples => ({
  success: [s({ node: 'a' })],
  pending: [s({ node: 'a', package: 'libc6', installed: '1', candidate: '2', security: 'true' })],
  held: [],
  reboot: [s({ node: 'a' }, 0)],
  listsAge: [s({ node: 'a' }, fresh)],
  ...over,
})

const row = (nodes: string[] | null, res: NodeUpdateSamples, node = 'a') => nodeUpdateRows(nodes, res).find((r) => r.node === node)!

describe('nodeUpdateRows', () => {
  it('reads a successful reading', () => {
    const r = row(['a'], answer())
    expect(r.state).toBe('pending')
    expect(r.security).toBe(1)
    expect(r.reboot).toBe(false)
  })

  it('says up to date only with a successful reading, fresh lists and no reboot needed', () => {
    expect(row(['a'], answer({ pending: [] })).state).toBe('upToDate')
  })

  it('never says up to date with held packages', () => {
    const r = row(['a'], answer({ pending: [], held: [s({ node: 'a', package: 'linux-image-generic' })] }))
    expect(r.state).not.toBe('upToDate')
    expect(r.state).toBe('held')
    expect(r.held).toEqual(['linux-image-generic'])
  })

  it('never says up to date when a reboot is needed or its need is unknown', () => {
    expect(row(['a'], answer({ pending: [], reboot: [s({ node: 'a' })] })).state).toBe('reboot')
    for (const reboot of [[], undefined]) {
      const r = row(['a'], answer({ pending: [], reboot }))
      expect(r.state).toBe('unknown')
      expect(r.reason).toBe('rebootUnknown')
    }
  })

  it.each([
    ['Prometheus absent', null, 'noReading'],
    ['no series for the node', answer({ success: [s({ node: 'b' })] }), 'noReading'],
    ['the success query failed', answer({ success: undefined }), 'noReading'],
    ['the package query failed', answer({ pending: undefined }), 'noReading'],
    ['the held query failed', answer({ held: undefined }), 'noReading'],
    ['a failed reading', answer({ success: [s({ node: 'a' }, 0)], pending: [] }), 'readFailed'],
    ['a failure on a duplicate scrape', answer({ success: [s({ node: 'a' }), s({ node: 'a' }, 0)], pending: [] }), 'readFailed'],
    ['old lists', answer({ pending: [], listsAge: [s({ node: 'a' }, STALE_LISTS_SECONDS + 1)] }), 'staleLists'],
    ['no lists age', answer({ pending: [], listsAge: [] }), 'staleLists'],
    ['the lists query failed', answer({ pending: [], listsAge: undefined }), 'staleLists'],
  ] as const)('is never up to date when %s', (_, res, reason) => {
    const r = row(['a'], res as NodeUpdateSamples)
    expect(r.state).toBe('unknown')
    expect(r.reason).toBe(reason)
  })

  it('lists every node of the cluster, with or without series', () => {
    expect(nodeUpdateRows(['b', 'a'], answer()).map((r) => r.node)).toEqual(['a', 'b'])
  })

  it('falls back on the nodes that report when the Node list is unreadable', () => {
    expect(nodeUpdateRows(null, answer()).map((r) => r.node)).toEqual(['a'])
  })

  it('counts a package scraped twice once', () => {
    const p = s({ node: 'a', package: 'libc6', installed: '1', candidate: '2', security: 'true' })
    expect(row(['a'], answer({ pending: [p, p] })).packages).toHaveLength(1)
  })

  it('keeps the reboot flag and the lists age of a failed reading', () => {
    const r = row(['a'], answer({ success: [s({ node: 'a' }, 0)], reboot: [s({ node: 'a' })] }))
    expect(r.reboot).toBe(true)
    expect(r.listsAgeSeconds).toBe(fresh)
    expect(r.packages).toEqual([])
  })

  it('ranks security first and an up-to-date node last', () => {
    const rows = nodeUpdateRows(['a', 'b', 'c'], answer({
      success: [s({ node: 'a' }), s({ node: 'b' })],
      listsAge: [s({ node: 'a' }, fresh), s({ node: 'b' }, fresh)],
      reboot: [s({ node: 'a' }, 0), s({ node: 'b' }, 0)],
    }))
    const [a, b, c] = rows.map(nodeUpdateRank)
    expect(a).toBeGreaterThan(c)
    expect(c).toBeGreaterThan(b)
    expect(b).toBe(0)
  })
})
