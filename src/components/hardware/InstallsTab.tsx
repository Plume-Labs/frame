import { useEffect, useMemo, useState } from 'react'
import { Plus, Warning } from '@phosphor-icons/react'

import { StatusBadge, usePhaseText } from '@/components/StatusBadge'
import { Button } from '@/components/ui/button'
import { CardContent } from '@/components/ui/card'
import { LiveStates, StaleNotice } from '@/components/LiveStates'
import { InstallDialog } from '@/components/hardware/InstallDialog'
import { OperationStepper } from '@/components/OperationStepper'
import { installOperation } from '@/lib/operations'
import { isStaleRead, useLiveResource } from '@/hooks/useLiveResource'
import { useSession } from '@/hooks/useSession'
import { createHearthrackClient } from '@/lib/hearthrack-sdk'
import {
  canCreateInstall,
  elapsedLabel,
  isStalledInPhase,
  type Install,
} from '@/lib/installs'
import type { Machine } from '@/lib/machines'
import { useI18n } from '@/i18n/context'
import { PageHeader } from '@/components/Primitives'

const hearthrack = createHearthrackClient()

/**
 * Every `HearthInstall` on the cluster: which machine, which phase, which
 * node it produced, and how long it has been sitting there. The admin tier
 * (the admin signal `canCreateInstall` keys off — see installs.ts) gets a
 * button to start a new one; nobody else does, because creating one wipes
 * the named disks and the screen should agree with the RBAC rather than
 * offer a write the apiserver will refuse.
 *
 * `now` ticks on its own second, independent of the watch: `elapsedLabel`
 * and `isStalledInPhase` both take it as a parameter rather than reading
 * `new Date()` internally (see installs.ts's doc comment on `elapsedLabel`)
 * precisely so this screen does not repeat the freshness-marker bug
 * `HardwareView` shipped and fixed — a value computed at render under a
 * watch with no poll freezes the moment the last event lands, which is
 * exactly the moment someone watching an install stall needs it to keep
 * advancing.
 */
export function InstallsTab() {
  const { t } = useI18n()
  const phaseLabel = usePhaseText()
  const phaseText = (p: string) => phaseLabel('install', p)
  const { state, reload } = useLiveResource<Install[]>(
    () => hearthrack.installs.list(),
    [],
    [hearthrack.installs.watchPath()],
    30_000,
  )
  const installs = useMemo(() => (state.phase === 'ready' ? state.data : []), [state])

  // The dialog's machine picker needs its own read of HearthMachine — this
  // tab and the machine list are mounted independently (App.tsx's Tabs renders
  // every tab's content, not just the active one), so there is no shared
  // parent to fetch it once and pass down. `k8sFetch`'s in-flight dedup
  // (hearthrack-sdk.ts) makes two screens reading the same list concurrently
  // free rather than doubling the request.
  const { state: machineState } = useLiveResource<Machine[]>(
    () => hearthrack.machines.list(),
    [],
    [hearthrack.machines.watchPath()],
    30_000,
  )
  const machines = useMemo(() => (machineState.phase === 'ready' ? machineState.data : []), [machineState])
  const stale = isStaleRead(state, machineState)

  const [now, setNow] = useState(() => new Date())
  useEffect(() => {
    const id = setInterval(() => setNow(new Date()), 1_000)
    return () => clearInterval(id)
  }, [])

  const [dialogOpen, setDialogOpen] = useState(false)

  const { admin } = useSession()
  const canCreate = canCreateInstall(admin)

  return (
    <div className="space-y-6">
      <PageHeader
        state={state}
        actions={
          canCreate && (
            <Button size="sm" className="gap-1.5" disabled={stale} onClick={() => setDialogOpen(true)}>
              <Plus />
              {t('inst.new')}
            </Button>
          )
        }
      >
        {state.phase === 'ready' && installs.length > 0 && (
          <CardContent className="space-y-2">
            <div className="border rounded-md divide-y">
              {installs.map((install) => {
                const stalled = isStalledInPhase(install.phase, install.phaseSince, now)
                return (
                  <div
                    key={`${install.namespace}/${install.name}`}
                    className="flex flex-col gap-1 px-3 py-2 text-xs"
                  >
                    <div className="flex items-center gap-3">
                      <span className="font-mono flex-1 truncate">{install.machineRef}</span>
                      <span className="font-mono text-muted-foreground w-40 truncate">{install.hostname}</span>
                      <StatusBadge domain="install" phase={install.phase} />
                      <span className="text-muted-foreground w-40 truncate">
                        {t('inst.node', { v: install.nodeName || '—' })}
                      </span>
                      <span className={`w-28 text-right ${stalled ? 'text-warning' : 'text-muted-foreground'}`}>
                        {elapsedLabel(install.phaseSince, now)}
                      </span>
                    </div>
                    {install.phase !== 'Ready' && <OperationStepper operation={installOperation(install)} />}
                    {stalled && (
                      <div className="flex items-center gap-1.5 text-warning">
                        <Warning className="shrink-0" size={12} />
                        {t('inst.stalled', { phase: phaseText(install.phase) })}
                      </div>
                    )}
                    {install.phase === 'Failed' && install.message && (
                      <div className="flex items-start gap-1.5 text-destructive">
                        <Warning className="shrink-0 mt-0.5" size={12} />
                        <span>
                          {install.failedPhase
                            ? t('inst.failedIn', { phase: phaseText(install.failedPhase) }) + ' '
                            : ''}
                          {install.message}
                        </span>
                      </div>
                    )}
                  </div>
                )
              })}
            </div>
          </CardContent>
        )}
      </PageHeader>

      <LiveStates state={state} emptyLabel={t('inst.empty')} />
      <StaleNotice state={machineState} />

      <InstallDialog
        open={dialogOpen}
        onOpenChange={setDialogOpen}
        machines={machines}
        onCreated={reload}
        stale={stale}
      />
    </div>
  )
}
