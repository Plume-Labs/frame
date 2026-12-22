import { describe, expect, it } from 'vitest'
import { unreadSources } from '@/lib/findings'
import { activeOperations, pillStatus } from '@/lib/shell-status'
import type { Install } from '@/lib/installs'
import type { UpdateRequestView } from '@/lib/frame-sdk'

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

  it('reports a finding over an unread source, with the worst tone', () => {
    expect(pill({ phase: 'error' }, [{ tone: 'warning' }])).toBe('warning')
    expect(pill(read, [{ tone: 'warning' }, { tone: 'destructive' }])).toBe('destructive')
  })
})

describe('activeOperations', () => {
  it('keeps only what is not over', () => {
    const install = (phase: Install['phase']) => ({ name: phase, namespace: 'n', machineRef: 'm', phase, failedPhase: '' }) as Install
    const update = (phase: string) => ({ name: phase, phase, targetVersion: 'v', rollback: false }) as UpdateRequestView
    const entries = activeOperations({
      installs: [install('Ready'), install('Failed'), install('Pending')],
      updates: [update('Succeeded'), update('Refused'), update('Applying')],
    })
    expect(entries.map((e) => e.key)).toEqual(['install-n/Pending', 'update-Applying'])
  })
})
