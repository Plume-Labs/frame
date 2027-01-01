/**
 * HearthOSDReplacement, projected for the "Replace an OSD" screen.
 *
 * The controller (internal/controller/hearthrack/hearthosdreplacement_controller.go)
 * does every step and every check; this file only says, for the screen,
 * which step a replacement is at and what — if anything — a person has to
 * do. Two steps wait for a person: approval no. 1 (the old disk's serial,
 * retyped, purges the OSD) and approval no. 2 (the new disk's serial, read on
 * its label and retyped, wipes it). Neither can be undone.
 */

import type { Message, MessageKey } from '@/i18n'

/** A disk as the replacement identified it (status.oldDisk / newDisk). */
export interface ReplacementDisk {
  byIdPath: string
  serial: string
  wwn: string
  path: string
  sizeGB: number
  model: string
  logicalSectorBytes: number
  smartPassed: boolean | null
}

export interface ReplacementEvent {
  at: string
  phase: string
  message: string
}

export interface OSDReplacement {
  name: string
  /** The version the screen shows: an approval is sent conditional on it. */
  resourceVersion: string
  namespace: string
  createdAt: string
  osdID: number
  serial: string
  purgeApprovalSerial: string
  wipeApprovalSerial: string
  cancel: boolean
  resume: number
  phase: string
  pausedPhase: string
  observedResume: number
  message: string
  phaseSince: string | null
  host: string
  machineRef: string
  oldDisk: ReplacementDisk | null
  newDisk: ReplacementDisk | null
  pgs: string
  purgeRequested: boolean
  purged: boolean
  /** The step waiting for an approval has cleared any earlier one: an approval typed now counts. */
  approvalArmed: boolean
  events: ReplacementEvent[]
}

/** The CR as the apiserver returns it. */
export interface HearthOSDReplacementCR {
  metadata: { name: string; namespace: string; creationTimestamp?: string; resourceVersion?: string }
  spec?: {
    osdID?: number
    serial?: string
    purgeApproval?: { serial?: string }
    wipeApproval?: { serial?: string }
    cancel?: boolean
    resume?: number
  }
  status?: {
    phase?: string
    pausedPhase?: string
    observedResume?: number
    message?: string
    phaseSince?: string
    host?: string
    machineRef?: string
    oldDisk?: RawDisk
    newDisk?: RawDisk
    pgs?: string
    purgeRequestedAt?: string
    purgedAt?: string
    approvalArmedGeneration?: number
    events?: { at?: string; phase?: string; message?: string }[]
  }
}

interface RawDisk {
  byIdPath?: string
  serial?: string
  wwn?: string
  path?: string
  sizeGB?: number
  model?: string
  logicalSectorBytes?: number
  smart?: { passed?: boolean }
}

function toDisk(d: RawDisk | undefined): ReplacementDisk | null {
  if (!d) return null
  return {
    byIdPath: d.byIdPath ?? '',
    serial: d.serial ?? '',
    wwn: d.wwn ?? '',
    path: d.path ?? '',
    sizeGB: d.sizeGB ?? 0,
    model: d.model ?? '',
    logicalSectorBytes: d.logicalSectorBytes ?? 0,
    smartPassed: typeof d.smart?.passed === 'boolean' ? d.smart.passed : null,
  }
}

export function crToReplacement(cr: HearthOSDReplacementCR): OSDReplacement {
  const s = cr.status ?? {}
  return {
    name: cr.metadata.name,
    resourceVersion: cr.metadata.resourceVersion ?? '',
    namespace: cr.metadata.namespace,
    createdAt: cr.metadata.creationTimestamp ?? '',
    osdID: cr.spec?.osdID ?? -1,
    serial: cr.spec?.serial ?? '',
    purgeApprovalSerial: cr.spec?.purgeApproval?.serial ?? '',
    wipeApprovalSerial: cr.spec?.wipeApproval?.serial ?? '',
    cancel: cr.spec?.cancel === true,
    resume: cr.spec?.resume ?? 0,
    phase: s.phase || 'Checking',
    pausedPhase: s.pausedPhase ?? '',
    observedResume: s.observedResume ?? 0,
    message: s.message ?? '',
    phaseSince: s.phaseSince ?? null,
    host: s.host ?? '',
    machineRef: s.machineRef ?? '',
    oldDisk: toDisk(s.oldDisk),
    newDisk: toDisk(s.newDisk),
    pgs: s.pgs ?? '',
    purgeRequested: !!s.purgeRequestedAt,
    purged: !!s.purgedAt,
    approvalArmed: (s.approvalArmedGeneration ?? 0) > 0,
    events: (s.events ?? []).map((e) => ({ at: e.at ?? '', phase: e.phase ?? '', message: e.message ?? '' })),
  }
}

