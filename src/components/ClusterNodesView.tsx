import { useEffect, useRef, useState } from 'react'
import { toast } from 'sonner'
import { ClusterNodeInfo, coreListPath, createFrameClient } from '@/lib/frame-sdk'
import { CardContent } from '@/components/ui/card'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { ConfirmAction } from '@/components/ConfirmAction'
import { isStaleRead, useLiveResource } from '@/hooks/useLiveResource'
import { LiveStates, StaleNotice } from '@/components/LiveStates'
import { Stat, PageHeader } from '@/components/Primitives'
import { StatusBadge } from '@/components/StatusBadge'
import { OperationStepper } from '@/components/OperationStepper'
import { MachineDetail } from '@/components/hardware/MachineDetail'
import { NodeBadges, NodePanel } from '@/components/hardware/NodePanel'
import { joinFleet, type FleetRow } from '@/lib/fleet'
import { installOperation } from '@/lib/operations'
import { isTerminal, type Install } from '@/lib/installs'
import { isStale, NEVER_READ_LABEL, powerStateLabel, stalenessLabel, type Machine } from '@/lib/machines'
import { useI18n } from '@/i18n/context'
import { fixed } from '@/i18n'

const frame = createFrameClient()

/**
 * The Machines screen: one list of physical machines and cluster nodes, joined
 * on `machine.nodeRef`, and the sheet of the selected one. A source that could
 * not be read contributes no rows and no claim about what is absent from it.
 *
 * The BMC replays cached sensor readings, so `machine.sensors` is null unless
 * the machine is on with POST finished (see `src/lib/machines.ts`); and the
 * freshness in a row is `lastProbeAt`, never the sensors' own age.
 */
