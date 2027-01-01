import { useState } from 'react'
import { NetNode, createHearthrackClient } from '@/lib/hearthrack-sdk'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Progress } from '@/components/ui/progress'
import { isStaleRead, useLiveResource, type LiveState } from '@/hooks/useLiveResource'
import { useNavigation } from '@/hooks/useNavigation'
import { useNow } from '@/hooks/useNow'
import { LiveStates, StaleNotice } from '@/components/LiveStates'
import { PageHeader } from '@/components/Primitives'
import { useI18n } from '@/i18n/context'
import { fixed, type Message } from '@/i18n'
import { collectFindings, type Finding } from '@/lib/findings'
import type { Machine } from '@/lib/machines'
import { percentLabel, rankLinks, rateLabel } from '@/lib/network-bottlenecks'
import { speedLabel, type NetworkExpectations } from '@/lib/network-health'
import { checkVerdicts, NETWORK_CHECKS } from '@/lib/storage-health'
import { config } from '@/lib/hearthrack-config'
import { cn } from '@/lib/utils'
import { useListWindow } from '@/components/ListWindow'
import {
  bondBalance,
  bondMembership,
  bondModes,
  countedInterfaces,
  heaviestLinks,
  key,
  last,
  nodeHealth,
  promStatus,
  sumSeries,
  trafficStep,
  type IfaceSeries,
  type NetIface,
  type PodLoad,
  type PromStatus,
} from '@/lib/network-interfaces'

const hearthrack = createHearthrackClient()

const PERIODS = [1, 24, 168] as const
type Period = (typeof PERIODS)[number]

const pct = (p: number) => `${fixed(p, p < 10 ? 1 : 0)}\u00a0%`
const rate = (v: number | null | undefined) => (v == null ? '—' : rateLabel(v))
const perMin = (v: number | null | undefined) => (v == null ? '—' : fixed(v, v > 0 && v < 10 ? 1 : 0))

/** One node as the screen reads it: its interfaces, who is in which bond, and what its totals count. */
interface NodeView extends NetNode {
  members: Map<string, string> | null
  /** Bond → mode, from the agent. */
  modes: Map<string, string>
  counted: string[]
  partial: boolean
  health: { losses: boolean; healthy: boolean }
}

/** The reads the overview and the Interfaces tab share. */
function useNetwork() {
  // node-exporter metrics (Prometheus, else each exporter), not a Kubernetes object — nothing to watch.
  const net = useLiveResource<NetNode[]>(() => hearthrack.cluster.network(), [], [], 30_000)
  const machines = useLiveResource<Machine[]>(() => hearthrack.machines.list(), [], [hearthrack.machines.watchPath()], 30_000)
  const traffic = useLiveResource<Map<string, IfaceSeries> | null>(() => hearthrack.cluster.networkTraffic(1), [], [], 30_000)
  const now = useNow(60_000)
  const machineList = machines.state.phase === 'ready' ? machines.state.data : null
  const nodes = net.state.phase === 'ready' ? net.state.data : []
  const prom = promStatus(traffic.state, nodes)
  const series = prom === 'ok' && traffic.state.phase === 'ready' ? traffic.state.data : null
  const views: NodeView[] = nodes.map((n) => {
    const machine = machineList?.find((m) => (m.nodeRef || m.name) === n.node)
    const members = bondMembership(n.ifaces, machine)
    const { devices, partial } = countedInterfaces(n.ifaces, members)
    // The controller's network checks on this node: unknown without its machine, or while the machines are unread or stale.
    // Quiet only when every check was assessed and said so: unknown is not quiet.
    const verdicts = !machine || isStaleRead(machines.state) ? null : checkVerdicts(machine, NETWORK_CHECKS)
    const alert = !verdicts ? null : verdicts.some((c) => c.word.startsWith('alert')) ? true : verdicts.every((c) => c.word === 'ok') ? false : null
    const health = nodeHealth(n, series, alert, now)
    if (isStaleRead(traffic.state)) health.healthy = false
    return { ...n, members, modes: bondModes(machine), counted: devices, partial, health }
  })
  const sources: Message[] = []
  if (prom === 'down') sources.push({ key: 'net.src.noProm' })
  else if (prom === 'unmatched') sources.push({ key: 'net.src.promNoMatch' })
  if (machines.state.phase === 'error') sources.push({ key: 'net.src.noAgent' })
  return { net, machines, machineList, traffic, views, series, prom, sources }
}

