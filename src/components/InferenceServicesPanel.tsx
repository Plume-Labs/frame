import { Fragment, useEffect, useState } from 'react'
import { toast } from 'sonner'
import { ArrowClockwise, Play, Stop, Warning } from '@phosphor-icons/react'

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { InferenceModelDialog, type DialogStart } from '@/components/InferenceModelDialog'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { isStaleRead, useLiveResource } from '@/hooks/useLiveResource'
import { OneNodeNotice, StaleNotice } from '@/components/LiveStates'
import { memoryOf } from '@/lib/gpus'
import { useI18n } from '@/i18n/context'
import type { MessageKey } from '@/i18n'
import { useSession } from '@/hooks/useSession'
import { useNavigation } from '@/hooks/useNavigation'
import { usePhaseText } from '@/components/StatusBadge'
import { createFrameClient, type ClusterNodeInfo, type GpuInfo, type InferenceServiceView, type TaskRecord } from '@/lib/frame-sdk'
import { addedTitle, blockedBy, bySpace, downloaded, formatAmount, gauge, gpuOf, isAdded, type Gauge, type InferenceInstanceCR, type Room, type Server } from '@/lib/inference-manager'
import type { InferenceModel } from '@/lib/inference-models'
import {
  actionsFor,
  applyWarning,
  canConfirm,
  confirmationFor,
  engineLoad,
  formatDuration,
  lastTaskFor,
  permissionFromError,
  reasonMaxLength,
  replicasFor,
  sanitizeReason,
  type ActionKind,
  type ActionOffer,
  type InferenceServiceDef,
  type Permission,
  type Permissions,
  type PodState,
} from '@/lib/inference-services'
import { MAX_ACTION_LENGTH } from '@/lib/manifest-diff'
import { config } from '@/lib/frame-config'
import { canOperateWorkloads } from '@/lib/workloads'

const frame = createFrameClient()

const POD_LABEL: Record<PodState, { text: MessageKey; tone: string }> = {
  ready: { text: 'inf.pod.ready', tone: 'text-accent' },
  loading: { text: 'inf.pod.loading', tone: 'text-warning' },
  starting: { text: 'inf.pod.starting', tone: 'text-warning' },
  stopping: { text: 'inf.pod.stopping', tone: 'text-warning' },
  stopped: { text: 'inf.pod.stopped', tone: 'text-muted-foreground' },
}

const ENGINES: Record<InferenceServiceDef['engine'] | 'strata', string> = { llamacpp: 'llama.cpp', strata: 'Strata', tei: 'TEI', whisper: 'Whisper', piper: 'Piper' }
const ICON: Record<ActionKind, typeof Play> = { restart: ArrowClockwise, stop: Stop, start: Play }
const LABEL: Record<ActionKind, MessageKey> = { restart: 'inf.act.restart', stop: 'inf.act.stop', start: 'inf.act.start' }

/** One colour per model, in the order of the cards, then everything else. */
const COLORS = ['#ff8a3d', '#7fb2e5', '#c3a6e8', '#8fd3b6', '#e5c07f']
const REST_COLOR = '#4a617a'

/**
 * The model servers: what each takes of the machine, and what may be done to it.
 *
 * Every rule (which Deployment, which buttons, what the dialog says, what it
 * takes to unlock it) is in `src/lib/inference-services.ts` and
 * `src/lib/inference-manager.ts`, where it is tested.
 */
