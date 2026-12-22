import { useState } from 'react'
import { Warning } from '@phosphor-icons/react'
import { toast } from 'sonner'

import { ConfirmAction } from '@/components/ConfirmAction'
import { Button } from '@/components/ui/button'
import { createFrameClient } from '@/lib/frame-sdk'
import {
  canOfferPowerOn,
  countPodsOnNode,
  DISRUPTIVE_POWER_ACTIONS,
  stalenessLabel,
  type Machine,
  type PowerAction,
} from '@/lib/machines'
import { useI18n } from '@/i18n/context'
import { richText } from '@/i18n/rich'
import type { MessageKey } from '@/i18n'

const frame = createFrameClient()

type NodeCarries = 'loading' | 'error' | number

const REVERSIBLE: Record<PowerAction, MessageKey> = {
  On: 'hw.act.onReversible',
  GracefulShutdown: 'hw.act.offReversible',
  ForceOff: 'hw.act.offReversible',
  ForceRestart: 'hw.act.restartReversible',
  IndicatorLedOn: 'hw.act.ledReversible',
  IndicatorLedOff: 'hw.act.ledReversible',
  ClearSEL: 'hw.act.clearReversible',
}

interface PendingAction {
  action: PowerAction
  label: MessageKey
  /** Only set for a `DISRUPTIVE_POWER_ACTIONS` member against a machine with a `nodeRef`. */
  nodeCarries?: NodeCarries
}

/**
 * The power/identify/clear-log buttons for one machine, each behind a
 * confirmation dialog that names what the action *does* rather than
 * restating the button's label as a question.
 *
 * For `DISRUPTIVE_POWER_ACTIONS` members (`GracefulShutdown`/`ForceOff`/
 * `ForceRestart`) against a machine that carries a cluster node
 * (`machine.nodeRef` non-empty), the dialog first counts the pods scheduled
 * on that node — `countPodsOnNode` (machines.ts) over `frame.workloads.tree()`,
 * the same pod list the Workloads screen already fetches; there is no
 * narrower read (the only `fieldSelector=spec.nodeName` request in the SDK
 * lives inside `NodeClient.drain()`, which evicts pods as a side effect and
 * is not something a power dialog should call just to count) — and blocks
 * the confirm button until that count (or its failure) is known, so nobody
 * approves powering off a machine before being told what runs on it. When
 * `nodeRef` is empty, the dialog says so in place of the count: the
 * absence is information too, not a reason to say nothing.
 *
 * `machine.lastPowerActionError` is rendered here, not just toasted: a
 * toast is gone by the time someone glances back at the screen, and
 * `lastPowerAction`/`lastPowerActionAt` advance whether the action
 * succeeded or failed (deliberately, so a failing action is not retried
 * forever) — meaning a failed force-off looks identical to a successful one
 * unless the error has a permanent home on the panel.
 */
