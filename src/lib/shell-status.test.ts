import { describe, expect, it } from 'vitest'
import { unreadSources } from '@/lib/findings'
import { pillStatus } from '@/lib/shell-status'

const read = { phase: 'ready', data: [] }
const pill = (source: { phase: string; data?: unknown; staleError?: string }, findings: Parameters<typeof pillStatus>[0] = []) =>
  pillStatus(findings, unreadSources({ nodes: read, ceph: source }))

describe('pillStatus', () => {
  it('is never ok while a source is loading, failed or stale', () => {
    for (const source of [{ phase: 'loading' }, { phase: 'error' }, { ...read, staleError: 'timeout' }]) {
      expect(pill(source)).toBe('unknown')
    }
    expect(pill(read)).toBe('ok')
  })

  it('is never ok when a source had nothing to read', () => {
    expect(pill({ phase: 'ready', data: null })).toBe('partial')
  })

  it('does not turn information into a problem, nor let it hide an unread source', () => {
    expect(pill(read, [{ tone: 'primary' }])).toBe('ok')
    expect(pill({ phase: 'error' }, [{ tone: 'primary' }])).toBe('unknown')
  })

  it('reports a finding over an unread source, with the worst tone', () => {
    expect(pill({ phase: 'error' }, [{ tone: 'warning' }])).toBe('warning')
    expect(pill(read, [{ tone: 'warning' }, { tone: 'destructive' }])).toBe('destructive')
  })
})