export function ClusterNodesView() {
  const { t, tm, tn } = useI18n()
  const { state, reload } = useLiveResource<ClusterNodeInfo[]>(
    () => frame.cluster.nodes(),
    [],
    // The Node objects driving readiness/roles/capacity are watched, so a
    // node joining, leaving, or changing Ready refreshes immediately.
    [coreListPath('nodes')],
    // The cpu/mem usage columns come from metrics-server, which has no watch
    // support of its own and drifts continuously rather than on a discrete
    // event — the watch above would leave them frozen between Node changes,
    // which can be a long time on a quiet cluster. Slow poll because the
    // watch already covers everything else; this only needs to catch the
    // one thing that moves on its own.
    30_000,
  )
  // The poll also re-renders the "last probe" ages, which would otherwise freeze
  // when a controller stops writing and no watch event arrives.
  const machinesRead = useLiveResource<Machine[]>(
    () => frame.machines.list(),
    [],
    [frame.machines.watchPath()],
    30_000,
  )
  const installsRead = useLiveResource<Install[]>(
    () => frame.installs.list(),
    [],
    [frame.installs.watchPath()],
    30_000,
  )
  const [query, setQuery] = useState('')
  const [selection, setSelection] = useState<{ machine?: string; node?: string }>()
  const [cordonTarget, setCordonTarget] = useState<ClusterNodeInfo | null>(null)
  const [drainTarget, setDrainTarget] = useState<ClusterNodeInfo | null>(null)
  const [busy, setBusy] = useState<string | null>(null)

  async function setCordon(node: ClusterNodeInfo, unschedulable: boolean) {
    setBusy(node.name)
    try {
      await frame.cluster.cordon(node.name, unschedulable)
      toast.success(t(unschedulable ? 'cn.cordoned' : 'cn.uncordoned', { name: node.name }))
      reload()
    } catch (e) {
      toast.error(t(unschedulable ? 'cn.cordonFailed' : 'cn.uncordonFailed', { name: node.name }), {
        description: e instanceof Error ? e.message : String(e),
      })
    } finally {
      setBusy(null)
      setCordonTarget(null)
    }
  }

  async function drain(node: ClusterNodeInfo) {
    setBusy(node.name)
    try {
      const { evicted, skipped, blocked } = await frame.cluster.drain(node.name)
      const detail =
        t('cn.drainDetail', { evicted, skipped }) + (blocked ? ` · ${t('cn.drainBlocked', { blocked })}` : '')
      // A blocked pod is not a failure of the drain, but it does mean the node
      // is not actually empty — say so rather than showing a plain success.
      if (blocked) toast.warning(t('cn.partiallyDrained', { name: node.name }), { description: detail })
      else toast.success(t('cn.drained', { name: node.name }), { description: detail })
      reload()
    } catch (e) {
      toast.error(t('cn.drainFailed', { name: node.name }), {
        description: e instanceof Error ? e.message : String(e),
      })
    } finally {
      setBusy(null)
      setDrainTarget(null)
    }
  }

  const nodes = state.phase === 'ready' ? state.data : []
  const machines = machinesRead.state.phase === 'ready' ? machinesRead.state.data : []
  const installs = installsRead.state.phase === 'ready' ? installsRead.state.data : []
  const stale = isStaleRead(state)
  const fresh = state.phase === 'ready' && !stale
  const nodesKnown = state.phase === 'ready'
  const machinesKnown = machinesRead.state.phase === 'ready'
  const ready = nodes.filter((n) => n.ready).length
  const notReady = nodes.filter((n) => !n.ready).map((n) => n.name)
  const totalCpu = nodes.reduce((s, n) => s + n.cpuCores, 0)
  const usedCpu = nodes.reduce((s, n) => s + (n.cpuUsedCores ?? 0), 0)
  const totalMem = nodes.reduce((s, n) => s + n.memGiB, 0)
  const usedMem = nodes.reduce((s, n) => s + (n.memUsedGiB ?? 0), 0)

  const rows = joinFleet(machines, nodes, installs)
  const withoutNode = rows.filter((r) => r.machine && !r.node).length
  const q = query.trim().toLowerCase()
  const visible = rows.filter(
    (r) =>
      !q ||
      [r.name, r.machine?.name, r.machine?.inventory?.model].some((v) => v?.toLowerCase().includes(q)),
  )
  // Names, not the row object, so a refresh never leaves the sheet on old data.
  // A vanished machine closes the sheet: another one may share its node.
  // A node chosen before its machines were read never turns into one of several of them.
  const onNode = rows.filter((r) => selection?.node && r.node?.name === selection.node)
  const selected = selection?.machine
    ? rows.find((r) => r.machine?.name === selection.machine)
    : onNode.length === 1
      ? onNode[0]
      : undefined
  const sheet = useRef<HTMLDivElement>(null)
  const opener = useRef<HTMLElement>(null)
  // Under lg the sheet is below the list: bring it up once it has rendered.
  useEffect(() => {
    if (selection && window.matchMedia?.('(max-width: 1023px)').matches) sheet.current?.scrollIntoView?.({ block: 'start' })
  }, [selection])
  const select = (r: FleetRow, row: HTMLElement) => {
    opener.current = row
    setSelection({ machine: r.machine?.name, node: r.node?.name })
    sheet.current?.focus()
  }
  const close = () => {
    setSelection(undefined)
    opener.current?.focus()
  }
  const now = new Date()
  const percent = (used: number | undefined, total: number) =>
    used === undefined || !total ? '—' : `${fixed((used / total) * 100, 0)}%`
  const reloadAll = () => {
    reload()
    machinesRead.reload()
    installsRead.reload()
  }

  return (
    <div className="space-y-6">
      <PageHeader
        state={state}
        onReload={reloadAll}
        summary={
          nodesKnown &&
          [
            t('fl.ready', { ready, total: nodes.length }),
            notReady.length > 0 && t('fl.notReady', { names: notReady.join(', ') }),
            machinesKnown && withoutNode > 0 && tn('fl.withoutNode', withoutNode),
          ]
            .filter(Boolean)
            .join(' ')
        }
      >
        {nodesKnown && (
          <CardContent className="grid grid-cols-2 sm:grid-cols-4 gap-4">
            <Stat label={t('cn.nodesReady')} value={`${ready} / ${nodes.length}`} tone="accent" />
            <Stat
              label={t('cn.cpuInUse')}
              value={t('cn.coresOf', { used: fixed(usedCpu, 1), total: fixed(totalCpu, 0) })}
            />
            <Stat
              label={t('cn.memInUse')}
              value={`${fixed(usedMem, 1)} / ${fixed(totalMem, 0)} GiB`}
            />
            <Stat label={t('cn.kubelet')} value={nodes[0]?.kubeletVersion ?? '—'} size="sm" />
          </CardContent>
        )}
      </PageHeader>

      {state.phase === 'ready' ? <StaleNotice state={state} /> : <LiveStates state={state} emptyLabel="" />}
      {machinesRead.state.phase === 'ready' ? (
        <StaleNotice state={machinesRead.state} />
      ) : (
        <LiveStates state={machinesRead.state} emptyLabel="" />
      )}
      {installsRead.state.phase === 'error' && <LiveStates state={installsRead.state} emptyLabel="" />}
      <StaleNotice state={installsRead.state} />

      {nodesKnown && machinesKnown && rows.length === 0 && (
        <p className="py-10 text-center font-mono text-sm text-muted-foreground">{t('fl.empty')}</p>
      )}

      {rows.length > 0 && (
        // shortcut: under lg the sheet stacks below the list; a slide-over when the list gets long.
        <div className="grid gap-4 lg:grid-cols-12 items-start">
          <div className="min-w-0 lg:col-span-5 space-y-3">
            <Input
              placeholder={t('hw.filter')}
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              className="max-w-xs font-mono text-xs"
            />
            <div className="border rounded-md divide-y">
              {visible.map((r) => (
                <button
                  key={r.machine ? `machine/${r.machine.name}` : `node/${r.name}`}
                  type="button"
                  aria-pressed={r === selected}
                  onClick={(e) => select(r, e.currentTarget)}
                  className={`w-full flex flex-wrap items-center gap-2 px-3 py-2 text-left hover:bg-muted/50 font-mono text-xs ${
                    r === selected ? 'bg-muted/50' : ''
                  }`}
                >
                  <span className="flex-1 min-w-24 truncate">{r.name}</span>
                  {r.node && r.machine && r.machine.name !== r.name && (
                    <span className="truncate">{r.machine.name}</span>
                  )}
                  {r.machine && (
                    <span className="text-muted-foreground truncate">
                      {r.machine.inventory?.model ?? tm(NEVER_READ_LABEL)}
                    </span>
                  )}
                  {r.node && <NodeBadges node={r.node} />}
                  {r.machine && !r.node && nodesKnown && (
                    <Badge variant="outline" className="font-mono">
                      {t('fl.noNodeBadge')}
                    </Badge>
                  )}
                  {r.install && <StatusBadge domain="install" phase={r.install.phase} />}
                  {r.node && (
                    <span className="text-muted-foreground">
                      {t('cn.cpu')} {percent(r.node.cpuUsedCores, r.node.cpuCores)} · {t('cn.memory')}{' '}
                      {percent(r.node.memUsedGiB, r.node.memGiB)}
                    </span>
                  )}
                  {r.machine && (
                    <span className={isStale(r.machine.lastProbeAt, now) ? 'text-warning' : 'text-muted-foreground'}>
                      {r.machine.powerState ? tm(powerStateLabel(r.machine.powerState)) : t('hw.unknown')} · {tm(stalenessLabel(r.machine.lastProbeAt, now))}
                    </span>
                  )}
                </button>
              ))}
            </div>
          </div>

          <div ref={sheet} tabIndex={-1} className="min-w-0 scroll-mt-20 lg:col-span-7 space-y-4">
            {!selected && <p className="text-sm text-muted-foreground">{t('fl.select')}</p>}
            {selected?.node && (
              <NodePanel
                node={selected.node}
                disabled={busy === selected.node.name || stale}
                onCordon={() => setCordonTarget(selected.node!)}
                onUncordon={() => setCordon(selected.node!, false)}
                onDrain={() => setDrainTarget(selected.node!)}
                onClose={close}
              />
            )}
            {selected && !selected.machine && machinesKnown && (
              <p className="text-sm text-muted-foreground">{t('fl.noMachine')}</p>
            )}
            {selected?.machine && !selected.node && nodesKnown && (
              <p className="text-sm text-muted-foreground">
                {selected.machine.nodeRef
                  ? t('fl.nodeMissing', { node: selected.machine.nodeRef })
                  : t('fl.noNode')}
              </p>
            )}
            {selected?.install && <OperationStepper operation={installOperation(selected.install)} />}
            {selected?.machine && (
              <MachineDetail
                key={selected.machine.name}
                machine={selected.machine}
                stale={isStaleRead(machinesRead.state)}
                installRunning={!!selected.install && !isTerminal(selected.install.phase)}
                onClose={close}
              />
            )}
          </div>
        </div>
      )}

      <ConfirmAction
        open={!!cordonTarget}
        onClose={() => setCordonTarget(null)}
        level={1}
        title={t('cn.cordonTitle', { name: cordonTarget?.name ?? '' })}
        effect={t('cn.cordonDesc')}
        touched={t('confirm.touches', { what: cordonTarget?.name ?? '' })}
        reversible={t('cn.cordonReversible')}
        confirmLabel={t('cn.cordonNode')}
        ready={fresh}
        onConfirm={() => cordonTarget && setCordon(cordonTarget, true)}
      />

      <ConfirmAction
        open={!!drainTarget}
        onClose={() => setDrainTarget(null)}
        level={1}
        title={t('cn.drainTitle', { name: drainTarget?.name ?? '' })}
        effect={t('cn.drainDesc')}
        touched={t('confirm.touches', { what: drainTarget?.name ?? '' })}
        reversible={t('cn.drainReversible')}
        confirmLabel={t('cn.drainNode')}
        ready={fresh}
        onConfirm={() => drainTarget && drain(drainTarget)}
      />
    </div>
  )
}