/** Réseau · Vue d'ensemble. */
export function NetworkView() {
  const { t, tn } = useI18n()
  const { net, machines, machineList, traffic, views, series, prom, sources } = useNetwork()
  const { navigate } = useNavigation()
  const policy = useLiveResource<NetworkExpectations>(
    () => hearthrack.networkHealthPolicy.get(),
    [],
    [hearthrack.networkHealthPolicy.watchPath()],
  )
  const expectations = policy.state.phase === 'ready' ? policy.state.data : null
  const now = useNow(60_000)

  // The same judgement as the top bar's, so the two cannot disagree.
  const findings = machineList ? collectFindings({ machines: machineList }, now).filter((f) => f.screen === 'network') : []
  const rows = useSeeRows({ views, series, findings, sources, expectations })
  const summary =
    net.state.phase !== 'ready' ? null : rows.length > 0 ? (
      <span className="text-warning">{tn('net.verdict.issues', rows.length)}</span>
    ) : (
      <span className="text-muted-foreground">{t('net.verdict.none')}</span>
    )

  return (
    <div className="space-y-6">
      <PageHeader state={net.state} onReload={net.reload} summary={summary} />
      <LiveStates state={net.state} emptyLabel={t('net.empty')} technical="node-exporter" />
      {net.state.phase === 'ready' && (
        <>
          <ToSee rows={rows} />
          <StaleNotice state={traffic.state} label="Prometheus" />
          <StaleNotice state={machines.state} label="HearthMachine" />
          <StaleNotice state={policy.state} label="NetworkHealthPolicy" />
          <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-4">
            {views.map((v) => (
              <NodeCard key={v.node} view={v} series={series} />
            ))}
          </div>
          <HeavyPoints
            views={views}
            series1h={series}
            prom1h={prom}
            machines={machineList}
            saturated={expectations?.linkSaturatedPercent}
          />
          <InterfacesCard views={views} series={series} />
          <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
            <ExpectedSummary
              views={views}
              machines={machineList}
              expectations={expectations}
              onEdit={() => navigate('network', 'network-links')}
            />
            <ClusterNetworkCard views={views} series={series} />
          </div>
          <Card>
            <CardHeader>
              <CardTitle className="text-base">{t('net.unseen.title')}</CardTitle>
            </CardHeader>
            <CardContent className="text-sm text-muted-foreground">{t('net.unseen.body')}</CardContent>
          </Card>
        </>
      )}
    </div>
  )
}

/** Réseau · Interfaces. */
export function NetworkInterfacesView() {
  const { t, tm } = useI18n()
  const { net, machines, machineList, traffic, views, series, sources } = useNetwork()
  return (
    <div className="space-y-6">
      <PageHeader state={net.state} onReload={net.reload} />
      <LiveStates state={net.state} emptyLabel={t('net.empty')} technical="node-exporter" />
      {[...views.filter((v) => v.unread).map((v): Message => ({ key: 'net.note.unread', params: { node: v.node } })), ...sources].map((m) => (
        <p key={tm(m)} className="text-xs text-warning">
          {tm(m)}
        </p>
      ))}
      <StaleNotice state={traffic.state} label="Prometheus" />
      <StaleNotice state={machines.state} label="HearthMachine" />
      {net.state.phase === 'ready' && (
        <>
          <InterfacesCard views={views} series={series} />
          <ClusterNetworkCard views={views} series={series} />
        </>
      )}
      {machineList && <AgentLinksCard machines={machineList} />}
    </div>
  )
}

interface SeeRow {
  id: string
  tone: 'warning' | 'destructive' | 'muted'
  badge: string
  text: string
  link?: [string, () => void]
}

/** What « À voir » lists: the network checks the top bar also counts, what this page observes, and the sources it could not read. */
function useSeeRows({
  views,
  series,
  findings,
  sources,
  expectations,
}: {
  views: NodeView[]
  series: Map<string, IfaceSeries> | null
  findings: Finding[]
  sources: Message[]
  expectations: NetworkExpectations | null
}): SeeRow[] {
  const { t, tm } = useI18n()
  const { navigate } = useNavigation()
  const toLinks: [string, () => void] = [t('net.see.toLinks'), () => navigate('network', 'network-links')]
  const toIfaces: [string, () => void] = [t('net.see.toIface'), () => navigate('network', 'network-interfaces')]
  const declared = (node: string, device: string) => !!expectations?.links.some((l) => l.node === node && l.interface === device)
  const text = (m: string | Message) => (typeof m === 'string' ? m : tm(m))
  const rows: SeeRow[] = findings.map((f) => ({
    id: f.key,
    tone: f.tone === 'destructive' ? 'destructive' : 'warning',
    badge: t('net.see.check'),
    text: [text(f.label), text(f.detail)].filter(Boolean).join(' · '),
    link: toLinks,
  }))
  for (const v of views) {
    if (v.unread) rows.push({ id: `unread-${v.node}`, tone: 'warning', badge: t('net.see.source'), text: t('net.note.unread', { node: v.node }) })
    else if (!v.ifaces.some((i) => i.kind !== 'virtual'))
      rows.push({ id: `none-${v.node}`, tone: 'warning', badge: t('net.see.source'), text: t('net.note.noIfaces', { node: v.node }) })
    for (const i of v.ifaces) {
      if (i.kind === 'virtual') continue
      const id = `${v.node} / ${i.device}`
      if (i.up === false) {
        rows.push({
          id: `down-${id}`,
          tone: 'muted',
          badge: t('net.see.observed'),
          text: t(declared(v.node, i.device) ? 'net.see.downDeclared' : 'net.see.down', { iface: id }),
          link: toLinks,
        })
      }
      const s = series?.get(key(v.node, i.device))
      const errs = last(s?.errs)
      const drops = last(s?.drops)
      if ((errs ?? 0) > 0 || (drops ?? 0) > 0) {
        rows.push({
          id: `bad-${id}`,
          tone: 'muted',
          badge: t('net.see.observed'),
          text: t('net.see.errors', { iface: id, errs: perMin(errs), drops: perMin(drops) }),
          link: toIfaces,
        })
      }
    }
  }
  for (const m of sources) rows.push({ id: m.key, tone: 'warning', badge: t('net.see.source'), text: tm(m) })
  return rows
}