/** The steps, in order, as the screen names them. */
export const REPLACEMENT_STEPS: { phase: string; label: MessageKey; human?: boolean }[] = [
  { phase: 'Checking', label: 'osr.step.checking' },
  { phase: 'Draining', label: 'osr.step.draining' },
  { phase: 'AwaitingPurgeApproval', label: 'osr.step.approval1', human: true },
  { phase: 'Purging', label: 'osr.step.purging' },
  { phase: 'AwaitingDisk', label: 'osr.step.swap', human: true },
  { phase: 'AwaitingWipeApproval', label: 'osr.step.approval2', human: true },
  { phase: 'Wiping', label: 'osr.step.wiping' },
  { phase: 'Declaring', label: 'osr.step.declaring' },
  { phase: 'AwaitingOSD', label: 'osr.step.awaitingOsd' },
  { phase: 'Backfilling', label: 'osr.step.backfilling' },
]

export const TERMINAL_PHASES = ['Succeeded', 'Cancelled', 'Failed']

export function isTerminal(phase: string): boolean {
  return TERMINAL_PHASES.includes(phase)
}

const stepOf = (phase: string) => REPLACEMENT_STEPS.findIndex((s) => s.phase === phase)

/** The step the replacement is at (a paused one: the step it paused in; a failed or cancelled one: the last it reached). */
export function currentStepIndex(r: OSDReplacement): number {
  if (r.phase === 'Succeeded') return REPLACEMENT_STEPS.length
  if (r.phase === 'Failed' || r.phase === 'Cancelled') {
    const last = r.events.map((e) => stepOf(e.phase)).filter((i) => i >= 0).pop() ?? 0
    // A sent purge cannot be taken back, whatever the journal still holds.
    // A finished one is done even if the replacement stopped while still in Purging.
    if (r.purged) return Math.max(last, stepOf('Purging') + 1)
    return Math.max(last, r.purgeRequested ? stepOf('Purging') : 0)
  }
  return Math.max(0, stepOf(r.phase === 'Paused' ? r.pausedPhase : r.phase))
}

/**
 * What the person can do now. A cancel before the purge marks the OSD in
 * again; after it, nothing is undone (the screen says so).
 */
export interface ReplacementActions {
  approvePurge: boolean
  approveWipe: boolean
  resume: boolean
  cancel: boolean
  cancelUndoes: boolean
}

export function availableActions(r: OSDReplacement): ReplacementActions {
  const live = !isTerminal(r.phase) && !r.cancel
  return {
    approvePurge: live && r.approvalArmed && r.phase === 'AwaitingPurgeApproval',
    approveWipe: live && r.approvalArmed && r.phase === 'AwaitingWipeApproval',
    resume: live && r.phase === 'Paused' && r.resume <= r.observedResume,
    cancel: live,
    cancelUndoes: !r.purgeRequested,
  }
}

/**
 * A by-id path as shown before approval no. 2. An NVMe path of the
 * nvme-nvme.<vendor>-<hex serial>-<hex model>-<ns> form carries the serial
 * (in hex), so only its prefix is shown; wwn- and nvme-eui. paths are shown
 * whole. Same rule as the controller's shownPath.
 */
export function shownPath(p: string): string {
  const nvme = '/dev/disk/by-id/nvme-nvme.'
  if (!p.startsWith(nvme)) return p
  const rest = p.slice(nvme.length)
  const i = rest.indexOf('-')
  return nvme + (i >= 0 ? rest.slice(0, i) : rest) + '-…'
}

/** A serial as typed: spaces around it are not part of it, nothing else is changed. */
export function normalizeSerial(s: string): string {
  return s.trim()
}

/** The new object for "replace osd.N whose disk has serial S". */
export function newReplacementBody(namespace: string, osdID: number, serial: string, now: Date) {
  const stamp = now.toISOString().replace(/[-:]/g, '').replace(/\..*$/, '').replace('T', '-').toLowerCase()
  return {
    apiVersion: 'hearthrack.com/v1beta1',
    kind: 'HearthOSDReplacement',
    metadata: { name: `osd-${osdID}-${stamp}`, namespace },
    spec: { osdID, serial: normalizeSerial(serial) },
  }
}

/** Why the form cannot be sent, or null. */
export function newReplacementError(osd: string, serial: string): Message | null {
  if (!/^\d{1,5}$/.test(osd.trim()) || Number(osd) > 65535) return { key: 'cax.err.osdNumber' }
  const s = normalizeSerial(serial)
  if (!s) return { key: 'osr.err.serialMissing' }
  if (s.length > 128) return { key: 'osr.err.serialLong' }
  return null
}
