import {
  CheckCircle,
  CircleNotch,
  Clock,
  HandPalm,
  MinusCircle,
  PauseCircle,
  Question,
  ArrowUUpLeft,
  XCircle,
  type Icon,
} from '@phosphor-icons/react'
import { Badge } from '@/components/ui/badge'
import { useI18n } from '@/i18n/context'
import type { MessageKey } from '@/i18n'
import type { InstallPhase } from '@/lib/installs'
import { TONE_TEXT, type Tone } from '@/lib/thresholds'
import type { TaskRecord } from '@/lib/hearthrack-sdk'

/** The phases of each domain, as its CRD (or the core Pod) enumerates them. */
interface Phases {
  // InProgress is the screen's own: a gesture sent and still Pending.
  cephAction: 'Pending' | 'InProgress' | 'Active' | 'Done' | 'Refused' | 'Failed'
  osdReplacement:
    | 'Checking'
    | 'Draining'
    | 'AwaitingPurgeApproval'
    | 'Purging'
    | 'AwaitingDisk'
    | 'AwaitingWipeApproval'
    | 'Wiping'
    | 'Declaring'
    | 'AwaitingOSD'
    | 'Backfilling'
    | 'Succeeded'
    | 'Paused'
    | 'Cancelled'
    | 'Failed'
  install: InstallPhase
  update: 'Pending' | 'Verifying' | 'Applying' | 'Succeeded' | 'RollingBack' | 'RolledBack' | 'Refused' | 'Failed'
  pod: 'Pending' | 'Running' | 'Succeeded' | 'Failed' | 'Unknown'
  task: TaskRecord['phase']
}

export type StatusDomain = keyof Phases

type Status = readonly [label: MessageKey, tone: Tone, icon: Icon]

const waiting = (label: MessageKey): Status => [label, 'muted', Clock]
const running = (label: MessageKey): Status => [label, 'primary', CircleNotch]
const good = (label: MessageKey): Status => [label, 'accent', CheckCircle]
const bad = (label: MessageKey): Status => [label, 'destructive', XCircle]
const yourTurn: Status = ['osr.phase.waiting', 'warning', HandPalm]

const STATUS: { [D in StatusDomain]: Record<Phases[D], Status> } = {
  cephAction: {
    Pending: waiting('cax.phase.pending'),
    InProgress: running('cax.phase.inProgress'),
    Active: running('cax.phase.active'),
    Done: good('cax.phase.done'),
    Refused: bad('cax.phase.refused'),
    Failed: bad('cax.phase.failed'),
  },
  osdReplacement: {
    Checking: running('osr.step.checking'),
    Draining: running('osr.step.draining'),
    AwaitingPurgeApproval: yourTurn,
    Purging: running('osr.step.purging'),
    AwaitingDisk: yourTurn,
    AwaitingWipeApproval: yourTurn,
    Wiping: running('osr.step.wiping'),
    Declaring: running('osr.step.declaring'),
    AwaitingOSD: running('osr.step.awaitingOsd'),
    Backfilling: running('osr.step.backfilling'),
    Succeeded: good('osr.phase.succeeded'),
    Paused: ['osr.phase.paused', 'destructive', PauseCircle],
    Cancelled: ['osr.phase.cancelled', 'muted', MinusCircle],
    Failed: bad('cax.phase.failed'),
  },
  install: {
    Pending: waiting('inst.phase.Pending'),
    Preparing: running('inst.phase.Preparing'),
    MediaAttached: running('inst.phase.MediaAttached'),
    Installing: running('inst.phase.Installing'),
    Installed: running('inst.phase.Installed'),
    Joining: running('inst.phase.Joining'),
    Ready: good('inst.phase.Ready'),
    Failed: bad('inst.phase.Failed'),
  },
  update: {
    Pending: waiting('status.update.pending'),
    Verifying: running('status.update.verifying'),
    Applying: running('status.update.applying'),
    Succeeded: good('status.update.succeeded'),
    RollingBack: ['status.update.rollingBack', 'warning', ArrowUUpLeft],
    RolledBack: ['status.update.rolledBack', 'warning', ArrowUUpLeft],
    Refused: bad('status.update.refused'),
    Failed: bad('status.update.failed'),
  },
  pod: {
    Pending: running('status.pod.pending'),
    Running: good('status.pod.running'),
    Succeeded: ['status.pod.succeeded', 'muted', CheckCircle],
    Failed: bad('status.pod.failed'),
    Unknown: ['status.pod.unknown', 'destructive', Question],
  },
  task: {
    Running: running('tasks.phase.Running'),
    Succeeded: good('tasks.phase.Succeeded'),
    Failed: bad('tasks.phase.Failed'),
  },
}

function statusOf(domain: StatusDomain, phase: string): Status | undefined {
  const map: Record<string, Status> = STATUS[domain]
  return Object.prototype.hasOwnProperty.call(map, phase) ? map[phase] : undefined
}

/** A phase in words, for sentences. A value this build does not know is shown as is. */
// eslint-disable-next-line react-refresh/only-export-components
export function usePhaseText() {
  const { t } = useI18n()
  return (domain: StatusDomain, phase: string) => {
    const status = statusOf(domain, phase)
    return status ? t(status[0]) : phase
  }
}

/** Label, tone and icon of a phase. `iconOnly` keeps the label for screen readers and hover. */
export function StatusBadge({ domain, phase, iconOnly }: { domain: StatusDomain; phase: string; iconOnly?: boolean }) {
  const text = usePhaseText()(domain, phase)
  const [, tone, StatusIcon] = statusOf(domain, phase) ?? [undefined, 'muted' as const, Question]
  if (iconOnly) {
    return (
      <span role="img" aria-label={text} title={text} className={`shrink-0 ${TONE_TEXT[tone]}`}>
        <StatusIcon size={12} weight="bold" />
      </span>
    )
  }
  return (
    <Badge variant="outline" className={`border-current ${TONE_TEXT[tone]}`}>
      <StatusIcon aria-hidden />
      {text}
    </Badge>
  )
}
