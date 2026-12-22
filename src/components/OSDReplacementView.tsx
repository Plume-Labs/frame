import { useState } from 'react'
import { toast } from 'sonner'
import { useSession } from '@/hooks/useSession'
import { createFrameClient } from '@/lib/frame-sdk'
import {
  availableActions,
  isTerminal,
  newReplacementError,
  type OSDReplacement,
  REPLACEMENT_STEPS,
  type ReplacementDisk,
  shownPath,
} from '@/lib/osd-replacement'
import { ConfirmAction } from '@/components/ConfirmAction'
import { StatusBadge } from '@/components/StatusBadge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { LiveStates } from '@/components/LiveStates'
import { isStaleRead, useLiveResource } from '@/hooks/useLiveResource'
import { HardDrives } from '@phosphor-icons/react'
import { OperationStepper } from '@/components/OperationStepper'
import { osdOperation } from '@/lib/operations'
import { useI18n } from '@/i18n/context'
import type { MessageKey } from '@/i18n'
import { richText } from '@/i18n/rich'

const frame = createFrameClient()

/** The raw phases, as the steps a person follows; the raw ones stay under technical details. */
const STEP_GROUPS: { label: MessageKey; phases: string[]; human?: boolean }[] = [
  { label: 'osr.group.checks', phases: ['Checking'] },
  { label: 'osr.group.drain', phases: ['Draining'] },
  { label: 'osr.group.purge', phases: ['AwaitingPurgeApproval', 'Purging'], human: true },
  { label: 'osr.group.swap', phases: ['AwaitingDisk'], human: true },
  { label: 'osr.group.wipe', phases: ['AwaitingWipeApproval', 'Wiping'], human: true },
  { label: 'osr.group.back', phases: ['Declaring', 'AwaitingOSD', 'Backfilling'] },
]

function errText(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}

/** A disk as found. The new disk's path goes through shownPath: an NVMe path can carry its serial. */
function DiskFacts({ title, d }: { title: string; d: ReplacementDisk }) {
  const { t } = useI18n()
  return (
    <div className="rounded-md border p-3 text-xs space-y-1">
      <div className="font-semibold">{title}</div>
      <div className="font-mono break-all">{shownPath(d.byIdPath)}</div>
      <div>
        {d.model || t('osr.modelUnknown')}
        {d.sizeGB > 0 && <> · {d.sizeGB} GB</>}
        {d.logicalSectorBytes > 0 && <> · {t('osr.sectors', { n: d.logicalSectorBytes })}</>}
        {d.path && <> · {t('osr.now', { path: d.path })}</>}
        {d.smartPassed === true && <> · {t('osr.smartPassed')}</>}
        {d.smartPassed === false && <span className="text-destructive"> · {t('osr.smartFailed')}</span>}
      </div>
      <div className="text-muted-foreground">{t('osr.serialHidden')}</div>
    </div>
  )
}

/** Retype a serial, then confirm in a dialog that says what cannot be undone. */
function SerialApproval({
  title,
  explain,
  confirmLabel,
  onApprove,
  stale,
  serial,
  touched,
  reversible,
}: {
  title: string
  explain: string
  confirmLabel: string
  /** The serial to retype: the same exact match the controller requires. */
  serial: string
  touched: string
  reversible: string
  onApprove: (serial: string) => Promise<void>
  stale: boolean
}) {
  const { t } = useI18n()
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  return (
    <div className="rounded-md border border-destructive/50 bg-destructive/5 p-3 space-y-2">
      <div className="text-sm font-semibold">{title}</div>
      <p className="text-xs text-muted-foreground">{explain}</p>
      <Button variant="destructive" disabled={busy || stale} onClick={() => setOpen(true)}>
        {confirmLabel}
      </Button>
      <ConfirmAction
        open={open}
        onClose={() => setOpen(false)}
        level={3}
        title={`${confirmLabel}?`}
        effect={`${explain} ${t('osr.serialChecked')}`}
        touched={touched}
        reversible={reversible}
        confirmLabel={confirmLabel}
        ready={!stale}
        proof={{ expected: serial, label: t('osr.serialLabel') }}
        onConfirm={async () => {
          setBusy(true)
          try {
            // The proof matched, so this is what was typed.
            await onApprove(serial)
            toast.success(t('osr.approvalSent'))
          } catch (e) {
            toast.error(t('cax.notSent', { error: errText(e) }))
          } finally {
            setBusy(false)
          }
        }}
      />
    </div>
  )
}