function ToSee({ rows }: { rows: SeeRow[] }) {
  const { t } = useI18n()
  if (rows.length === 0) return null
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">{t('net.see.title')}</CardTitle>
      </CardHeader>
      <CardContent className="divide-y divide-border">
        {rows.map((r) => (
          <div key={r.id} className="flex flex-wrap items-center gap-x-3 gap-y-1 py-2 text-sm">
            <Badge
              variant="outline"
              className={cn(
                'text-xs',
                r.tone === 'destructive'
                  ? 'text-destructive border-destructive/40'
                  : r.tone === 'warning'
                    ? 'text-warning border-warning/40'
                    : 'text-muted-foreground',
              )}
            >
              {r.badge}
            </Badge>
            <span className="flex-1 min-w-0">{r.text}</span>
            {r.link && (
              <Button variant="link" size="sm" className="h-auto p-0 text-xs" onClick={r.link[1]}>
                {r.link[0]}
              </Button>
            )}
          </div>
        ))}
      </CardContent>
    </Card>
  )
}

/** Two series on one scale: received solid, sent dashed. */
function DualSpark({ rx, tx }: { rx: Array<[number, number]>; tx: Array<[number, number]> }) {
  if (rx.length < 2 && tx.length < 2) return null
  const max = Math.max(...[...rx, ...tx].map(([, v]) => v), 1)
  const w = 300
  const h = 40
  const path = (s: Array<[number, number]>) =>
    s
      .map(([, v], i) => `${i ? 'L' : 'M'}${((i / Math.max(1, s.length - 1)) * w).toFixed(1)},${(h - 1 - (v / max) * (h - 2)).toFixed(1)}`)
      .join(' ')
  return (
    <svg viewBox={`0 0 ${w} ${h}`} className="w-full h-10" preserveAspectRatio="none" aria-hidden="true">
      <path d={path(rx)} fill="none" className="stroke-foreground" strokeWidth="1.5" />
      <path d={path(tx)} fill="none" className="stroke-muted-foreground" strokeWidth="1.5" strokeDasharray="4 3" />
    </svg>
  )
}

function NodeCard({ view, series }: { view: NodeView; series: Map<string, IfaceSeries> | null }) {
  const { t, tn } = useI18n()
  const ports = view.ifaces.filter((i) => i.kind === 'physical')
  const down = view.ifaces.filter((i) => i.kind !== 'virtual' && i.up === false).length
  const of = (d: string) => series?.get(key(view.node, d))
  const rx = sumSeries(view.counted.map((d) => of(d)?.rx))
  const tx = sumSeries(view.counted.map((d) => of(d)?.tx))
  const { losses: bad, healthy } = view.health
  // A sum missing one of its interfaces is not the node's total: a dash and why.
  const noSeries = series ? view.counted.filter((d) => !of(d)?.rx?.length || !of(d)?.tx?.length) : []
  // Only the bonds count when their members are unknown: say the figure is partial.
  const shown = (v: number | null) => (v !== null && view.partial ? `${rateLabel(v)} ${t('net.card.partialMark')}` : rate(v))
  return (
    <Card>
      <CardHeader className="space-y-2">
        <div className="flex items-baseline justify-between gap-2">
          <CardTitle className="font-mono text-base">{view.node}</CardTitle>
          <span className="text-xs text-muted-foreground">{tn('net.card.ports', ports.length)}</span>
        </div>
        <div className="flex flex-wrap gap-2">
          {view.ifaces
            .filter((i) => i.kind === 'bond')
            .map((b) => (
              <Badge key={b.device} variant="outline" className="text-xs">
                {t('net.card.bond', {
                  name: b.device,
                  members: b.bondMembers ?? '?',
                  speed: b.speedMbps ? speedLabel(b.speedMbps) : '—',
                })}
              </Badge>
            ))}
          {down > 0 && (
            <Badge variant="outline" className="text-xs text-warning border-warning/40">
              {tn('net.card.down', down)}
            </Badge>
          )}
          {bad && (
            <Badge variant="outline" className="text-xs text-warning border-warning/40">
              {t('net.card.losses')}
            </Badge>
          )}
          {healthy && (
            <Badge variant="outline" className="text-xs text-accent border-accent/40">
              {t('net.card.healthy')}
            </Badge>
          )}
        </div>
      </CardHeader>
      <CardContent className="space-y-2">
        {view.unread ? (
          <p className="text-xs text-warning">{t('net.note.unread', { node: view.node })}</p>
        ) : !view.ifaces.some((i) => i.kind !== 'virtual') ? (
          <p className="text-xs text-warning">{t('net.note.noIfaces', { node: view.node })}</p>
        ) : (
          <>
            <div className="flex flex-wrap gap-x-4 text-xs">
              <span>— {t('net.card.rx', { rate: shown(last(rx)) })}</span>
              <span className="text-muted-foreground">┄ {t('net.card.tx', { rate: shown(last(tx)) })}</span>
            </div>
            <DualSpark rx={rx} tx={tx} />
            {noSeries.length > 0 && <p className="text-xs text-muted-foreground">{t('net.card.noSeries', { list: noSeries.join(', ') })}</p>}
            {view.partial && <p className="text-xs text-muted-foreground">{t('net.note.partial')}</p>}
          </>
        )}
      </CardContent>
    </Card>
  )
}