export function InferenceServicesPanel({ inFlight }: { inFlight?: number }) {
  const { t, tm } = useI18n()
  const { state, reload } = useLiveResource<InferenceServiceView[]>(() => frame.inference.list(), [], [], 10_000)
  const { state: taskState } = useLiveResource<TaskRecord[]>(() => frame.tasks.list(100), [], [], 30_000)
  const { state: nodeState } = useLiveResource<ClusterNodeInfo[]>(() => frame.cluster.nodes(), [], [], 15_000)
  const { state: gpuState } = useLiveResource<GpuInfo[]>(() => frame.cluster.gpus(), [], [], 10_000)
  const { state: instanceState } = useLiveResource<InferenceInstanceCR[]>(
    () => frame.inference.instances(), [], [frame.inference.instancesPath()],
  )
  const { state: catalogState } = useLiveResource<InferenceModel[]>(
    () => frame.inferenceModels.list(), [], [frame.inferenceModels.watchPath()],
  )
  const tasks = taskState.phase === 'ready' ? taskState.data : []
  const gpus = gpuState.phase === 'ready' ? gpuState.data : []
  const instances = instanceState.phase === 'ready' ? instanceState.data : []
  const catalog = catalogState.phase === 'ready' ? catalogState.data : []

  const [dialog, setDialog] = useState<{ view?: InferenceServiceView; start: DialogStart }>()
  const instanceOf = (v: InferenceServiceView) =>
    instances.find((i) => i.metadata.namespace === v.namespace && i.metadata.name === v.deployment)
  const target = dialog?.view && instanceOf(dialog.view)

  const { admin } = useSession()
  const { navigate } = useNavigation()

  if (state.phase === 'loading') return <p className="text-sm text-muted-foreground">{t('inf.loading')}</p>
  if (state.phase === 'error') return <p className="text-sm text-destructive">{state.message}</p>

  // What the cards act on, then what the model dialog also plans with.
  const stale = isStaleRead(state, instanceState)
  const dialogStale = stale || isStaleRead(catalogState, nodeState)
  const reads = [state, instanceState, catalogState, nodeState, gpuState, taskState]

  const shown = state.data.filter((v) => v.state || v.added || v.other)
  // Stopped on purpose: folded, so it does not read as a second server. A failed start stays in sight.
  const off = shown.filter(
    (v) => v.state?.desired === 0 && v.state.pod === 'stopped' && !(v.added ?? instanceOf(v))?.status?.rollout?.failed,
  )
  const on = shown.filter((v) => !off.includes(v))
  // Images served by a model need no vision server of their own, so none is reported missing.
  const sees = on.some((v) => v.vision && v.state?.pod === 'ready')
  const missing = state.data.filter((v) => !shown.includes(v) && !(sees && v.def.role === 'vision' && !v.error))
  // The machine of the card, or of the chat model when it has none.
  const nodeName = (on.find((v) => v.def.gpu) ?? on[0])?.state?.node
  const node = nodeState.phase === 'ready' ? nodeState.data.find((n) => n.name === nodeName) : undefined
  const here = shown.filter((v) => v.state?.pod !== 'stopped' && v.state?.node === nodeName)
  const color = (v: InferenceServiceView) => COLORS[here.indexOf(v) % COLORS.length]
  // The gauges are one machine's: its cards only.
  const cards = gpus.filter((g) => g.node === nodeName)
  const cardMem = memoryOf(cards)
  const gib = (mb?: number) => (mb === undefined ? undefined : mb / 1024)
  const gauges: [MessageKey, MessageKey, Gauge | null][] = [
    ['mgr.gpu', 'mgr.unit.gib', gauge(gib(cardMem.total), gib(cardMem.used),
      here.map((v) => gpuOf(gpus, v.namespace, v.state?.podName)))],
    ['mgr.memory', 'mgr.unit.gib', gauge(node?.memGiB, node?.memUsedGiB, here.map((v) => v.use?.memGiB))],
    ['mgr.cpu', 'mgr.unit.threads', gauge(node?.cpuCores, node?.cpuUsedCores, here.map((v) => v.use?.cpu))],
  ]
  // What the rest of the machine leaves a model, which gives back what it takes now.
  const roomFor = (v: InferenceServiceView): Room => ({
    memGiB: node?.memUsedGiB === undefined || !v.use ? undefined : node.memGiB - node.memUsedGiB + v.use.memGiB,
    cpu: node?.cpuCores,
  })
  const chatView = shown.find((v) => v.def.role === 'chat')
  const chat = admin && chatView && instanceOf(chatView) && chatView.state?.desired !== 0 ? chatView : undefined
  const stock = [...new Set(instances.filter((i) => !isAdded(i)).flatMap((i) => downloaded(i, catalog.map((m) => m.name))))]
  const nameOf = (v: InferenceServiceView) => v.model ?? t(v.def.label)
  const namespace = config().namespaces.models
  const servers: Server[] = bySpace(
    (nodeState.phase === 'ready' ? nodeState.data : []).flatMap((n) =>
      n.serviceClass && n.ready && !n.unschedulable
        ? [{
            name: n.name,
            serviceClass: n.serviceClass,
            freeGiB: n.memUsedGiB === undefined ? undefined : n.memGiB - n.memUsedGiB,
            card: gpus.some((g) => g.node === n.name) || shown.some((v) => v.def.gpu && v.state?.node === n.name),
            models: shown.filter((v) => v.state?.node === n.name && v.state.pod !== 'stopped').map(nameOf),
          }]
        : [],
    ),
  )

  const card = (v: InferenceServiceView) => (
    <ServiceCard
      key={v.added || v.other ? `${v.namespace}/${(v.added ?? v.other)?.metadata.name}` : v.def.key}
      view={v}
      gpuGiB={gpuOf(gpus, v.namespace, v.state?.podName)}
      tasks={tasks}
      inFlight={v.def.role === 'chat' ? inFlight : undefined}
      instance={instanceOf(v)}
      admin={admin}
      onOpen={(kind) => setDialog({ view: v, start: { kind } })}
      onChanged={reload}
      stale={stale}
    />
  )

  return (
    <div className="space-y-5">
      <StaleNotice state={reads.find((r) => r.phase === 'ready' && r.staleError) ?? state} />
      <OneNodeNotice gpus={gpus} />
      <p className="text-muted-foreground">
        {[nodeName, cards[0] && t('mgr.card', { name: cards[0].model })].filter(Boolean).join(', ')}
      </p>

      {here.some((v) => v.def.gpu) && nodeName && gpus.length > 0 && cards.length === 0 && (
        <p className="rounded-lg border border-warning/40 bg-warning/10 p-3 text-xs">{t('gpu.nodeUnmatched', { node: nodeName })}</p>
      )}

      <section aria-label={t('mgr.resources')}>
        <div className="grid gap-3 rounded-lg border bg-card p-4 md:grid-cols-3 md:gap-7">
          {gauges.map(([label, unit, g]) => (
            <GaugeBar key={label} label={t(label)} unit={t(unit)} gauge={g} colors={here.map(color)} />
          ))}
        </div>
        <p className="mt-2.5 flex flex-wrap gap-x-2.5 gap-y-1 text-sm text-muted-foreground">
          {[...here.map((v) => [nameOf(v), color(v)]), [t('mgr.rest'), REST_COLOR]].map(([name, c]) => (
            <span key={name} className="flex items-center gap-1.5 [overflow-wrap:anywhere]">
              <span className="size-2.5 shrink-0 rounded-[3px]" style={{ background: c }} />
              {name}
            </span>
          ))}
        </p>
      </section>

      <section>
        <h2 className="mb-2.5 font-bold">{t('mgr.running')}</h2>
        {on.length === 0 && <p className="text-muted-foreground">{t('mgr.none')}</p>}
        <div className="grid gap-3 md:grid-cols-2">{on.map(card)}</div>
        {missing.map((v) => (
          <p key={v.def.key} className="mt-3 flex flex-wrap items-center gap-x-2.5 text-sm text-muted-foreground [overflow-wrap:anywhere]">
            <span>
              {t(v.def.label)}
              {t('mgr.colon')}
              {v.unresolved ? tm(v.unresolved) : v.error}
            </span>
            <Button variant="link" className="min-h-11 px-0" onClick={() => navigate('settings')}>
              {t('mgr.openSettings')}
            </Button>
          </p>
        ))}
        {off.length > 0 && (
          <details className="mt-3">
            <summary className="flex min-h-11 cursor-pointer items-center font-bold">{t('mgr.stopped', { n: off.length })}</summary>
            <div className="grid gap-3 md:grid-cols-2">{off.map(card)}</div>
          </details>
        )}
      </section>

      {stock.length > 0 && (
        <section>
          <h2 className="mb-2.5 font-bold">{t('mgr.downloaded')}</h2>
          <div className="grid gap-3 md:grid-cols-2">
            {stock.map((name) => (
              <div key={name} className="flex flex-wrap items-center justify-between gap-2.5 rounded-lg border bg-card p-4">
                <h3 className="min-w-0 text-[1.06rem] font-bold [overflow-wrap:anywhere]">{name}</h3>
                <Button
                  variant="secondary"
                  className="h-auto min-h-11 whitespace-normal [overflow-wrap:anywhere]"
                  disabled={!chat || dialogStale}
                  onClick={() => chat && setDialog({ view: chat, start: { kind: 'model', name } })}
                >
                  {chat ? t('mgr.putInPlace', { name: nameOf(chat) }) : t('mgr.launch')}
                </Button>
              </div>
            ))}
          </div>
        </section>
      )}

      <div className="sticky bottom-0 z-10 -mx-4 border-t bg-background px-4 pb-[calc(12px+env(safe-area-inset-bottom))] pt-3">
        <Button
          className="min-h-11 w-full"
          disabled={!admin || dialogStale}
          onClick={() => setDialog({ view: chat, start: { kind: 'add' } })}
        >
          {t('mgr.add')}
        </Button>
        {!admin && <p className="mt-1.5 text-center text-sm text-muted-foreground">{t('mgr.adminOnly')}</p>}
      </div>

      {dialog && (target || dialog.start.kind === 'add') && (
        <InferenceModelDialog
          key={target ? `${target.metadata.namespace}/${target.metadata.name}` : 'add'}
          start={dialog.start}
          instance={target}
          view={dialog.view}
          adding={{
            namespace,
            servers,
            taken: instances.filter((i) => i.metadata.namespace === namespace).map((i) => i.metadata.name),
          }}
          catalog={catalog}
          have={stock}
          stale={dialogStale}
          room={dialog.view && !dialog.view.added ? roomFor(dialog.view) : {}}
          onClose={() => {
            setDialog(undefined)
            reload()
          }}
        />
      )}
    </div>
  )
}

