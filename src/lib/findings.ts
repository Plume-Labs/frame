import {
  AlertsStatus,
  BackupStatus,
  CephStatus,
  ClusterNodeInfo,
  PostureStatus,
  ReleaseView,
  TaskRecord,
  UpdateRequestView,
} from './hearthrack-sdk'
import { ongoingAlerts, type RegistryAlert } from './alert-registry'
import type { Cache } from './caches'
import type { Database } from './databases'
import { activeFlags, type CephAction } from './ceph-action'
import { progressOf, readyOf, type InferenceInstanceCR } from './inference-manager'
import { isStalledInPhase, isTerminal as installEnded, type Install } from './installs'
import type { Machine } from './machines'
import { inferenceOperation, installOperation, osdOperation, updateOperation, type Operation } from './operations'
import type { OSDReplacement } from './osd-replacement'
import type { ScreenId, TabId } from './nav'
import { NETWORK_CHECKS, STORAGE_CHECKS } from './storage-health'
import { Tone, formatAge } from './thresholds'
import { activeRequest, availableRelease, currentVersion } from './updates'
import type { StatusDomain } from '@/components/StatusBadge'
import type { VolumeFillFinding } from './volume-load'
import type { Message, MessageKey } from '@/i18n'

/**
 * What the Overview screen calls a problem, and where it sends you about it.
 *
 * Kept apart from the rendering because this is the judgement, not the markup:
 * deciding a backup 49 hours old is stale while a 47-hour one is fine is the
 * kind of rule that must not change by accident, and it can only be pinned down
 * by a test if it is reachable without a DOM.
 */
export interface Finding {
  key: string
  tone: Tone
  /** Raw text (an alert's own name, a node list) or a Message for the UI to render. */
  label: string | Message
  detail: string | Message
  screen: ScreenId
  tab?: TabId
}

/** What the updater has to say: the signed releases, the requests (newest first), the running images. */
export interface UpdateReading {
  releases: ReleaseView[]
  requests: UpdateRequestView[]
  images: string[]
}

/** The last data a read holds, possibly outdated; none while loading, or once failed or refused. */
export function held<T>(s: { phase: string; data?: T }): T | undefined {
  return s.phase === 'ready' ? s.data : undefined
}

/** Only what the last refresh confirmed. */
export function fresh<T>(s: { phase: string; data?: T; staleError?: string }): T | undefined {
  return s.staleError ? undefined : held(s)
}

/** A failed action older than this is history (the Tasks screen keeps it). */
const TASK_RECENT_MS = 24 * 3600_000

/** Urgent first, then to look at, then information; source order within each. */
const URGENCY: Partial<Record<Tone, number>> = { destructive: 0, warning: 1 }
const urgency = (f: Finding) => URGENCY[f.tone] ?? 2

/** A backup this old means the schedule has probably stopped running. */
export const BACKUP_STALE_MS = 48 * 3600_000

/** Beyond this the list stops being a summary; the Alerts tab has the rest. */
const MAX_ALERTS = 5