function ReplacementCard({ r, admin, stale }: { r: OSDReplacement; admin: boolean; stale: boolean }) {
  const { t } = useI18n()
  const acts = availableActions(r)
  const [confirmCancel, setConfirmCancel] = useState(false)
  const [showEvents, setShowEvents] = useState(!isTerminal(r.phase))
  const touched = t('confirm.touches', { what: `osd.${r.osdID}${r.host ? ` ${t('osr.on', { host: r.host })}` : ''}` })
  const steps = osdOperation(r)
  const phaseNow = REPLACEMENT_STEPS[steps.current].phase
  const grouped = {
    ...steps,
    steps: STEP_GROUPS.map(({ label, human }) => ({ label, human })),
    current: STEP_GROUPS.findIndex((g) => g.phases.includes(phaseNow)),
  }
  const run = async (what: string, f: () => Promise<void>) => {
    try {
      await f()
      toast.success(what)
    } catch (e) {
      toast.error(t('osr.failed', { what, error: errText(e) }))
    }
  }
  return (
    <Card>
      <CardHeader className="pb-2">
        <CardTitle className="flex flex-wrap items-center gap-2 text-base">
          <HardDrives size={18} />
          <span className="font-mono">osd.{r.osdID}</span>
          {r.host && <span className="text-muted-foreground text-sm">{t('osr.on', { host: r.host })}</span>}
          <StatusBadge domain="osdReplacement" phase={r.phase} />
          {r.pgs && <span className="text-xs text-muted-foreground font-mono">{t('osr.pgs', { pgs: r.pgs })}</span>}
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        <OperationStepper operation={grouped} className="grid grid-cols-2 sm:grid-cols-6" />
        <details className="text-xs">
          <summary className="cursor-pointer text-muted-foreground">{t('stg.technical')}</summary>
          <OperationStepper operation={steps} className="mt-2 grid grid-cols-2 sm:grid-cols-5" />
        </details>
        {r.message && (
          <p className={`text-sm ${r.phase === 'Paused' || r.phase === 'Failed' ? 'text-destructive' : ''}`}>{r.message}</p>
        )}
        {r.oldDisk && r.phase === 'AwaitingDisk' && (
          <div className="rounded-md border p-3 text-sm">
            {richText(t('osr.swap'), {
              serial: <span className="font-mono font-semibold">{r.oldDisk.serial}</span>,
              host: <span className="font-mono">{r.host}</span>,
              machine: r.machineRef ? ` ${t('osr.swapMachine', { machine: r.machineRef })}` : '',
            })}
          </div>
        )}
        {admin && acts.approvePurge && r.oldDisk && (
          <SerialApproval
            stale={stale}
            serial={r.oldDisk.serial}
            touched={touched}
            reversible={t('osr.rev.purge')}
            title={t('osr.a1.title', { osd: r.osdID })}
            explain={t('osr.a1.explain', { osd: r.osdID, path: r.oldDisk.byIdPath })}
            confirmLabel={t('osr.a1.confirm', { osd: r.osdID })}
            onApprove={(s) => frame.osdReplacements.approvePurge(r, s)}
          />
        )}
        {r.newDisk && <DiskFacts title={t('osr.newDisk')} d={r.newDisk} />}
        {admin && acts.approveWipe && r.newDisk && (
          <SerialApproval
            stale={stale}
            serial={r.newDisk.serial}
            touched={touched}
            reversible={t('osr.rev.wipe')}
            title={t('osr.a2.title')}
            explain={t('osr.a2.explain', { path: shownPath(r.newDisk.byIdPath) })}
            confirmLabel={t('osr.a2.confirm')}
            onApprove={(s) => frame.osdReplacements.approveWipe(r, s)}
          />
        )}
        {admin && (acts.resume || acts.cancel) && (
          <div className="flex flex-wrap gap-2">
            {acts.resume && (
              <Button size="sm" disabled={stale} onClick={() => run(t('osr.resumed'), () => frame.osdReplacements.resume(r))}>
                {t('osr.resume')}
              </Button>
            )}
            {acts.cancel && (
              <Button size="sm" variant="outline" disabled={stale} onClick={() => setConfirmCancel(true)}>
                {t('common.cancel')}
              </Button>
            )}
          </div>
        )}
        {!admin && !isTerminal(r.phase) && (
          <p className="text-xs text-muted-foreground">{t('osr.adminOnly')}</p>
        )}
        <div>
          <button
            type="button"
            className="text-xs text-muted-foreground underline"
            aria-expanded={showEvents}
            onClick={() => setShowEvents((v) => !v)}
          >
            {t(showEvents ? 'osr.hideJournal' : 'osr.showJournal', { count: r.events.length })}
          </button>
          {showEvents && (
            <ul className="mt-2 space-y-0.5 text-xs font-mono max-h-64 overflow-y-auto">
              {r.events.map((e, i) => (
                <li key={i}>
                  <span className="text-muted-foreground">{e.at.replace('T', ' ').replace('Z', '')}</span> {e.message}
                </li>
              ))}
            </ul>
          )}
        </div>
        <ConfirmAction
          open={confirmCancel}
          onClose={() => setConfirmCancel(false)}
          level={1}
          title={t('osr.cancelTitle', { osd: r.osdID })}
          effect={t(acts.cancelUndoes ? 'osr.cancelUndoes' : 'osr.cancelFinal', { osd: r.osdID })}
          touched={touched}
          reversible={t(acts.cancelUndoes ? 'osr.rev.stopBefore' : 'osr.rev.stopAfter')}
          confirmLabel={t('osr.cancelReplacement')}
          ready={!stale}
          onConfirm={() => run(t('osr.cancelSent'), () => frame.osdReplacements.cancel(r))}
        />
      </CardContent>
    </Card>
  )
}