function GaugeBar({ label, unit, gauge: g, colors }: { label: string; unit: string; gauge: Gauge | null; colors: string[] }) {
  const { t, locale } = useI18n()
  return (
    <div>
      <div className="flex justify-between gap-2.5 text-sm">
        <span>{label}</span>
        <span className="tabular-nums text-muted-foreground">
          {g ? `${formatAmount(g.used, locale)} / ${formatAmount(g.total, locale)} ${unit}` : t('mgr.unmeasured')}
        </span>
      </div>
      <div className="mt-1.5 flex h-3 gap-px overflow-hidden rounded bg-background" aria-hidden="true">
        {g &&
          [...g.parts, g.rest].map((v, i) => (
            <i
              key={i}
              className="block h-full"
              style={{ width: `${Math.min(100, (v / g.total) * 100)}%`, background: colors[i] ?? REST_COLOR }}
            />
          ))}
      </div>
    </div>
  )
}

function usePermissions(namespace: string, name: string | undefined): [Permissions, (p: Partial<Permissions>) => void] {
  const [perms, setPerms] = useState<Permissions>({ patch: { state: 'checking' }, scale: { state: 'checking' } })
  // Decided from the namespace alone, so it is known in the render, not after an effect.
  const notGranted = !!name && !canOperateWorkloads(namespace)
  useEffect(() => {
    if (!name || notGranted) return
    let live = true
    const probe = (what: 'patch' | 'scale', verb: string) =>
      frame.workloads.probeWrite(namespace, name, what).then(
        (): Permission => ({ state: 'allowed' }),
        (e): Permission => permissionFromError(e, verb, namespace),
      )
    void Promise.all([probe('patch', 'patch deployments'), probe('scale', 'patch deployments/scale')]).then(
      ([patch, scale]) => live && setPerms({ patch, scale }),
    )
    return () => {
      live = false
    }
  }, [namespace, name, notGranted])
  if (notGranted) {
    const denied: Permission = {
      state: 'denied',
      reason: { key: 'inf.perm.notGranted', params: { ns: namespace } },
    }
    return [{ patch: denied, scale: denied }, (p) => setPerms((cur) => ({ ...cur, ...p }))]
  }
  return [perms, (p) => setPerms((cur) => ({ ...cur, ...p }))]
}