// The wide reads cost Prometheus the most and change slowly: every 5 minutes, and not while the tab is hidden.
const WIDE_POLL_MS = 300_000

function HeavyPoints({
  views,
  series1h,
  prom1h,
  machines,
  saturated,
}: {
  views: NodeView[]
  series1h: Map<string, IfaceSeries> | null
  prom1h: PromStatus
  machines: Machine[] | null
  saturated: number | undefined
}) {
  const { t, locale } = useI18n()
  const now = useNow()
  const [period, setPeriod] = useState<Period>(1)
  const [podsNow, setPodsNow] = useState(false)
  const wide = useLiveResource<Map<string, IfaceSeries> | null>(
    () => (period === 1 ? Promise.resolve(null) : hearthrack.cluster.networkTraffic(period)),
    [period],
    [],
    WIDE_POLL_MS,
    true,
  )
  const avg = useLiveResource(() => hearthrack.cluster.networkAverages(period), [period], [], WIDE_POLL_MS, true)
  // The pods moving the most right now, over 5 minutes: what an hour's average can hide.
  const nowPods = period === 1 && podsNow
  const recent = useLiveResource(() => (nowPods ? hearthrack.cluster.networkPods('5m') : Promise.resolve(null)), [nowPods], [], 30_000, true)
  const status = period === 1 ? prom1h : promStatus(wide.state, views)
  const series = period === 1 ? series1h : status === 'ok' && wide.state.phase === 'ready' ? wide.state.data : null
  const links = series ? heaviestLinks(views, series).slice(0, 5) : null
  const agentLinks = !series && machines ? rankLinks(machines, now).slice(0, 5) : []
  const averages = avg.state.phase === 'ready' ? avg.state.data : null
  const balance = averages ? bondBalance(views, averages.ifaces).filter((b) => b.uneven) : []
  const firstPoint = series ? Math.min(...[...series.values()].flatMap((s) => (s.rx ?? []).map(([ts]) => ts))) : Infinity
  // Prometheus keeps less than the period asked: say from when the figures run.
  const shortHistory = Number.isFinite(firstPoint) && firstPoint - (now - period * 3_600_000) > 15 * 60_000
  const when = (ts: number) =>
    new Date(ts).toLocaleString(locale, period > 24 ? { weekday: 'short', hour: '2-digit', minute: '2-digit' } : { hour: '2-digit', minute: '2-digit' })
  const loadingLinks = status === 'loading'
  const podsRead = nowPods ? recent.state : avg.state
  const podsData = podsRead.phase === 'ready' ? podsRead.data : null

  return (
    <section className="space-y-3" aria-labelledby="net-heavy">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 id="net-heavy" className="text-base font-semibold">
          {t('net.heavy.title')}
        </h2>
        <div className="flex gap-1" role="group" aria-label={t('net.heavy.period')}>
          {PERIODS.map((p) => (
            <Button key={p} size="sm" variant={p === period ? 'secondary' : 'outline'} aria-pressed={p === period} onClick={() => setPeriod(p)}>
              {t(`net.period.${p}`)}
            </Button>
          ))}
        </div>
      </div>
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
        <Card>
          <CardHeader className="space-y-1">
            <CardTitle className="text-base">{t('net.heavy.links')}</CardTitle>
            <p className="text-xs text-muted-foreground">
              {series || loadingLinks
                ? t('net.heavy.linksHint')
                : t(status === 'unmatched' ? 'net.heavy.linksAgentHintNoMatch' : 'net.heavy.linksAgentHint')}
            </p>
          </CardHeader>
          <CardContent className="space-y-3">
            {period !== 1 && <StaleNotice state={wide.state} label="Prometheus" />}
            {nowPods && <StaleNotice state={avg.state} label="Prometheus" />}
            {loadingLinks && <p className="text-xs text-muted-foreground">{t('live.loading')}</p>}
            {links?.map((l) => (
              <div key={`${l.node}/${l.device}`} className="space-y-1">
                <div className="flex justify-between gap-2 text-xs">
                  <span>
                    <span className="font-mono">
                      {l.node} / {l.device}
                    </span>{' '}
                    <span className="text-muted-foreground">
                      {period === 1
                        ? t('net.heavy.peakAt', { at: when(l.at), rate: rateLabel(l.bytesPerSecond) })
                        : t('net.heavy.peakBetween', { from: when(l.at - trafficStep(period) * 1000), to: when(l.at), rate: rateLabel(l.bytesPerSecond) })}
                    </span>
                  </span>
                  <span className={saturated !== undefined && l.percent >= saturated ? 'text-destructive' : ''}>{pct(l.percent)}</span>
                </div>
                <Progress value={Math.min(100, l.percent)} className="h-2" />
              </div>
            ))}
            {links && links.length === 0 && <p className="text-xs text-muted-foreground">{t('net.heavy.noSpeed')}</p>}
            {!series &&
              !loadingLinks &&
              agentLinks.map((r) => (
                <div key={`${r.node}/${r.name}`} className={cn('space-y-1', r.stale && 'text-muted-foreground')}>
                  <div className="flex justify-between gap-2 text-xs">
                    <span>
                      <span className="font-mono">
                        {r.node} / {r.name}
                      </span>{' '}
                      <span className="text-muted-foreground">
                        {t('net.heavy.agentRow', {
                          now: r.traffic.utilizationPercent === undefined ? '—' : pct(r.traffic.utilizationPercent),
                          sustained: r.traffic.sustainedUtilizationPercent === undefined ? '—' : pct(r.traffic.sustainedUtilizationPercent),
                          rx: rateLabel(r.traffic.rxBytesPerSecond),
                          tx: rateLabel(r.traffic.txBytesPerSecond),
                        })}
                      </span>
                      {r.stale && <span className="text-warning"> {t('net.heavy.silent')}</span>}
                    </span>
                    <span>{r.traffic.peakUtilizationPercent === undefined ? '—' : pct(r.traffic.peakUtilizationPercent)}</span>
                  </div>
                  <Progress value={Math.min(100, r.traffic.peakUtilizationPercent ?? 0)} className="h-2" />
                </div>
              ))}
            {!series && !loadingLinks && agentLinks.length === 0 && <p className="text-xs text-muted-foreground">{t('net.heavy.noLinks')}</p>}
            {balance.map((b) => (
              <p key={`${b.node}/${b.bond}`} className="text-xs">
                <Badge variant="outline" className="text-xs text-warning border-warning/40 mr-2">
                  {t('net.heavy.imbalance')}
                </Badge>
                {t('net.heavy.imbalanceText', { node: b.node, port: b.top, share: pct(b.share * 100), count: b.members, bond: b.bond })}
              </p>
            ))}
            {shortHistory && <p className="text-xs text-muted-foreground">{t('net.heavy.covered', { since: when(firstPoint) })}</p>}
          </CardContent>
        </Card>
        <PodsCard
          pods={podsData?.pods?.slice(0, 5) ?? null}
          answered={podsData !== null}
          state={podsRead}
          now={period === 1 ? podsNow : null}
          onNow={setPodsNow}
        />
      </div>
    </section>
  )
}

