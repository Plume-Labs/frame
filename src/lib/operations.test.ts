import { describe, expect, it } from 'vitest'

import { en } from '@/i18n/en'
import { PHASE_ORDER, isTerminal as installOver } from '@/lib/installs'
import {
  crToReplacement,
  isTerminal as osdOver,
  REPLACEMENT_STEPS,
  TERMINAL_PHASES,
  type HearthOSDReplacementCR,
} from '@/lib/osd-replacement'
import {
  inferenceOperation,
  installOperation,
  osdOperation,
  osdPhaseOperation,
  stepStates,
  updateOperation,
  type Operation,
} from './operations'

/** The invariants every adapter keeps, for one phase. */
function check(op: Operation, over: boolean, approval: boolean) {
  const states = stepStates(op)
  expect(op.steps[op.current]).toBeDefined()
  for (const s of op.steps) expect(en[s.label]).toBeDefined()
  const active = states.filter((s) => s === 'current' || s === 'waiting' || s === 'paused')
  expect(active).toHaveLength(over ? 0 : 1)
  if (!over) expect(states[op.current]).toBe(active[0])
  expect(states.includes('waiting')).toBe(approval)
}

const osd = (status: HearthOSDReplacementCR['status'], spec: HearthOSDReplacementCR['spec'] = {}) =>
  crToReplacement({ metadata: { name: 'r', namespace: 'n' }, spec, status })

describe('operations', () => {
  it('installs: every phase is one step, none waits for a person', () => {
    for (const phase of PHASE_ORDER) {
      check(installOperation({ phase, failedPhase: phase === 'Failed' ? 'Installing' : '' }), installOver(phase), false)
    }
    const failed = installOperation({ phase: 'Failed', failedPhase: 'Installing' })
    expect(failed.current).toBe(installOperation({ phase: 'Installing', failedPhase: '' }).current)
    expect(stepStates(failed)[failed.current]).toBe('failed')
  })

  it('OSD replacements: every phase is one step, only a person\'s steps wait', () => {
    const human = REPLACEMENT_STEPS.filter((s) => s.human).map((s) => s.phase)
    for (const phase of [...REPLACEMENT_STEPS.map((s) => s.phase), ...TERMINAL_PHASES, 'Paused']) {
      const r = osd({ phase, pausedPhase: 'Purging', approvalArmedGeneration: 1 })
      check(osdPhaseOperation(r), osdOver(phase), human.includes(phase))
    }
    const paused = osdPhaseOperation(osd({ phase: 'Paused', pausedPhase: 'Purging' }))
    expect(REPLACEMENT_STEPS[paused.current].phase).toBe('Purging')
    expect(stepStates(osdPhaseOperation(osd({ phase: 'Succeeded' }))).every((s) => s === 'done')).toBe(true)
    // A cancel being carried out no longer waits for anyone.
    expect(osdPhaseOperation(osd({ phase: 'AwaitingDisk' }, { cancel: true })).status).toBe('running')
  })

  it('OSD replacements: one that failed or was cancelled keeps the steps it passed', () => {
    for (const phase of ['Failed', 'Cancelled']) {
      for (const [i, step] of REPLACEMENT_STEPS.entries()) {
        const events = [...REPLACEMENT_STEPS.slice(0, i + 1).map((s) => s.phase), 'Paused', phase].map((p) => ({ phase: p }))
        const states = stepStates(osdPhaseOperation(osd({ phase, events })))
        expect(states.slice(0, i).every((s) => s === 'done')).toBe(true)
        expect(states[i]).toBe(phase === 'Failed' ? 'failed' : 'stopped')
        expect(states.slice(i + 1).every((s) => s === 'pending')).toBe(true)
        expect(REPLACEMENT_STEPS[osdPhaseOperation(osd({ phase, events })).current]).toBe(step)
      }
      // A sent purge is shown as reached even with no journal.
      const purged = osdPhaseOperation(osd({ phase, purgeRequestedAt: '2026-01-01T00:00:00Z' }))
      expect(REPLACEMENT_STEPS[purged.current].phase).toBe('Purging')
    }
  })

  it('OSD replacements: the six steps keep the status of the raw phase', () => {
    for (const { phase } of REPLACEMENT_STEPS) {
      const r = osd({ phase, approvalArmedGeneration: 1 })
      const six = osdOperation(r)
      expect(six.steps).toHaveLength(6)
      expect(six.status).toBe(osdPhaseOperation(r).status)
      expect(stepStates(six).filter((s) => s !== 'done' && s !== 'pending')).toHaveLength(1)
    }
  })

  it('updates: every phase is one step, a rollback does not show the apply as done', () => {
    const over = ['Succeeded', 'RolledBack', 'Refused', 'Failed']
    for (const phase of ['', 'Pending', 'Verifying', 'Applying', 'RollingBack', ...over]) {
      check(updateOperation({ phase }), over.includes(phase), false)
    }
    expect(stepStates(updateOperation({ phase: 'RolledBack' }))).toContain('failed')
  })

  it('inference changes: every phase is one step, adding has no model to stop', () => {
    const over = ['done', 'rolledBack', 'stopped', 'refused'] as const
    for (const adding of [false, true]) {
      for (const phase of ['running', 'rollingBack', ...over] as const) {
        for (const step of [0, 1, 2, 3] as const) {
          check(inferenceOperation({ phase, step }, 'm', adding), (over as readonly string[]).includes(phase), false)
        }
      }
    }
    const change = inferenceOperation({ phase: 'running', step: 1 }, 'm', false)
    const add = inferenceOperation({ phase: 'running', step: 1 }, 'm', true)
    expect(add.steps).toHaveLength(change.steps.length - 1)
    expect(add.steps[add.current].label).toBe(change.steps[change.current].label)
    const back = stepStates(inferenceOperation({ phase: 'rolledBack', step: 2 }, 'm', false))
    expect(back).toEqual(['done', 'done', 'failed', 'skipped', 'done'])
  })
})

describe('a replacement stopped after its purge finished', () => {
  it('shows the purge as done, not stopped', () => {
    const r = osd({ phase: 'Cancelled', purgeRequestedAt: 'x', purgedAt: 'y', events: [{ phase: 'Purging' }, { phase: 'Cancelled' }] })
    expect(stepStates(osdPhaseOperation(r))[3]).toBe('done')
  })
})
