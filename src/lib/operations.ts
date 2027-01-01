/**
 * One view of a long operation, for OperationStepper: its steps, the one it is
 * at, and whether it is moving, waiting for a person or over. Each adapter reads
 * phases the API already gives; nothing here estimates a quantity or a duration.
 */
import type { MessageKey } from '@/i18n'
import type { UpdateRequestView } from '@/lib/hearthrack-sdk'
import type { Progress } from '@/lib/inference-manager'
import { PHASE_ORDER, type Install, type InstallPhase } from '@/lib/installs'
import { currentStepIndex, REPLACEMENT_STEPS, type OSDReplacement } from '@/lib/osd-replacement'

export type OperationStatus = 'running' | 'waiting' | 'paused' | 'done' | 'failed' | 'stopped'

export interface OperationStep {
  label: MessageKey
  vars?: Record<string, string>
  /** A step a person has to do. */
  human?: boolean
  /** A step an undone change left behind, whatever the operation does next. */
  outcome?: 'failed' | 'skipped'
}

export interface Operation {
  steps: OperationStep[]
  /** The step the operation is at, or ended on. */
  current: number
  status: OperationStatus
}

export type StepState = 'done' | 'current' | 'waiting' | 'paused' | 'failed' | 'stopped' | 'skipped' | 'pending'

export function stepStates({ steps, current, status }: Operation): StepState[] {
  return steps.map((s, i) => {
    if (s.outcome) return s.outcome
    if (i < current) return 'done'
    if (i > current) return 'pending'
    return status === 'running' ? 'current' : status
  })
}

// ── Installs ─────────────────────────────────────────────────────────────────

/** `Failed` is not a step: it marks the one it happened in. */
const INSTALL_STEPS = PHASE_ORDER.filter((p): p is Exclude<InstallPhase, 'Failed'> => p !== 'Failed')

export function installOperation({ phase, failedPhase }: Pick<Install, 'phase' | 'failedPhase'>): Operation {
  const at = phase === 'Failed' ? failedPhase : phase
  return {
    steps: INSTALL_STEPS.map((p) => ({ label: `inst.phase.${p}` })),
    current: Math.max(0, INSTALL_STEPS.findIndex((p) => p === at)),
    status: phase === 'Failed' ? 'failed' : phase === 'Ready' ? 'done' : 'running',
  }
}

// ── OSD replacements ─────────────────────────────────────────────────────────

const OSD_STATUS: Record<string, OperationStatus> = {
  Succeeded: 'done',
  Failed: 'failed',
  Cancelled: 'stopped',
  Paused: 'paused',
}

/** The raw phases, as the six steps a person follows. */
const OSD_GROUPS: { label: MessageKey; phases: string[]; human?: boolean }[] = [
  { label: 'osr.group.checks', phases: ['Checking'] },
  { label: 'osr.group.drain', phases: ['Draining'] },
  { label: 'osr.group.purge', phases: ['AwaitingPurgeApproval', 'Purging'], human: true },
  { label: 'osr.group.swap', phases: ['AwaitingDisk'], human: true },
  { label: 'osr.group.wipe', phases: ['AwaitingWipeApproval', 'Wiping'], human: true },
  { label: 'osr.group.back', phases: ['Declaring', 'AwaitingOSD', 'Backfilling'] },
]

export function osdOperation(r: OSDReplacement): Operation {
  const raw = osdPhaseOperation(r)
  const { phase } = REPLACEMENT_STEPS[raw.current]
  return {
    steps: OSD_GROUPS.map(({ label, human }) => ({ label, human })),
    current: OSD_GROUPS.findIndex((g) => g.phases.includes(phase)),
    status: raw.status,
  }
}

/** One step per raw phase: the technical details. */
export function osdPhaseOperation(r: OSDReplacement): Operation {
  const current = Math.min(currentStepIndex(r), REPLACEMENT_STEPS.length - 1)
  // A person's step waits, as the badge says, unless a cancel is being carried out.
  const waiting = REPLACEMENT_STEPS[current].human && !r.cancel
  return {
    steps: REPLACEMENT_STEPS.map(({ label, human }) => ({ label, human })),
    // Succeeded points one past the end: it ended on the last step.
    current,
    status: OSD_STATUS[r.phase] ?? (waiting ? 'waiting' : 'running'),
  }
}

// ── Updates ──────────────────────────────────────────────────────────────────

/** A refusal comes from the checks, before anything is touched; a failure from applying. */
const UPDATE_PHASES: Record<string, { current: number; status: OperationStatus }> = {
  Pending: { current: 0, status: 'running' },
  Verifying: { current: 1, status: 'running' },
  Refused: { current: 1, status: 'failed' },
  Applying: { current: 2, status: 'running' },
  Succeeded: { current: 2, status: 'done' },
  Failed: { current: 2, status: 'failed' },
  RollingBack: { current: 3, status: 'running' },
  RolledBack: { current: 3, status: 'done' },
}

export function updateOperation({ phase }: Pick<UpdateRequestView, 'phase'>): Operation {
  // '' until the updater has picked the request up.
  const at = UPDATE_PHASES[phase] ?? UPDATE_PHASES.Pending
  const undone = at.current === 3
  const steps: OperationStep[] = [
    { label: 'op.update.pending' },
    { label: 'op.update.verifying' },
    { label: 'op.update.applying', outcome: undone ? 'failed' : undefined },
  ]
  if (undone) steps.push({ label: 'op.update.back' })
  return { steps, ...at }
}

// ── Inference changes ────────────────────────────────────────────────────────

/** `adding` a model has no running one to stop. */
export function inferenceOperation(
  { phase, step }: Pick<Progress, 'phase' | 'step'>,
  name: string,
  adding: boolean,
): Operation {
  const undone = phase === 'rollingBack' || phase === 'rolledBack'
  const broken = undone || phase === 'stopped'
  const all = ([0, 1, 2, 3] as const).filter((n) => n > 0 || !adding)
  const steps: OperationStep[] = all.map((n) => ({
    label: `mgr.prog.${n}`,
    vars: { name },
    outcome: broken && n === 2 ? 'failed' : broken && n === 3 ? 'skipped' : undefined,
  }))
  if (undone) steps.push({ label: 'mgr.prog.back' })
  const current =
    undone || phase === 'done'
      ? steps.length - 1
      : Math.max(0, all.indexOf(phase === 'stopped' ? 2 : step))
  const status =
    phase === 'done' || phase === 'rolledBack' ? 'done' : phase === 'stopped' || phase === 'refused' ? 'failed' : 'running'
  return { steps, current, status }
}