export function collectFindings(
  input: {
    nodes?: ClusterNodeInfo[]
    alerts?: AlertsStatus | null
    /** `alerts` was kept from before a failed refresh: it says nothing of what came since. */
    alertsStale?: boolean
    /** The alert registry (HearthAlert): `ongoingAlerts` says which of its entries count. */
    registry?: RegistryAlert[]
    ceph?: CephStatus | null
    backups?: BackupStatus | null
    machines?: Pick<Machine, 'name' | 'storageConditions'>[]
    caches?: Pick<Cache, 'name' | 'namespace' | 'ready' | 'reason' | 'message'>[]
    databases?: Pick<Database, 'name' | 'namespace' | 'ready' | 'reason' | 'message'>[]
    /** Volumes at or past the fill thresholds (volume-load.ts), worst first. */
    volumes?: VolumeFillFinding[]
    installs?: Install[] | null
    replacements?: OSDReplacement[] | null
    models?: InferenceInstanceCR[] | null
    updates?: UpdateReading | null
    flags?: CephAction[] | null
    tasks?: TaskRecord[] | null
    posture?: PostureStatus | null
  },
  now: number = Date.now(),
): Finding[] {
  const findings: Finding[] = []

  const alerts = ongoingAlerts(input.alerts, input.registry, now, !!input.alerts && !input.alertsStale)
  const rows = [
    ...alerts.live.map((a) => ({
      key: `alert-${a.fingerprint}`,
      severity: a.severity,
      label: a.name,
      detail: a.summary || `${a.namespace} · ${a.severity}`,
    })),
    ...alerts.registryOnly.map((a) => ({
      key: `registry-${a.name || a.fingerprint}`,
      severity: a.severity,
      label: a.alertName,
      detail: { key: 'find.registryOnly', params: { where: a.namespace ? `${a.namespace} · ` : '', severity: a.severity } } as Message,
    })),
    // The few slots go to the critical ones first, whichever source they come from.
  ].sort((a, b) => Number(b.severity === 'critical') - Number(a.severity === 'critical'))
  for (const { severity, ...row } of rows.slice(0, MAX_ALERTS)) {
    findings.push({ ...row, tone: severity === 'critical' ? 'destructive' : 'warning', screen: 'alerts', tab: 'alerts' })
  }

  // Said, not dropped: the Alerts screen counts them all.
  const more = rows.slice(MAX_ALERTS)
  if (more.length > 0) {
    findings.push({
      key: 'alerts-more',
      tone: more.some((a) => a.severity === 'critical') ? 'destructive' : 'warning',
      label: { key: 'find.moreAlerts', params: { count: more.length } },
      detail: { key: 'find.moreAlertsDetail', params: { total: alerts.total } },
      screen: 'alerts',
      tab: 'alerts',
    })
  }

  // Information, not a problem: nothing says these are still going on, but they are not hidden either.
  if (alerts.unconfirmed.length > 0) {
    findings.push({
      key: 'alerts-unconfirmed',
      tone: 'primary',
      label: { key: 'find.unconfirmedAlerts', params: { count: alerts.unconfirmed.length } },
      detail: { key: 'find.unconfirmedAlertsDetail' },
      screen: 'alerts',
      tab: 'alerts',
    })
  }

  if (input.nodes) {
    const down = input.nodes.filter((n) => !n.ready)
    if (down.length > 0) {
      findings.push({
        key: 'nodes-not-ready',
        tone: 'destructive',
        label: { key: 'find.nodesNotReady', params: { count: down.length } },
        detail: down.map((n) => n.name).join(', '),
        screen: 'nodes',
        tab: 'nodes',
      })
    }
    // Cordoned but ready is deliberate (a drain, an upgrade), so it is a warning
    // and reported separately rather than lumped in with nodes that are down.
    const cordoned = input.nodes.filter((n) => n.unschedulable && n.ready)
    if (cordoned.length > 0) {
      findings.push({
        key: 'nodes-cordoned',
        tone: 'warning',
        label: { key: 'find.nodesCordoned', params: { count: cordoned.length } },
        detail: cordoned.map((n) => n.name).join(', '),
        screen: 'nodes',
        tab: 'nodes',
      })
    }
  }

  if (input.ceph && input.ceph.health !== 'HEALTH_OK') {
    findings.push({
      key: 'ceph-health',
      tone: input.ceph.health === 'HEALTH_WARN' ? 'warning' : 'destructive',
      label: { key: 'find.ceph', params: { status: input.ceph.health.replace('HEALTH_', '') } },
      // Ceph's own words. No OSD count: running pods are not OSDs that are up.
      detail: Object.values(input.ceph.details ?? {}).map((d) => d.message).filter(Boolean).join(' · '),
      screen: 'storage',
    })
  }

  for (const v of input.volumes ?? []) {
    findings.push({
      key: `volume-fill-${v.key}`,
      tone: v.severity === 'critical' ? 'destructive' : 'warning',
      label: { key: 'find.volumeFull', params: { pct: v.usePct.toFixed(1) } },
      detail: v.key,
      screen: 'volumes',
      tab: 'storage-load',
    })
  }

  const bk = input.backups
  if (bk) {
    if (!bk.storageReady) {
      findings.push({
        key: 'backup-storage',
        tone: 'destructive',
        label: { key: 'find.backupStorage' },
        detail: { key: 'find.backupStorageDetail' },
        screen: 'backups',
        tab: 'resilience',
      })
    } else if (!bk.lastSuccess) {
      // No successful backup at all is worse than an old one, and the "stale"
      // branch below would never fire for it.
      findings.push({
        key: 'backup-none',
        tone: 'warning',
        label: { key: 'find.backupNone' },
        detail: bk.schedule ? { key: 'find.backupNeverCompleted', params: { schedule: bk.schedule } } : { key: 'find.backupNoSchedule' },
        screen: 'backups',
        tab: 'resilience',
      })
    } else {
      const last = new Date(bk.lastSuccess).getTime()
      if (now - last > BACKUP_STALE_MS) {
        findings.push({
          key: 'backup-stale',
          tone: 'warning',
          label: { key: 'find.backupStale' },
          detail: { key: 'find.ago', params: { age: formatAge(last, now) } },
          screen: 'backups',
          tab: 'resilience',
        })
      }
    }
  }

  const critical = input.posture?.vulns.critical ?? 0
  if (critical > 0) {
    findings.push({
      key: 'vulns-critical',
      tone: 'destructive',
      label: { key: 'find.criticalVulns', params: { count: critical } },
      detail: input.posture?.topImages[0]?.image ?? '',
      screen: 'security',
      tab: 'security',
    })
  }

  for (const m of machineChecks(input.machines ?? [])) findings.push(m)
  for (const f of serviceFindings('find.kind.cache', 'caches', input.caches ?? [])) findings.push(f)
  for (const f of serviceFindings('find.kind.database', 'databases', input.databases ?? [])) findings.push(f)

  findings.push(
    ...installFindings(input.installs ?? [], new Date(now)),
    ...replacementFindings(input.replacements ?? []),
    ...modelFindings(input.models ?? [], now),
    ...(input.updates ? updateFindings(input.updates) : []),
  )

  for (const a of activeFlags(input.flags ?? [])) {
    findings.push({
      key: `flag-${a.name}`,
      tone: 'warning',
      label: { key: 'find.cephFlag', params: { flag: a.flag } },
      detail: { key: 'find.cephFlagDetail' },
      screen: 'maintenance',
      tab: 'storage-ceph-actions',
    })
  }

  const failed = (input.tasks ?? []).filter(
    (t) => t.phase === 'Failed' && now - Date.parse(t.finishedAt ?? t.startedAt ?? '') < TASK_RECENT_MS,
  )
  if (failed.length > 0) {
    findings.push({
      key: 'tasks-failed',
      tone: 'warning',
      label: { key: 'find.tasksFailed', params: { count: failed.length } },
      detail: `${failed[0].action} · ${failed[0].target}`,
      screen: 'tasks',
    })
  }

  return findings.sort((a, b) => urgency(a) - urgency(b))
}