export function MachineActions({
  machine,
  admin,
  stale,
  installRunning,
}: {
  machine: Machine
  admin: boolean
  stale?: boolean
  /** Actions stay available (a stuck install may need them); the dialog says what they can interrupt. */
  installRunning?: boolean
}) {
  const { t, tm, tn } = useI18n()
  const [pending, setPending] = useState<PendingAction | undefined>()
  const [busy, setBusy] = useState(false)

  const openDialog = (action: PowerAction, label: MessageKey) => {
    const disruptive = DISRUPTIVE_POWER_ACTIONS.has(action)
    setPending({ action, label, nodeCarries: disruptive && machine.nodeRef ? 'loading' : undefined })
    if (!disruptive || !machine.nodeRef) return

    void frame.workloads
      .tree()
      .then((tree) => {
        const count = countPodsOnNode(tree, machine.nodeRef)
        // Guards against the dialog having been reassigned to a different
        // action (or closed and reopened) while this request was in
        // flight — a stale count for the wrong action is worse than none.
        setPending((prev) => (prev?.action === action ? { ...prev, nodeCarries: count } : prev))
      })
      .catch(() => {
        setPending((prev) => (prev?.action === action ? { ...prev, nodeCarries: 'error' } : prev))
      })
  }

  const run = async (action: PowerAction, labelKey: MessageKey) => {
    const label = t(labelKey)
    setPending(undefined)
    setBusy(true)
    try {
      await frame.machines.power(machine, action)
      toast.success(label)
    } catch (e) {
      toast.error(t('hw.act.failed', { label }), {
        description: e instanceof Error ? e.message : String(e),
      })
    } finally {
      setBusy(false)
    }
  }

  const ledOn = machine.indicatorLED === 'Lit'
  const disabled = !admin || busy || !!stale
  // A disruptive dialog whose node count is still in flight (or failed to
  // resolve) cannot be confirmed — confirming before the count is known is
  // exactly the failure this dialog exists to prevent.
  const confirmDisabled =
    disabled || (pending !== undefined && (pending.nodeCarries === 'loading' || pending.nodeCarries === 'error'))
  const level =
    pending?.action === 'ClearSEL'
      ? 3
      : pending?.action === 'ForceOff' || pending?.action === 'ForceRestart'
        ? 2
        : 1
  // The serial when the BMC gave one; the name otherwise, so the log can still be cleared.
  const proof = machine.inventory?.serialNumber || machine.name

  return (
    <div className="space-y-3">
      {!admin && (
        <div className="font-mono text-[10px] text-muted-foreground">
          {t('hw.act.adminOnly')}
        </div>
      )}

      {machine.lastPowerActionError && (
        <div className="flex items-start gap-2 rounded-md border border-destructive/40 bg-destructive/10 px-3 py-2 font-mono text-xs">
          <Warning className="text-destructive shrink-0 mt-0.5" />
          <div>
            <div className="font-medium text-destructive">
              {t('hw.act.lastFailed', {
                action: machine.lastPowerAction || t('hw.act.unknownAction'),
                age: tm(stalenessLabel(machine.lastPowerActionAt, new Date())),
              })}
            </div>
            <div className="text-muted-foreground mt-0.5">{machine.lastPowerActionError}</div>
          </div>
        </div>
      )}

      <div className="flex flex-wrap items-center gap-2">
        {canOfferPowerOn(machine, !!stale, new Date()) && (
          <Button
            size="sm"
            variant="outline"
            className="font-mono"
            disabled={disabled}
            onClick={() => openDialog('On', 'hw.act.on')}
          >
            {t('hw.act.on')}
          </Button>
        )}
        <Button
          size="sm"
          variant="outline"
          className="font-mono"
          disabled={disabled}
          onClick={() => openDialog('GracefulShutdown', 'hw.act.graceful')}
        >
          {t('hw.act.graceful')}
        </Button>
        <Button
          size="sm"
          variant="outline"
          className="font-mono text-destructive"
          disabled={disabled}
          onClick={() => openDialog('ForceOff', 'hw.act.forceOff')}
        >
          {t('hw.act.forceOff')}
        </Button>
        <Button
          size="sm"
          variant="outline"
          className="font-mono text-destructive"
          disabled={disabled}
          onClick={() => openDialog('ForceRestart', 'hw.act.forceRestart')}
        >
          {t('hw.act.forceRestart')}
        </Button>
        <Button
          size="sm"
          variant="outline"
          className="font-mono"
          disabled={disabled}
          onClick={() =>
            openDialog(
              ledOn ? 'IndicatorLedOff' : 'IndicatorLedOn',
              ledOn ? 'hw.act.ledOff' : 'hw.act.ledOn',
            )
          }
        >
          {t('hw.act.led')}
        </Button>
        <Button
          size="sm"
          variant="outline"
          className="font-mono"
          disabled={disabled}
          onClick={() => openDialog('ClearSEL', 'hw.act.clearLog')}
        >
          {t('hw.act.clear')}
        </Button>
      </div>

      <ConfirmAction
        open={pending !== undefined}
        onClose={() => setPending(undefined)}
        level={level}
        title={t('hw.act.title', { label: pending ? t(pending.label) : '', name: machine.name })}
        effect={
          <>
            {pending?.action === 'ClearSEL' && t('hw.act.clearDesc')}
            {(pending?.action === 'IndicatorLedOn' || pending?.action === 'IndicatorLedOff') && t('hw.act.ledDesc')}
            {pending?.action === 'On' && t('hw.act.onDesc')}
            {pending?.action === 'GracefulShutdown' && t('hw.act.gracefulDesc', { alt: t('hw.act.forceOff') })}
            {pending?.action === 'ForceOff' && t('hw.act.forceOffDesc')}
            {pending?.action === 'ForceRestart' && t('hw.act.forceRestartDesc')}
            {installRunning && pending && (pending.action === 'On' || DISRUPTIVE_POWER_ACTIONS.has(pending.action)) && (
              <span className="mt-2 block font-medium text-warning">{t('hw.act.installRunning')}</span>
            )}
          </>
        }
        touched={
          pending && DISRUPTIVE_POWER_ACTIONS.has(pending.action) ? (
            machine.nodeRef ? (
              pending.nodeCarries === 'loading' ? (
                t('hw.act.checking', { node: machine.nodeRef })
              ) : pending.nodeCarries === 'error' ? (
                t('hw.act.checkFailed', { node: machine.nodeRef })
              ) : (
                richText(t('hw.act.carries'), {
                  node: <strong>{machine.nodeRef}</strong>,
                  pods: <strong>{tn('hw.act.pods', Number(pending.nodeCarries))}</strong>,
                })
              )
            ) : (
              t('hw.act.noNode')
            )
          ) : (
            t('confirm.touches', { what: machine.name })
          )
        }
        reversible={pending ? t(REVERSIBLE[pending.action]) : ''}
        confirmLabel={pending ? t(pending.label) : ''}
        ready={!confirmDisabled}
        proof={level === 3 ? { expected: proof, label: t('confirm.typeProof', { value: proof }) } : undefined}
        onConfirm={() => pending && void run(pending.action, pending.label)}
      />
    </div>
  )
}
