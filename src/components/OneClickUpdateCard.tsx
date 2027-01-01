import { useState } from 'react'
import { ArrowCircleUp, ArrowUUpLeft, CheckCircle, Warning } from '@phosphor-icons/react'
import { toast } from 'sonner'
import { StatusBadge } from '@/components/StatusBadge'
import { ConfirmAction } from '@/components/ConfirmAction'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { useI18n } from '@/i18n/context'
import { OperationStepper } from '@/components/OperationStepper'
import { updateOperation } from '@/lib/operations'
import type { MessageKey } from '@/i18n'
import { createHearthrackClient, type ReleaseView, type UpdateRequestView } from '@/lib/hearthrack-sdk'
import {
  activeRequest,
  availableRelease,
  canRollBackTo,
  currentVersion,
  isInFlight,
  rollbackTarget,
  type Disturbance,
} from '@/lib/updates'

const hearthrack = createHearthrackClient()

type Channel = 'stable' | 'beta'

/**
 * The one-click update. The console decides nothing about safety: it files a
 * HearthUpdate and shows what the in-cluster updater answers. "Force" lifts the
 * work-in-flight and Ceph-not-healthy checks (never a disk replacement), and
 * asks for the version typed back first.
 * Update and rollback are both confirmed in a dialog.
 */