/** The newest entry per subject: an older failure that was retried is over. */
function latestBy<T>(items: T[], subject: (i: T) => string | number, at: (i: T) => string): T[] {
  const out = new Map<string | number, T>()
  for (const i of items) {
    const seen = out.get(subject(i))
    if (!seen || at(i) > at(seen)) out.set(subject(i), i)
  }
  return [...out.values()]
}

// No phaseSince yet means the controller has not seen it: it is the newest.
const latestInstalls = (installs: Install[]) => latestBy(installs, (i) => i.machineRef, (i) => i.phaseSince ?? '\uffff')
const latestReplacements = (items: OSDReplacement[]) => latestBy(items, (r) => r.osdID, (r) => r.createdAt)

function installFindings(installs: Install[], now: Date): Finding[] {
  return latestInstalls(installs).flatMap((i): Finding[] => {
    const failed = i.phase === 'Failed'
    if (!failed && !isStalledInPhase(i.phase, i.phaseSince, now)) return []
    return [{
      key: `install-${i.namespace}-${i.name}`,
      tone: failed ? 'destructive' : 'warning',
      label: { key: failed ? 'find.installFailed' : 'find.installStalled', params: { host: i.hostname } },
      detail: i.message || { key: `inst.phase.${i.phase}` },
      screen: 'installs',
      tab: 'installs',
    }]
  })
}

function replacementFindings(items: OSDReplacement[]): Finding[] {
  return latestReplacements(items).flatMap((r): Finding[] => {
    const op = osdOperation(r)
    if (op.status !== 'waiting' && op.status !== 'paused' && op.status !== 'failed') return []
    return [{
      key: `osd-${r.namespace}-${r.name}`,
      tone: op.status === 'failed' ? 'destructive' : 'warning',
      label: { key: `find.osd.${op.status}`, params: { osd: r.osdID } },
      detail: op.status === 'waiting' ? { key: op.steps[op.current].label } : r.message,
      screen: 'disks',
      tab: 'storage-osd-replacement',
    }]
  })
}

/** Where a model server stands, or null when a person stopped it or took it back: that is not a fault. */
function modelProgress(i: InferenceInstanceCR) {
  if (['Stopped', 'Paused'].includes(readyOf(i)?.reason ?? '') && !i.status?.rollout?.failed) return null
  return progressOf(i, i.metadata.generation ?? 0)
}