function ServiceCard({
  view,
  gpuGiB,
  tasks,
  inFlight,
  instance,
  admin,
  onOpen,
  onChanged,
  stale,
}: {
  view: InferenceServiceView
  instance?: InferenceInstanceCR
  admin: boolean
  onOpen: (kind: 'tune' | 'search') => void
  gpuGiB?: number
  tasks: TaskRecord[]
  inFlight?: number
  onChanged: () => void
  stale: boolean
}) {
  const { t, tm, locale } = useI18n()
  const phaseText = usePhaseText()
  const { def, namespace, deployment, state: s } = view
  const [perms, updatePerms] = usePermissions(namespace, view.added || view.other ? undefined : deployment)
  const [pending, setPending] = useState<ActionKind>()
  const [typed, setTyped] = useState('')
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)
  // The age of the load figures is read against a clock that moves, so they go stale on screen.
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 15_000)
    return () => clearInterval(id)
  }, [])

  const lastTask = deployment ? lastTaskFor(tasks, namespace, deployment) : undefined
  const confirmation =
    pending && deployment
      ? confirmationFor(pending, def, { namespace, name: deployment }, { lastLoadSeconds: s?.lastLoadSeconds, inFlight })
      : undefined

  const open = (a: ActionKind) => {
    setTyped('')
    setReason('')
    setPending(a)
  }

  const run = async (a: ActionKind) => {
    if (!deployment) return
    const why = reason
    setPending(undefined)
    setBusy(true)
    const what = t('inf.done', { service: t(def.label), action: t(LABEL[a]).toLowerCase() })
    try {
      if (a === 'restart') await frame.workloads.restart('Deployment', namespace, deployment)
      else await frame.workloads.scale('Deployment', namespace, deployment, replicasFor(def, a), a === 'stop' ? why : undefined)
      toast.success(what)
      onChanged()
    } catch (e) {
      // A 403 here means the probe was wrong or the grant changed since: the
      // button goes grey with the reason instead of failing the same way twice.
      const p = permissionFromError(e, a === 'restart' ? 'patch deployments' : 'patch deployments/scale', namespace)
      if (p.state === 'denied') updatePerms(a === 'restart' ? { patch: p } : { scale: p })
      toast.error(t('inf.failed', { what }), { description: e instanceof Error ? e.message : String(e) })
    } finally {
      setBusy(false)
    }
  }

  const amount = (n: number | undefined, unit: MessageKey) =>
    n === undefined ? t('mgr.unmeasured') : `${formatAmount(n, locale)} ${t(unit)}`
  // Strata has no Prometheus: its load is what the manager read and put in the FrameService's status.
  const load = view.engine === 'strata' ? engineLoad((instance ?? view.added ?? view.other)?.status?.metrics, now) : undefined
  const gpuText = load?.gpu
    ? `${formatAmount(load.gpu.usedGiB, locale)} / ${formatAmount(load.gpu.totalGiB, locale)} ${t('mgr.unit.gib')}`
    : def.gpu ? amount(gpuGiB, 'mgr.unit.gib') : t('mgr.noGpu')
  const q = load?.queue
  const queueText = !q ? t('mgr.unmeasured')
    : q.parallel === undefined ? t('mgr.queue.noSlots', { running: q.running, queued: q.queued })
    : t('mgr.queue', { running: q.running, parallel: q.parallel, queued: q.queued })
  const offers = s && deployment && !view.added && !view.other ? actionsFor(s, perms) : []
  const button = (o: ActionOffer) => {
    const Icon = ICON[o.kind]
    return (
      <Button
        key={o.kind}
        variant="outline"
        className={`min-h-11 ${o.kind === 'stop' ? 'text-destructive' : ''}`}
        disabled={!o.enabled || busy || stale}
        title={o.why && tm(o.why)}
        onClick={() => open(o.kind)}
      >
        <Icon size={16} />
        {t(LABEL[o.kind])}
      </Button>
    )
  }
  const noTune =
    !deployment || def.engine !== 'llamacpp' || view.engine === 'strata' || view.other ? undefined
    : !instance ? t('mgr.noInstance')
    : !admin ? t('mgr.adminOnly')
    : s?.desired === 0 && !view.added ? t('mgr.startFirst')
    : undefined
  const canTune = !!instance && admin && (s?.desired !== 0 || !!view.added)
  const refusals = [...new Set([...(noTune ? [noTune] : []), ...offers.flatMap((o) => (o.why ? [tm(o.why)] : []))])]
  const added = view.added
  const ro = (added ?? instance)?.status?.rollout
  const stopped = !!added && s?.desired === 0
  const [deleting, setDeleting] = useState(false)
  const act = async (what: Promise<unknown>) => {
    setBusy(true)
    try {
      await what
      onChanged()
    } catch (e) {
      toast.error(t('mgr.prog.refused'), { description: e instanceof Error ? e.message : String(e) })
    } finally {
      setBusy(false)
    }
  }
  // An added instance shows it under its address.
  const blocked = added ? undefined : blockedBy(instance ?? view.other)
  const notice: MessageKey | undefined =
    stopped ? 'mgr.added.stopped' : added ? undefined : ro?.trying ? 'mgr.notice.trying' : ro?.failed ? 'mgr.notice.failed' : ro?.pending ? 'mgr.notice.pending' : undefined

  return (
    <article className="rounded-lg border bg-card p-4">
      <div className="flex items-center justify-between gap-2.5">
        <h3 className="min-w-0 text-[1.06rem] font-bold leading-snug [overflow-wrap:anywhere]">{added ? addedTitle(view.model, added.metadata.name) : (view.model ?? t(def.label))}</h3>
        {s && (
          <span className={`flex items-center gap-1.5 whitespace-nowrap text-sm font-semibold ${POD_LABEL[s.pod].tone}`}>
            <span className="size-2 rounded-full bg-current" />
            {t(POD_LABEL[s.pod].text)}
          </span>
        )}
      </div>
      <p className="text-sm text-muted-foreground">{t('mgr.use', { use: t(def.label), engine: ENGINES[view.engine ?? def.engine] })}</p>
      {view.vision && def.role !== 'vision' && <Badge variant="outline" className="mt-1">{t('inf.svc.vision')}</Badge>}

      <dl className="my-3.5 grid grid-cols-3 gap-2 tabular-nums">
        {(
          [
            ['mgr.gpuShort', view.engine === 'strata' ? gpuText : def.gpu ? amount(gpuGiB, 'mgr.unit.gib') : t('mgr.noGpu')],
            ['mgr.memory', amount(view.use?.memGiB, 'mgr.unit.gib')],
            ['mgr.cpu', amount(view.use?.cpu, 'mgr.unit.threads')],
          ] as [MessageKey, string][]
        ).map(([label, value]) => (
          <div key={label}>
            <dt className="text-[0.8125rem] text-muted-foreground">{t(label)}</dt>
            <dd className="font-semibold">{value}</dd>
          </div>
        ))}
        {view.engine === 'strata' && (
          <div className="col-span-3">
            <dt className="text-[0.8125rem] text-muted-foreground">{t('mgr.queueLabel')}</dt>
            <dd className="font-semibold">{queueText}</dd>
          </div>
        )}
      </dl>

      {view.unresolved && <p className="text-sm text-muted-foreground">{tm(view.unresolved)}</p>}
      {view.error && <p className="text-sm text-destructive">{view.error}</p>}
      {added && <AddedAddress instance={added} />}
      {blocked && (
        <p className="mb-2.5 flex gap-1 text-sm text-warning [overflow-wrap:anywhere]" role="status">
          <Warning size={16} className="mt-0.5 shrink-0" />
          {blocked}
        </p>
      )}
      {notice && <p className="mb-2.5 text-sm text-warning" role="status">{t(notice)}</p>}
      <div className="flex flex-wrap gap-2.5">
        {deployment && def.engine === 'llamacpp' && view.engine !== 'strata' && !view.other && (
          <>
            <Button variant="secondary" className="min-h-11" disabled={!canTune || stale} onClick={() => onOpen('tune')}>
              {t('mgr.tune')}
            </Button>
            {def.role === 'chat' && (
              <Button variant="outline" className="min-h-11" disabled={!canTune || stale} onClick={() => onOpen('search')}>
                {t('mgr.change')}
              </Button>
            )}
          </>
        )}
        {added && admin && (
          <>
            {stopped && ro?.pending && (
              <Button variant="outline" className="min-h-11" disabled={busy || stale} onClick={() => void act(frame.inference.patch(added, { acceptChanges: ro.pending!.code }))}>
                {t('mgr.added.retry')}
              </Button>
            )}
            <Button variant="outline" className="min-h-11 text-destructive" disabled={busy || stale} onClick={() => setDeleting(true)}>
              {t('mgr.added.delete')}
            </Button>
          </>
        )}
        {offers.filter((o) => o.kind !== 'restart').map(button)}
      </div>
      {refusals.map((r) => (
        <p key={r} className="mt-2 text-sm text-muted-foreground">{r}</p>
      ))}

      {s && deployment && (
        <details className="mt-3 border-t pt-2 text-sm">
          <summary className="flex min-h-11 cursor-pointer items-center font-semibold">{t('mgr.more')}</summary>
          <div className="space-y-2">
            {offers.filter((o) => o.kind === 'restart').map(button)}
            <ul className="space-y-0.5 font-mono text-xs text-muted-foreground [overflow-wrap:anywhere]">
              <li>{namespace}/{deployment}</li>
              <li>{t('inf.status', { pod: t(POD_LABEL[s.pod].text), ready: s.ready, desired: s.desired })}</li>
              {view.contextSize !== undefined && <li>{t('inf.ctx', { n: view.contextSize })}</li>}
              {view.slots !== undefined && <li>{t('inf.slots', { n: view.slots })}</li>}
              {s.podStartedAt && <li>{t('inf.podSince', { when: new Date(s.podStartedAt).toLocaleString(locale) })}</li>}
              {s.lastLoadSeconds !== undefined && <li>{t('inf.lastLoad', { dur: tm(formatDuration(s.lastLoadSeconds)) })}</li>}
              <li>{t('inf.lastRestart', { when: s.lastRestart ? new Date(s.lastRestart).toLocaleString(locale) : t('inf.noRestart') })}</li>
              {lastTask && <li>{t('inf.lastAction', { action: lastTask.action, user: lastTask.user, phase: phaseText('task', lastTask.phase) })}</li>}
            </ul>
            <p className="flex gap-1 text-xs text-warning">
              <Warning size={14} className="mt-px shrink-0" />
              {applyWarning(s).map(tm).join(' ')}
            </p>
          </div>
        </details>
      )}

      {added && (
        <AlertDialog open={deleting} onOpenChange={setDeleting}>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle className="[overflow-wrap:anywhere]">{t('mgr.added.deleteTitle', { name: addedTitle(view.model, added.metadata.name) })}</AlertDialogTitle>
              <AlertDialogDescription>{t('mgr.added.deleteText')}</AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel>{t('common.cancel')}</AlertDialogCancel>
              <AlertDialogAction disabled={stale} onClick={() => void act(frame.inference.remove(added))}>{t('mgr.added.delete')}</AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      )}

      <AlertDialog open={!!confirmation} onOpenChange={(o) => !o && setPending(undefined)}>
        {confirmation && pending && (
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>{tm(confirmation.title)}</AlertDialogTitle>
              <AlertDialogDescription className="space-y-2">
                <span className="block">{confirmation.effect.map(tm).join(' ')}</span>
                <span className="block font-semibold">{tm(confirmation.outage)}</span>
                {pending === 'stop' && s && <span className="block">{applyWarning(s).map(tm).join(' ')}</span>}
              </AlertDialogDescription>
            </AlertDialogHeader>
            {confirmation.typeToConfirm !== undefined && (
              <Input
                value={typed}
                onChange={(e) => setTyped(e.target.value)}
                placeholder={t('inf.typePlaceholder', { name: confirmation.typeToConfirm })}
                aria-label={t('inf.serviceName')}
                className="text-xs"
              />
            )}
            {confirmation.requireReason && deployment && (
              <div className="space-y-1">
                <Textarea
                  value={reason}
                  maxLength={reasonMaxLength(namespace, deployment, MAX_ACTION_LENGTH)}
                  onChange={(e) => setReason(e.target.value)}
                  placeholder={t('inf.reasonPlaceholder')}
                  aria-label={t('inf.reasonAria')}
                  className="text-xs"
                />
                <p className="text-xs text-muted-foreground">
                  {t('inf.reasonRecorded', {
                    n: reason.length,
                    max: reasonMaxLength(namespace, deployment, MAX_ACTION_LENGTH),
                    text: sanitizeReason(reason) || t('inf.reasonEmpty'),
                  })}
                </p>
              </div>
            )}
            <AlertDialogFooter>
              <AlertDialogCancel>{t('common.cancel')}</AlertDialogCancel>
              <AlertDialogAction
                disabled={stale || !canConfirm(confirmation, typed, reason)}
                onClick={() => canConfirm(confirmation, typed, reason) && void run(pending)}
              >
                {tm(confirmation.confirmLabel)}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        )}
      </AlertDialog>
    </article>
  )
}

