import { useId } from 'react'
import { CheckCircle, CircleDashed, Warning, WarningOctagon } from '@phosphor-icons/react'
import { useLiveResource } from '@/hooks/useLiveResource'
import { useNavigation } from '@/hooks/useNavigation'
import { useI18n } from '@/i18n/context'
import { collectFindings, unreadSources } from '@/lib/findings'
import { coreListPath, createFrameClient } from '@/lib/frame-sdk'
import { pillStatus, type PillStatus } from '@/lib/shell-status'
import { volumeFillFindings } from '@/lib/volume-load'
import { cn } from '@/lib/utils'

const frame = createFrameClient()

// This runs on every screen: one slow poll per source, and no watch but nodes
// (each watch holds a connection, and pod events would re-read without end).
const POLL_MS = 60_000

const LOOK: Record<PillStatus, [typeof CheckCircle, string]> = {
  ok: [CheckCircle, 'border-accent/40 text-accent'],
  partial: [CircleDashed, 'border-border text-muted-foreground'],
  unknown: [CircleDashed, 'border-border text-muted-foreground'],
  warning: [Warning, 'border-warning/40 text-warning'],
  destructive: [WarningOctagon, 'border-destructive/40 text-destructive'],
}

/** "Is anything wrong?", judged as the Overview judges it; opens the Overview. */
export function StatusPill() {
  const { t, tn } = useI18n()
  const { navigate } = useNavigation()
  const detailId = useId()
  const sources = {
    nodes: useLiveResource(() => frame.cluster.nodes(), [], [coreListPath('nodes')], POLL_MS, true).state,
    alerts: useLiveResource(() => frame.cluster.alerts(), [], [], POLL_MS, true).state,
    registry: useLiveResource(() => frame.cluster.alertRegistry(), [], [], POLL_MS, true).state,
    ceph: useLiveResource(() => frame.cluster.ceph(), [], [], POLL_MS, true).state,
    backups: useLiveResource(() => frame.cluster.backups(), [], [], POLL_MS, true).state,
    machines: useLiveResource(() => frame.machines.list(), [], [], POLL_MS, true).state,
    caches: useLiveResource(() => frame.caches.list(), [], [], POLL_MS, true).state,
    databases: useLiveResource(() => frame.databases.list(), [], [], POLL_MS, true).state,
    volumes: useLiveResource(() => frame.cluster.volumeFill(), [], [], POLL_MS, true).state,
  }
  const data = <T,>(s: { phase: string; data?: T }) => (s.phase === 'ready' ? s.data : undefined)
  const volumes = data(sources.volumes)
  const findings = collectFindings({
    nodes: data(sources.nodes),
    alerts: data(sources.alerts),
    registry: data(sources.registry),
    ceph: data(sources.ceph),
    backups: data(sources.backups),
    machines: data(sources.machines),
    caches: data(sources.caches),
    databases: data(sources.databases),
    volumes: volumes ? volumeFillFindings(volumes) : undefined,
  })
  const unread = unreadSources(sources)
  const status = pillStatus(findings, unread)

  const names = (ids: string[]) => ids.map((id) => t(`ov.src.${id as keyof typeof sources}`)).join(', ')
  const detail = (['loading', 'failed', 'stale'] as const)
    .filter((k) => unread[k].length > 0)
    .map((k) => t(`ov.unread.${k}`, { list: names(unread[k]) }))
  if (unread.unavailable.length > 0) detail.push(t('ov.notMonitored', { list: names(unread.unavailable) }))

  const [Icon, tone] = LOOK[status]
  const label =
    status === 'warning' || status === 'destructive' ? tn('shell.pill.issues', findings.length) : t(`shell.pill.${status}`)

  return (
    <>
      <button
        type="button"
        onClick={() => navigate('overview')}
        title={detail.join(' · ') || undefined}
        aria-describedby={detail.length > 0 ? detailId : undefined}
        className={cn('flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-xs font-mono', tone)}
      >
        <Icon size={14} weight="fill" aria-hidden="true" className="shrink-0" />
        <span className="sr-only sm:not-sr-only">{label}</span>
      </button>
      {/* Outside the button, so it describes it without joining its name. */}
      {detail.length > 0 && (
        <span id={detailId} className="sr-only">
          {detail.join(' · ')}
        </span>
      )}
    </>
  )
}