export function OneClickUpdateCard({
  releases,
  requests,
  reasons,
  runningImages,
  error,
  onChanged,
  stale,
}: {
  releases: ReleaseView[]
  requests: UpdateRequestView[]
  reasons: Disturbance[]
  runningImages: string[]
  error: string
  onChanged: () => void
  stale?: boolean
}) {
  const { t } = useI18n()
  const [channel, setChannel] = useState<Channel>('stable')
  // The version the open dialog was asked about: if it moves underneath, confirm is refused.
  const [confirming, setConfirming] = useState<{ rollback: boolean; version: string } | null>(null)
  const [busy, setBusy] = useState(false)

  const current = currentVersion(requests, releases, runningImages)
  const next = availableRelease(releases, current, channel)
  const active = activeRequest(requests)
  const back = rollbackTarget(requests, releases, current)
  // A replacement of a disk in progress is a hard refusal the updater never lets force lift.
  const blocked = reasons.some((r) => r.key === 'osdReplacementsActive')
  const needsForce = reasons.length > 0
  const reversible = next && current !== '' && canRollBackTo(next, current)
  const updating = confirming && !confirming.rollback ? confirming.version : ''
  const rollingBack = confirming?.rollback ? confirming.version : ''
  const settled = !busy && !active && !error
  const reasonList = (
    <ul className="list-disc pl-6">
      {reasons.map((r) => (
        <li key={r.key}>{t(`updates.reason.${r.key}` as MessageKey, { count: r.count, health: r.health ?? '' })}</li>
      ))}
    </ul>
  )

  const reversibility = reversible
    ? t('updates.oneclick.updateReversible', { current })
    : t(current === '' ? 'updates.oneclick.updateUnknown' : 'updates.oneclick.updateIrreversible')

  async function run(action: () => Promise<void>, ok: MessageKey) {
    setBusy(true)
    try {
      await action()
      toast.success(t(ok))
      onChanged()
    } catch (e) {
      toast.error(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base flex items-center gap-2">
          <ArrowCircleUp className="shrink-0 text-primary" />
          {t('updates.oneclick.title')}
          <select
            className="ml-auto h-8 rounded-md border border-border bg-background px-2 text-xs"
            value={channel}
            onChange={(e) => setChannel(e.target.value as Channel)}
            aria-label={t('updates.oneclick.channel')}
          >
            <option value="stable">stable</option>
            <option value="beta">beta</option>
          </select>
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-4 text-sm">
        {error && (
          <p role="alert" className="flex items-center gap-2 text-destructive">
            <Warning className="shrink-0" />
            {t('updates.oneclick.unreadable', { error })}
          </p>
        )}
        {!error && releases.length === 0 && <p className="text-muted-foreground">{t('updates.oneclick.none')}</p>}

        {releases.length > 0 && (
          <p className="flex items-center gap-2">
            {next ? <ArrowCircleUp className="shrink-0 text-primary" /> : <CheckCircle className="shrink-0 text-primary" />}
            {next
              ? t('updates.oneclick.available', { version: next.version, current: current || '?' })
              : t('updates.oneclick.upToDate', { version: current || '?' })}
          </p>
        )}

        {next && next.notes && <p className="whitespace-pre-line rounded-md border border-border bg-muted p-3 text-xs">{next.notes}</p>}

        {active && <Progress request={active} />}

        {!active && (
          <div className="space-y-2">
            <p className="flex items-center gap-2">
              {needsForce ? <Warning className="shrink-0 text-warning" /> : <CheckCircle className="shrink-0 text-primary" />}
              {t(needsForce ? 'updates.moment.not' : 'updates.moment.ok')}
            </p>
            {needsForce && reasonList}
          </div>
        )}

        {next && !active && (
          <div className="space-y-2">
            <p>{t('updates.oneclick.verified')}</p>
            <p className="text-muted-foreground">{t('updates.oneclick.effect')}</p>
            <p className="text-muted-foreground">{reversibility}</p>
            {blocked && <p className="text-destructive">{t('updates.oneclick.blockedOsd')}</p>}
            <Button
              size="sm"
              className="gap-1.5"
              disabled={busy || blocked || stale}
              onClick={() => setConfirming({ rollback: false, version: next.version })}
            >
              <ArrowCircleUp />
              {/* "Anyway" only when forcing can actually lift the refusal. */}
              {needsForce && !blocked ? t('updates.oneclick.buttonForce') : t('updates.oneclick.button')}
            </Button>
          </div>
        )}

        {back && !active && (
          <div className="space-y-2">
            <Button
              variant="outline"
              size="sm"
              className="gap-1.5"
              disabled={busy || needsForce || stale}
              onClick={() => setConfirming({ rollback: true, version: back })}
            >
              <ArrowUUpLeft />
              {t('updates.oneclick.rollback', { version: back })}
            </Button>
            {needsForce && <p className="text-muted-foreground">{t('updates.oneclick.rollbackBlocked')}</p>}
          </div>
        )}

        {requests.length > 0 && <History requests={requests.slice(0, 5)} />}

        <ConfirmAction
          open={updating !== ''}
          onClose={() => setConfirming(null)}
          level={needsForce ? 2 : 1}
          title={t('updates.oneclick.updateTitle', { version: updating })}
          effect={t('updates.oneclick.effect')}
          touched={
            needsForce ? (
              <>
                {t('updates.oneclick.force')}
                {reasonList}
              </>
            ) : (
              t('updates.oneclick.touches')
            )
          }
          reversible={reversibility}
          confirmLabel={t('updates.oneclick.confirmUpdate', { version: updating })}
          ready={settled && !stale && !blocked && next?.version === updating}
          proof={
            needsForce
              ? { expected: updating, label: t('updates.oneclick.typeVersion', { version: updating }) }
              : undefined
          }
          onConfirm={() => run(() => hearthrack.updates.requestUpdate(updating, needsForce), 'updates.oneclick.requested')}
        />

        <ConfirmAction
          open={rollingBack !== ''}
          onClose={() => setConfirming(null)}
          level={1}
          title={t('updates.oneclick.rollbackTitle', { version: rollingBack })}
          effect={t('updates.oneclick.effect')}
          touched={t('updates.oneclick.touches')}
          reversible={t('updates.oneclick.rollbackReversible', { current: current || '?' })}
          confirmLabel={t('updates.oneclick.rollback', { version: rollingBack })}
          ready={settled && !stale && reasons.length === 0 && back === rollingBack}
          onConfirm={() => run(() => hearthrack.updates.requestRollback(), 'updates.oneclick.rollbackRequested')}
        />
      </CardContent>
    </Card>
  )
}

function Progress({ request }: { request: UpdateRequestView }) {
  const { t } = useI18n()
  return (
    <div className="space-y-1 rounded-md border border-border p-3" role="status">
      <p>
        {t('updates.oneclick.inProgress', { version: request.targetVersion || '↩' })}{' '}
        <StatusBadge domain="update" phase={request.phase || 'Pending'} />
        {request.step ? ` · ${request.step}` : ''}
      </p>
      <OperationStepper operation={updateOperation(request)} />
      {request.components.length > 0 && (
        <ul className="font-mono text-xs">
          {request.components.map((c) => (
            <li key={c.name}>
              {c.name}: {c.state}
            </li>
          ))}
        </ul>
      )}
      {request.message && <p className="text-muted-foreground">{request.message}</p>}
    </div>
  )
}

function History({ requests }: { requests: UpdateRequestView[] }) {
  const { t } = useI18n()
  const last = requests.find((r) => !isInFlight(r))
  const failed = last && last.phase !== 'Succeeded' ? last.name : undefined
  return (
    // Keyed by the failure, so a new one opens the list again after it was closed.
    <details key={failed} open={failed !== undefined || undefined}>
      <summary className="cursor-pointer text-muted-foreground">{t('updates.oneclick.history')}</summary>
      <ul className="mt-2 space-y-1 text-xs">
        {requests.map((r) => (
          <li key={r.name} className="flex flex-wrap items-center gap-2">
            <StatusBadge domain="update" phase={r.phase || 'Pending'} />
            <span>
              {r.rollback ? '↩ ' : ''}
              {r.fromVersion || '?'} → {r.targetVersion || '?'}
            </span>
            {r.message && <span className="text-muted-foreground">{r.message}</span>}
          </li>
        ))}
      </ul>
    </details>
  )
}
