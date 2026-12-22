import { useId } from 'react'
import { CheckCircle, CircleDashed, Warning, WarningOctagon } from '@phosphor-icons/react'
import { findingsInput, type useFindingSources } from '@/hooks/useFindingSources'
import { useNavigation } from '@/hooks/useNavigation'
import { useNow } from '@/hooks/useNow'
import { useI18n } from '@/i18n/context'
import { collectFindings, held, unreadSources } from '@/lib/findings'
import { pillStatus, type PillStatus } from '@/lib/shell-status'
import { cn } from '@/lib/utils'

const LOOK: Record<PillStatus, [typeof CheckCircle, string]> = {
  ok: [CheckCircle, 'border-accent/40 text-accent'],
  partial: [CircleDashed, 'border-border text-muted-foreground'],
  unknown: [CircleDashed, 'border-border text-muted-foreground'],
  warning: [Warning, 'border-warning/40 text-warning'],
  destructive: [WarningOctagon, 'border-destructive/40 text-destructive'],
}

/** "Is anything wrong?", judged as the Overview judges it; opens the Overview. */
export function StatusPill({ sources }: { sources: ReturnType<typeof useFindingSources> }) {
  const { t, tn } = useI18n()
  const { navigate } = useNavigation()
  const detailId = useId()
  const now = useNow(60_000)
  // 'primary' is information (an update is there), not something wrong.
  const findings = collectFindings(findingsInput(sources, held), now).filter((f) => f.tone !== 'primary')
  const unread = unreadSources(Object.fromEntries(Object.entries(sources).map(([name, r]) => [name, r.state])))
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