function PodsCard({
  pods,
  answered,
  state,
  now,
  onNow,
}: {
  pods: PodLoad[] | null
  answered: boolean
  state: LiveState<unknown>
  /** Over the last 5 minutes rather than the period; null when the period offers no choice. */
  now: boolean | null
  onNow: (now: boolean) => void
}) {
  const { t } = useI18n()
  const top = pods?.[0] ? pods[0].rxBytesPerSecond + pods[0].txBytesPerSecond : 0
  return (
    <Card>
      <CardHeader className="space-y-1">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <CardTitle className="text-base">{t('net.pods.title')}</CardTitle>
          {now !== null && (
            <div className="flex gap-1" role="group" aria-label={t('net.pods.window')}>
              {([false, true] as const).map((w) => (
                <Button key={String(w)} size="sm" variant={w === now ? 'secondary' : 'outline'} aria-pressed={w === now} onClick={() => onNow(w)}>
                  {t(w ? 'net.pods.now' : 'net.pods.period')}
                </Button>
              ))}
            </div>
          )}
        </div>
        <p className="text-xs text-muted-foreground">{t(now ? 'net.pods.hintNow' : 'net.pods.hint')}</p>
      </CardHeader>
      <CardContent className="space-y-3">
        <StaleNotice state={state} label="Prometheus" />
        {state.phase === 'loading' ? (
          <p className="text-xs text-muted-foreground">{t('live.loading')}</p>
        ) : !answered ? (
          <p className="text-xs text-warning">{t('net.src.noProm')}</p>
        ) : pods === null ? (
          <p className="text-xs text-warning">{t('net.pods.unread')}</p>
        ) : pods.length === 0 ? (
          <p className="text-xs text-muted-foreground">{t('net.pods.none')}</p>
        ) : (
          pods.map((p) => {
            const total = p.rxBytesPerSecond + p.txBytesPerSecond
            return (
              <div key={`${p.namespace}/${p.pod}`} className="space-y-1">
                <div className="flex justify-between gap-2 text-xs">
                  <span className="min-w-0">
                    <span className="font-mono break-all">{p.pod}</span>{' '}
                    <span className="text-muted-foreground">
                      {[p.namespace, p.node].filter(Boolean).join(' · ')} ·{' '}
                      {t('net.pods.split', { rx: rateLabel(p.rxBytesPerSecond), tx: rateLabel(p.txBytesPerSecond) })}
                    </span>
                  </span>
                  <span className="whitespace-nowrap">{rateLabel(total)}</span>
                </div>
                <Progress value={top ? (total / top) * 100 : 0} className="h-2" />
              </div>
            )
          })
        )}
        <p className="text-xs text-muted-foreground">{t('net.pods.hostNetwork')}</p>
      </CardContent>
    </Card>
  )
}