function NewReplacement({ busyElsewhere, stale }: { busyElsewhere: boolean; stale: boolean }) {
  const { t, tm } = useI18n()
  const [osd, setOsd] = useState('')
  const [serial, setSerial] = useState('')
  const [open, setOpen] = useState(false)
  const error = newReplacementError(osd, serial)
  return (
    <Card>
      <CardHeader className="pb-2">
        <CardTitle className="text-base">{t('osr.new.title')}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        <p className="text-sm text-muted-foreground">
          {t('osr.new.intro')}
        </p>
        {busyElsewhere && (
          <p className="text-sm">{t('osr.new.busy')}</p>
        )}
        <div className="flex flex-col sm:flex-row gap-2 sm:items-end">
          <div className="space-y-1 sm:w-32">
            <Label htmlFor="new-osd" className="text-xs">{t('cax.osdNumber')}</Label>
            <Input id="new-osd" inputMode="numeric" placeholder="8" value={osd} onChange={(e) => setOsd(e.target.value)} />
          </div>
          <div className="space-y-1 flex-1">
            <Label htmlFor="new-serial" className="text-xs">{t('osr.new.serialLabel')}</Label>
            <Input
              id="new-serial"
              className="font-mono"
              autoComplete="off"
              spellCheck={false}
              value={serial}
              onChange={(e) => setSerial(e.target.value)}
            />
          </div>
          <Button disabled={error !== null || stale} onClick={() => setOpen(true)}>
            {t('osr.new.start')}
          </Button>
        </div>
        {osd !== '' && error && <p className="text-xs text-muted-foreground">{tm(error)}</p>}
        <ConfirmAction
          open={open}
          onClose={() => setOpen(false)}
          level={1}
          title={t('osr.new.confirmTitle', { osd: osd.trim() })}
          effect={t('osr.new.confirmBody', { osd: osd.trim() })}
          touched={t('confirm.touches', { what: `osd.${osd.trim()}` })}
          reversible={t('osr.rev.start')}
          confirmLabel={t('osr.new.start')}
          ready={!stale}
          onConfirm={async () => {
            try {
              await frame.osdReplacements.create(Number(osd.trim()), serial)
              setOsd('')
              setSerial('')
              toast.success(t('osr.new.created'))
            } catch (e) {
              toast.error(t('osr.new.notCreated', { error: errText(e) }))
            }
          }}
        />
      </CardContent>
    </Card>
  )
}

/** Storage → Replace OSD: the replacements, newest first, and the form to start one. */
export function OSDReplacementView() {
  const { t } = useI18n()
  const { state } = useLiveResource<OSDReplacement[]>(
    () => frame.osdReplacements.list(),
    [],
    [frame.osdReplacements.watchPath()],
    30_000,
  )
  const { admin } = useSession()
  const items = state.phase === 'ready' ? state.data : []
  const running = items.some((r) => !isTerminal(r.phase))
  return (
    <div className="space-y-4">
      {admin && <NewReplacement busyElsewhere={running} stale={isStaleRead(state)} />}
      <LiveStates state={state} emptyLabel={t('osr.none')} />
      {items.map((r) => (
        <ReplacementCard key={`${r.namespace}/${r.name}`} r={r} admin={admin} stale={isStaleRead(state)} />
      ))}
    </div>
  )
}