/** A change still on trial by then is worth a look. */
const ROLLOUT_STALL_MS = 30 * 60_000

function modelFindings(models: InferenceInstanceCR[], now: number): Finding[] {
  return models.flatMap((i): Finding[] => {
    const p = modelProgress(i)
    const ready = readyOf(i)
    // Timed from the trial's own start: Ready.lastTransitionTime does not move when only the reason does.
    // shortcut: a restart with unchanged settings has no trial, so never warns; it stays under "In progress".
    const since = Date.parse(i.status?.rollout?.trying?.since ?? '')
    if (p?.phase === 'running' && ready?.reason === 'RolloutInProgress' && now - since > ROLLOUT_STALL_MS) {
      const ref = `${i.metadata.namespace}/${i.metadata.name}`
      return [{
        key: `model-${ref}`,
        tone: 'warning',
        label: { key: 'find.model.stalled', params: { ref } },
        detail: ready.message ?? '',
        screen: 'inference',
      }]
    }
    if (p?.phase !== 'stopped' && p?.phase !== 'refused' && p?.phase !== 'rolledBack') return []
    const approval = p.phase === 'refused' && readyOf(i)?.reason === 'TemplateDiffers'
    const ref = `${i.metadata.namespace}/${i.metadata.name}`
    return [{
      key: `model-${ref}`,
      tone: p.phase === 'stopped' ? 'destructive' : 'warning',
      label: { key: approval ? 'find.model.approval' : `find.model.${p.phase}`, params: { ref } },
      detail: p.message ?? '',
      screen: 'inference',
    }]
  })
}

function updateFindings({ releases, requests, images }: UpdateReading): Finding[] {
  const target = { screen: 'updates' } as const
  const last = requests[0]
  const out: Finding[] = []
  if (last && (last.phase === 'Failed' || last.phase === 'Refused' || (last.phase === 'RolledBack' && !last.rollback))) {
    out.push({
      key: `update-${last.name}`,
      tone: last.phase === 'Failed' ? 'destructive' : 'warning',
      label: { key: `find.update.${last.phase}`, params: { version: last.targetVersion } },
      detail: last.message,
      ...target,
    })
  }
  // With no known running version every release would look new.
  const current = currentVersion(requests, releases, images)
  // shortcut: the stable channel only; the channel picked on the Updates screen is not stored anywhere.
  const next = current && !activeRequest(requests) ? availableRelease(releases, current, 'stable') : null
  if (next) {
    out.push({
      key: 'update-available',
      tone: 'primary',
      label: { key: 'find.update.available', params: { version: next.version } },
      detail: { key: 'find.update.running', params: { version: current } },
      ...target,
    })
  }
  return out
}

/** An operation not over yet: the Overview and the operations tray list the same ones. */
export interface Ongoing {
  key: string
  title: Message
  operation: Operation
  /** The raw phase, for StatusBadge; absent where the domain has no badge. */
  badge?: { domain: StatusDomain; phase: string }
  screen: ScreenId
  tab?: TabId
}

const ACTIVE = ['running', 'waiting', 'paused']

/** Running, waiting for a person or stalled: the last two are findings as well. */
export function collectOperations(input: {
  installs?: Install[] | null
  replacements?: OSDReplacement[] | null
  models?: InferenceInstanceCR[] | null
  updates?: Pick<UpdateReading, 'requests'> | null
}): Ongoing[] {
  const out: Ongoing[] = []
  for (const i of latestInstalls(input.installs ?? [])) {
    if (installEnded(i.phase)) continue
    out.push({
      key: `install-${i.namespace}-${i.name}`,
      title: { key: 'ov.op.install', params: { host: i.hostname } },
      operation: installOperation(i),
      badge: { domain: 'install', phase: i.phase },
      screen: 'installs',
      tab: 'installs',
    })
  }
  for (const r of latestReplacements(input.replacements ?? [])) {
    const operation = osdOperation(r)
    if (!ACTIVE.includes(operation.status)) continue
    out.push({
      key: `osd-${r.namespace}-${r.name}`,
      title: { key: 'ov.op.osd', params: { osd: r.osdID } },
      operation,
      badge: { domain: 'osdReplacement', phase: r.phase },
      screen: 'disks',
      tab: 'storage-osd-replacement',
    })
  }
  for (const i of input.models ?? []) {
    const p = modelProgress(i)
    if (p?.phase !== 'running' && p?.phase !== 'rollingBack') continue
    const { namespace, name } = i.metadata
    out.push({
      key: `model-${namespace}/${name}`,
      title: { key: 'ov.op.model', params: { ref: `${namespace}/${name}` } },
      operation: inferenceOperation(p, name, !i.status?.rollout?.lastGood),
      screen: 'inference',
    })
  }
  const update = input.updates && activeRequest(input.updates.requests)
  if (update) {
    out.push({
      key: `update-${update.name}`,
      title: update.rollback ? { key: 'shell.op.rollback' } : { key: 'ov.op.update', params: { version: update.targetVersion } },
      operation: updateOperation(update),
      badge: { domain: 'update', phase: update.phase || 'Pending' },
      screen: 'updates',
    })
  }
  return out
}