/** How to use a model nobody uses yet. */
function AddedAddress({ instance: i }: { instance: InferenceInstanceCR }) {
  const { t } = useI18n()
  const { name, namespace } = i.metadata
  const ready = i.status?.conditions?.find((c) => c.type === 'Ready')
  return (
    <div className="mb-2.5 space-y-1 text-sm text-muted-foreground">
      <p>{t('mgr.add.unused')}</p>
      <dl className="grid grid-cols-[auto_1fr] gap-x-2.5 [overflow-wrap:anywhere]">
        {(
          [
            ['mgr.added.address', `http://${name}.${namespace}.svc.cluster.local:8080/v1`],
            ['mgr.added.alias', name],
            ['mgr.added.key', `${namespace}/${name}-inference-key`],
          ] as [MessageKey, string][]
        ).map(([label, value]) => (
          <Fragment key={label}>
            <dt>{t(label)}</dt>
            <dd className="font-mono text-xs leading-5 text-foreground">{value}</dd>
          </Fragment>
        ))}
      </dl>
      {ready?.status === 'False' && ready.message && (
        <details>
          <summary className="flex min-h-11 cursor-pointer items-center font-semibold">{t('mgr.details')}</summary>
          <p className="text-xs [overflow-wrap:anywhere]">{ready.message}</p>
        </details>
      )}
    </div>
  )
}