function StateCell({ up }: { up: boolean | null }) {
  const { t } = useI18n()
  if (up === null) return <span className="text-muted-foreground">—</span>
  return <span className={up ? 'text-accent' : 'text-destructive'}>● {up ? t('net.up') : t('net.down')}</span>
}

function InterfacesCard({ views, series }: { views: NodeView[]; series: Map<string, IfaceSeries> | null }) {
  const { t } = useI18n()
  // Folded by node, not by row, so a bond never loses its members. A bond or bond member
  // down puts its node first; a lone port down may just be unplugged, so it does not.
  const list = useListWindow(views, {
    label: 'list.filterNode',
    text: (v) => [v.node],
    rank: (v) => (v.ifaces.some((i) => i.up === false && (i.kind === 'bond' || !!v.members?.has(i.device))) ? 1 : 0),
  })
  const rows: Array<{ node: string; i: NetIface; member: boolean; first: boolean }> = []
  for (const v of list.rows) {
    const top = v.ifaces.filter((i) => i.kind === 'bond' || (i.kind === 'physical' && !v.members?.has(i.device)))
    top.forEach((i, n) => {
      rows.push({ node: v.node, i, member: false, first: n === 0 })
      if (i.kind === 'bond') {
        for (const m of v.ifaces.filter((x) => v.members?.get(x.device) === i.device)) rows.push({ node: v.node, i: m, member: true, first: false })
      }
    })
  }
  const partial = views.filter((v) => v.partial).map((v) => v.node)
  return (
    <Card>
      <CardHeader className="space-y-1">
        <CardTitle className="text-base">{t('net.ifaces.title')}</CardTitle>
        <p className="text-xs text-muted-foreground">{t('net.ifaces.hint')}</p>
      </CardHeader>
      <CardContent className="space-y-2">
        {partial.length > 0 && <p className="text-xs text-muted-foreground">{t('net.ifaces.membersUnknown', { list: partial.join(', ') })}</p>}
        {list.filter}
        <div className="overflow-x-auto">
          <table className="w-full text-xs">
            <thead className="text-left text-muted-foreground">
              <tr>
                {(['node', 'iface', 'state', 'speed', 'in', 'out', 'errors', 'drops', 'load'] as const).map((c) => (
                  <th key={c} className="pr-4 py-1 font-normal whitespace-nowrap">
                    {t(`net.col.${c}`)}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {rows.map(({ node, i, member, first }) => {
                const s = series?.get(key(node, i.device))
                const rx = last(s?.rx)
                const tx = last(s?.tx)
                const load = i.speedMbps && (rx !== null || tx !== null) ? (Math.max(rx ?? 0, tx ?? 0) * 8 * 100) / (i.speedMbps * 1e6) : null
                const errs = last(s?.errs)
                const drops = last(s?.drops)
                // Without a Prometheus rate, node-exporter's own counters since boot still say whether there were any.
                const boot = (a: number | null, b: number | null, perMinute: number | null) =>
                  perMinute !== null || a === null || b === null ? null : a + b
                const errsBoot = boot(i.rxErrs, i.txErrs, errs)
                const dropsBoot = boot(i.rxDrop, i.txDrop, drops)
                return (
                  <tr key={`${node}/${i.device}`} className={cn(first && 'border-t border-border')}>
                    <td className="pr-4 py-1 font-mono whitespace-nowrap">{first ? node : ''}</td>
                    <td className={cn('pr-4 font-mono whitespace-nowrap', member && 'pl-3 text-muted-foreground')}>
                      {member ? `└ ${i.device}` : i.device}
                    </td>
                    <td className="pr-4 whitespace-nowrap">
                      <StateCell up={i.up} />
                    </td>
                    <td className="pr-4 whitespace-nowrap">{i.speedMbps ? speedLabel(i.speedMbps) : '—'}</td>
                    <td className="pr-4 whitespace-nowrap">{rate(rx)}</td>
                    <td className="pr-4 whitespace-nowrap">{rate(tx)}</td>
                    <td className={cn('pr-4 whitespace-nowrap', ((errs ?? 0) > 0 || (errsBoot ?? 0) > 0) && 'text-warning')}>
                      {errsBoot === null ? perMin(errs) : t('net.ifaces.sinceBoot', { count: errsBoot })}
                    </td>
                    <td className={cn('pr-4 whitespace-nowrap', ((drops ?? 0) > 0 || (dropsBoot ?? 0) > 0) && 'text-warning')}>
                      {dropsBoot === null ? perMin(drops) : t('net.ifaces.sinceBoot', { count: dropsBoot })}
                    </td>
                    <td className="whitespace-nowrap">{load === null ? '—' : pct(load)}</td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
        {list.more}
        <p className="text-xs text-muted-foreground">{t('net.ifaces.foot')}</p>
      </CardContent>
    </Card>
  )
}

const VERDICT_TONE = { destructive: 'text-destructive', accent: 'text-accent', muted: 'text-muted-foreground' } as const

function ExpectedSummary({
  views,
  machines,
  expectations,
  onEdit,
}: {
  views: NodeView[]
  machines: Machine[] | null
  expectations: NetworkExpectations | null
  onEdit: () => void
}) {
  const { t } = useI18n()
  const verdictsOf = (v: NodeView) => {
    const machine = machines?.find((m) => (m.nodeRef || m.name) === v.node)
    return machine ? checkVerdicts(machine, NETWORK_CHECKS) : []
  }
  const list = useListWindow(views, {
    label: 'list.filterNode',
    text: (v) => [v.node],
    rank: (v) => (verdictsOf(v).some((c) => c.word.startsWith('alert')) ? 1 : 0),
  })
  return (
    <Card>
      <CardHeader className="space-y-1">
        <CardTitle className="text-base">{t('net.exp.title')}</CardTitle>
        <p className="text-xs text-muted-foreground">{t('net.expSum.hint')}</p>
      </CardHeader>
      <CardContent className="space-y-3">
        {list.filter}
        <div className="overflow-x-auto">
          <table className="w-full text-xs">
            <thead className="text-left text-muted-foreground">
              <tr>
                <th className="pr-4 py-1 font-normal">{t('net.col.node')}</th>
                <th className="pr-4 font-normal">{t('net.expSum.expected')}</th>
                <th className="pr-4 font-normal">{t('net.expSum.observed')}</th>
                <th className="font-normal">{t('net.expSum.verdict')}</th>
              </tr>
            </thead>
            <tbody>
              {list.rows.map((v) => {
                const links = expectations?.links.filter((l) => l.node === v.node) ?? []
                // The controller's own conditions; nothing is recomputed here.
                const verdicts = verdictsOf(v)
                const [tone, word] = verdicts.some((c) => c.word.startsWith('alert'))
                  ? (['destructive', 'net.expSum.alert'] as const)
                  : verdicts.length > 0 && verdicts.every((c) => c.word === 'ok')
                    ? (['accent', 'net.expSum.ok'] as const)
                    : (['muted', 'net.expSum.notAssessed'] as const)
                return (
                  <tr key={v.node} className="border-t border-border align-top">
                    <td className="pr-4 py-1 font-mono whitespace-nowrap">{v.node}</td>
                    <td className="pr-4">
                      {links.length
                        ? links.map((l) => (
                            <div key={l.interface}>
                              <span className="font-mono">{l.interface}</span>
                              {l.members ? ` · ${t('net.expSum.members', { count: l.members })}` : ''}
                              {l.speedMbps ? ` · ${speedLabel(l.speedMbps)}` : ''}
                            </div>
                          ))
                        : expectations
                          ? t('net.expSum.minOnly', { speed: speedLabel(expectations.minLinkSpeedMbps) })
                          : '—'}
                    </td>
                    <td className="pr-4">
                      {links.length
                        ? links.map((l) => {
                            const i = v.ifaces.find((x) => x.device === l.interface)
                            return (
                              <div key={l.interface}>
                                {i ? (
                                  <>
                                    <StateCell up={i.up} /> · {i.speedMbps ? speedLabel(i.speedMbps) : '—'}
                                    {i.bondMembers !== null ? ` · ${t('net.expSum.members', { count: i.bondMembers })}` : ''}
                                  </>
                                ) : (
                                  <span className="text-warning">{t('net.expSum.absent')}</span>
                                )}
                              </div>
                            )
                          })
                        : v.ifaces
                            .filter((i) => v.counted.includes(i.device))
                            .map((i) => (
                              <div key={i.device}>
                                <span className="font-mono">{i.device}</span> · <StateCell up={i.up} /> · {i.speedMbps ? speedLabel(i.speedMbps) : '—'}
                              </div>
                            ))}
                    </td>
                    <td>
                      <Badge variant="outline" className={cn('text-xs border-current', VERDICT_TONE[tone])}>
                        {t(word)}
                      </Badge>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
        {list.more}
        <Button variant="outline" size="sm" onClick={onEdit}>
          {t('net.expSum.edit')}
        </Button>
      </CardContent>
    </Card>
  )
}

function ClusterNetworkCard({ views, series }: { views: NodeView[]; series: Map<string, IfaceSeries> | null }) {
  const { t } = useI18n()
  const wanted = config().network.devices
  const read = views.filter((v) => !v.unread)
  const names = [...new Set(read.flatMap((v) => v.ifaces.filter((i) => i.kind === 'virtual').map((i) => i.device)))]
    .filter((d) => wanted.length === 0 || wanted.includes(d))
    .sort()
  const missing = [...new Set(read.flatMap((v) => v.missing))]
  return (
    <Card>
      <CardHeader className="space-y-1">
        <CardTitle className="text-base">{t('net.cluster.title')}</CardTitle>
        <p className="text-xs text-muted-foreground">{t('net.cluster.hint')}</p>
      </CardHeader>
      <CardContent className="space-y-2">
        {names.length === 0 ? (
          <p className="text-xs text-muted-foreground">{t('net.cluster.none')}</p>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-xs">
              <thead className="text-left text-muted-foreground">
                <tr>
                  <th className="pr-4 py-1 font-normal">{t('net.col.iface')}</th>
                  <th className="pr-4 font-normal">{t('net.cluster.nodes')}</th>
                  <th className="pr-4 font-normal">{t('net.cluster.traffic')}</th>
                  <th className="font-normal">{t('net.col.state')}</th>
                </tr>
              </thead>
              <tbody>
                {names.map((d) => {
                  const on = read.filter((v) => v.ifaces.some((i) => i.device === d))
                  const ups = on.map((v) => v.ifaces.find((i) => i.device === d)!.up)
                  // A node counts only with both directions; a sum over fewer nodes than carry the device says so.
                  const known = on
                    .map((v) => {
                      const s = series?.get(key(v.node, d))
                      const rx = last(s?.rx)
                      const tx = last(s?.tx)
                      return rx === null || tx === null ? null : rx + tx
                    })
                    .filter((x): x is number => x !== null)
                  return (
                    <tr key={d} className="border-t border-border">
                      <td className="pr-4 py-1 font-mono">{d}</td>
                      <td className="pr-4">
                        {on.length}&nbsp;/&nbsp;{read.length}
                      </td>
                      <td className="pr-4">
                        {known.length ? rateLabel(known.reduce((s, x) => s + x, 0)) : '—'}
                        {known.length > 0 && known.length < on.length && (
                          <span className="text-muted-foreground"> {t('net.cluster.partial', { known: known.length, total: on.length })}</span>
                        )}
                      </td>
                      <td>
                        <StateCell up={ups.includes(false) ? false : ups.every((u) => u === true) ? true : null} />
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
        {missing.length > 0 && <p className="text-xs text-warning">{t('net.note.notFound', { list: missing.join(', ') })}</p>}
      </CardContent>
    </Card>
  )
}

/** Each link as its node's agent measures it, whatever Prometheus says: the figures the old Bottlenecks tab showed. */
function AgentLinksCard({ machines }: { machines: Machine[] }) {
  const { t } = useI18n()
  const now = useNow()
  const rows = rankLinks(machines, now)
  return (
    <Card>
      <CardHeader className="space-y-1">
        <CardTitle className="text-base">{t('net.agent.title')}</CardTitle>
        <p className="text-xs text-muted-foreground">{t('net.agent.hint')}</p>
      </CardHeader>
      <CardContent className="space-y-2">
        {rows.length === 0 ? (
          <p className="text-xs text-muted-foreground">{t('net.agent.none')}</p>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-xs">
              <thead className="text-left text-muted-foreground">
                <tr>
                  {(['net.col.iface', 'net.agent.now', 'net.agent.5min', 'net.agent.peak15', 'net.col.in', 'net.col.out', 'net.col.errors', 'net.col.drops'] as const).map(
                    (c) => (
                      <th key={c} className="pr-4 py-1 font-normal whitespace-nowrap">
                        {t(c)}
                      </th>
                    ),
                  )}
                </tr>
              </thead>
              <tbody>
                {rows.map((r) => (
                  <tr key={`${r.node}/${r.name}`} className={cn('border-t border-border', r.stale && 'text-muted-foreground')}>
                    <td className="pr-4 py-1 whitespace-nowrap">
                      <span className="font-mono">
                        {r.node} / {r.name}
                      </span>
                      {r.kind === 'member' && <span className="text-muted-foreground"> {t('net.agent.member')}</span>}
                      {r.stale && <span className="text-warning"> {t('net.heavy.silent')}</span>}
                    </td>
                    <td className="pr-4">{percentLabel(r.traffic.utilizationPercent)}</td>
                    <td className="pr-4">{percentLabel(r.traffic.sustainedUtilizationPercent)}</td>
                    <td className="pr-4">{percentLabel(r.traffic.peakUtilizationPercent)}</td>
                    <td className="pr-4 whitespace-nowrap">{rateLabel(r.traffic.rxBytesPerSecond)}</td>
                    <td className="pr-4 whitespace-nowrap">{rateLabel(r.traffic.txBytesPerSecond)}</td>
                    <td className={cn('pr-4', r.traffic.errorsPerMinute > 0 && 'text-warning')}>{r.traffic.errorsPerMinute}</td>
                    <td className={cn(r.traffic.dropsPerMinute > 0 && 'text-warning')}>{r.traffic.dropsPerMinute}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <p className="text-xs text-muted-foreground">{t('net.agent.note')}</p>
      </CardContent>
    </Card>
  )
}