/**
 * Checks that mean data is at risk now. The others (capacity, wear, speed,
 * load, rising errors) say it will be if nothing changes, so they warn.
 */
const DESTRUCTIVE_CHECKS = new Set(['StorageDegraded', 'ScrubErrors', 'NetworkDegraded'])

/**
 * One finding per failing check, naming every machine it fails on — the same
 * shape as "2 nodes not ready", so a switch dying does not bury the list under
 * one row per host. Only `True` counts: `Unknown` and a check not yet written
 * are shown on the Health and Links tabs, and are not a problem to act on.
 */
function machineChecks(machines: Pick<Machine, 'name' | 'storageConditions'>[]): Finding[] {
  const out: Finding[] = []
  const groups: { checks: typeof STORAGE_CHECKS; screen: ScreenId; tab: TabId }[] = [
    { checks: STORAGE_CHECKS, screen: 'storage', tab: 'storage-health' },
    { checks: NETWORK_CHECKS, screen: 'network', tab: 'network-links' },
  ]
  for (const { checks, screen, tab } of groups) {
    for (const { type, label } of checks) {
      const hit = machines.filter((m) => m.storageConditions.some((c) => c.type === type && c.status === 'True'))
      if (hit.length === 0) continue
      const first = hit[0].storageConditions.find((c) => c.type === type)
      out.push({
        key: `check-${type}`,
        tone: DESTRUCTIVE_CHECKS.has(type) ? 'destructive' : 'warning',
        label: { key: 'find.checkMachines', params: { check: { key: label }, count: hit.length } },
        detail: hit.length === 1 && first?.message ? `${hit[0].name} · ${first.message}` : hit.map((m) => m.name).join(', '),
        screen,
        tab,
      })
    }
  }
  return out
}

/**
 * A HearthService that is not Ready. `InstanceLost` is the queue whose volume
 * was replaced — jobs written before it are gone — so it is the one that is
 * destructive; anything else not Ready (still provisioning, a bad parameter)
 * is a warning.
 */
function serviceFindings(
  kind: MessageKey,
  screen: 'caches' | 'databases',
  services: Pick<Cache, 'name' | 'namespace' | 'ready' | 'reason' | 'message'>[],
): Finding[] {
  return services
    .filter((s) => !s.ready)
    .map((s): Finding => ({
      key: `${screen}-${s.namespace}-${s.name}`,
      tone: s.reason === 'InstanceLost' ? 'destructive' : 'warning',
      label: { key: 'find.serviceNotReady', params: { kind: { key: kind }, ref: `${s.namespace}/${s.name}` } },
      detail: s.message ? `${s.reason} · ${s.message}` : s.reason,
      screen,
    }))
}

/**
 * Which data sources the Overview cannot vouch for. A source that is loading
 * or failed contributes no findings and a stale one outdated findings, so "no findings" only
 * means "all clear" when loading, failed and stale are all empty. `unavailable`
 * is a source that answered "nothing to read" (no Alertmanager, no Velero, a
 * metrics query that returned nothing): it cannot block the green check on
 * clusters that legitimately lack it, but the check must not claim it was
 * watched.
 */
export function unreadSources(
  sources: Record<string, { phase: string; data?: unknown; staleError?: string }>,
): { loading: string[]; failed: string[]; stale: string[]; unavailable: string[] } {
  const out = { loading: [] as string[], failed: [] as string[], stale: [] as string[], unavailable: [] as string[] }
  for (const [name, s] of Object.entries(sources)) {
    if (s.phase === 'loading') out.loading.push(name)
    else if (s.phase === 'error') out.failed.push(name)
    else if (s.phase === 'ready' && s.staleError) out.stale.push(name)
    else if (s.phase === 'ready' && s.data == null) out.unavailable.push(name)
  }
  return out
}
