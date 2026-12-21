import { describe, expect, it } from 'vitest'

import { en } from '@/i18n/en'
import { PHASE_ORDER, isTerminal as installOver } from '@/lib/installs'
import {
  crToReplacement,
  isTerminal as osdOver,
  REPLACEMENT_STEPS,
  TERMINAL_PHASES,
  type FrameOSDReplacementCR,
} from '@/lib/osd-replacement'
import {
  inferenceOperation,
  installOperation,
  osdOperation,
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

const osd = (status: FrameOSDReplacementCR['status'], spec: FrameOSDReplacementCR['spec'] = {}) =>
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

  it('OSD replacements: every phase is one step, only the approvals wait', () => {
    const approvals = ['AwaitingPurgeApproval', 'AwaitingWipeApproval']
    for (const phase of [...REPLACEMENT_STEPS.map((s) => s.phase), ...TERMINAL_PHASES, 'Paused']) {
      const r = osd({ phase, pausedPhase: 'Purging', approvalArmedGeneration: 1 })
      check(osdOperation(r), osdOver(phase), approvals.includes(phase))
    }
    const paused = osdOperation(osd({ phase: 'Paused', pausedPhase: 'Purging' }))
    expect(REPLACEMENT_STEPS[paused.current].phase).toBe('Purging')
    expect(stepStates(osdOperation(osd({ phase: 'Succeeded' }))).every((s) => s === 'done')).toBe(true)
    // Not waiting on a person while no approval can be given.
    for (const r of [
      osd({ phase: 'AwaitingPurgeApproval' }),
      osd({ phase: 'AwaitingPurgeApproval', approvalArmedGeneration: 1 }, { cancel: true }),
    ]) {
      expect(osdOperation(r).status).toBe('running')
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
    expect(back).toEqual(['done', 'done', 'failed', 'pending', 'done'])
  })
})
