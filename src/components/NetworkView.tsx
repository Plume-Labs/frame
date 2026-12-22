import { NetNode, MetricSeries, createFrameClient } from '@/lib/frame-sdk'
import type { Machine } from '@/lib/machines'
import { bondMembership, countedInterfaces, deviceMatcher } from '@/lib/network-interfaces'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Badge } from '@/components/ui/badge'
import { useLiveResource } from '@/hooks/useLiveResource'
import { LiveStates, StaleNotice } from '@/components/LiveStates'
import { Stat, PageHeader } from '@/components/Primitives'
import { TrendRow } from '@/components/Sparkline'
import { WarningCircle, TrendUp } from '@phosphor-icons/react'
import { useI18n } from '@/i18n/context'
import type { MessageKey } from '@/i18n'
import { fixed } from '@/i18n'

const frame = createFrameClient()

const WINDOW_HOURS = 3

/**
 * The tiles below count bytes since each node booted, which says how much has
 * ever moved and nothing about now — a number that only ever goes up cannot
 * show a spike or a stall. These are the same counters as rates, which is the
 * form you can actually read traffic from, summed over the interfaces the
 * tiles count (`matcher`) so a bond and its ports are not added twice.
 */
function trendQueries(matcher: string) {
  const sel = `{device=~"${matcher}"}`
  const r = (metric: string) => `sum(rate(${metric}${sel}[5m]))`
  return [
    { metric: 'Receive', q: `${r('node_network_receive_bytes_total')} / 1024^2`, unit: ' MiB/s' },
    { metric: 'Transmit', q: `${r('node_network_transmit_bytes_total')} / 1024^2`, unit: ' MiB/s' },
    {
      metric: 'Errors + drops',
      q: ['receive_errs', 'transmit_errs', 'receive_drop', 'transmit_drop'].map((m) => r(`node_network_${m}_total`)).join(' + '),
      unit: '/s',
    },
  ]
}

const GiB = 1024 ** 3
const MiB = 1024 ** 2
const fmt = (b: number) => (b >= GiB ? `${fixed(b / GiB, 2)} GiB` : `${fixed(b / MiB, 0)} MiB`)
const pkts = (n: number) => (n >= 1e6 ? `${fixed(n / 1e6, 1)}M` : n >= 1e3 ? `${fixed(n / 1e3, 0)}k` : `${n}`)

const TREND_LABEL: Record<string, MessageKey> = {
  Receive: 'net.trend.rx',
  Transmit: 'net.trend.tx',
  'Errors + drops': 'net.trend.errs',
}

export function NetworkView() {
  const { t } = useI18n()
  // node-exporter's own /metrics, not a Kubernetes object — nothing to watch.
  const { state, reload } = useLiveResource<NetNode[]>(() => frame.cluster.network(), [], [], 30_000)
  // Only to know which ports a bond carries; node-exporter does not say.
  const { state: machineState } = useLiveResource<Machine[]>(
    () => frame.machines.list(),
    [],
    [frame.machines.watchPath()],
    30_000,
  )
  const nodes = state.phase === 'ready' ? state.data : []
  const machines = machineState.phase === 'ready' ? machineState.data : null
  const views = nodes.map((n) => {
    const members = bondMembership(machines?.find((m) => (m.nodeRef || m.name) === n.node))
    return { ...n, members, ...countedInterfaces(n.ifaces, members) }
  })

  // shortcut: one matcher for the whole cluster, so a port counted on one node and inside a bond on another is summed on both.
  const matcher = deviceMatcher(views.flatMap((v) => v.devices))
  const { state: trendState } = useLiveResource<MetricSeries[] | null>(
    () => (matcher ? frame.cluster.range(trendQueries(matcher), WINDOW_HOURS) : Promise.resolve(null)),
    [matcher],
    [],
    30_000,
  )
  const trend = trendState.phase === 'ready' ? trendState.data : null

  const flat = views.flatMap((v) => v.ifaces.filter((i) => v.devices.includes(i.device)))
  const rx = flat.reduce((s, i) => s + i.rxBytes, 0)
  const tx = flat.reduce((s, i) => s + i.txBytes, 0)
  const errs = flat.reduce((s, i) => s + i.rxErrs + i.txErrs, 0)
  const drops = flat.reduce((s, i) => s + i.rxDrop + i.txDrop, 0)

  return (
    <div className="space-y-6">
      <PageHeader state={state} onReload={reload}>
        {state.phase === 'ready' && (
          <CardContent className="grid grid-cols-2 sm:grid-cols-4 gap-4">
            <Stat label={t('net.stat.rx')} value={fmt(rx)} />
            <Stat label={t('net.stat.tx')} value={fmt(tx)} />
            <Stat label={t('net.stat.errs')} value={`${errs}`} tone={errs ? 'warning' : 'accent'} />
            <Stat label={t('net.stat.drops')} value={`${drops}`} tone={drops ? 'warning' : 'accent'} />
          </CardContent>
        )}
      </PageHeader>

      <StaleNotice state={trendState} />

      {trend && (
        <Card>
          <CardHeader>
            <CardTitle className="text-base flex items-center gap-2">
              <TrendUp size={16} className="text-primary" /> {t('net.trendTitle', { hours: WINDOW_HOURS })}
            </CardTitle>
          </CardHeader>
          <CardContent className="grid grid-cols-1 sm:grid-cols-3 gap-6">
            {trend.map((series) => (
              <TrendRow
                key={series.metric}
                series={series}
                label={TREND_LABEL[series.metric] ? t(TREND_LABEL[series.metric]) : undefined}
                windowHours={WINDOW_HOURS}
                format={(v) => (v >= 1 ? fixed(v, 1) : fixed(v, 3))}
                tone={series.metric === 'Errors + drops' && series.current > 0 ? 'warning' : undefined}
              />
            ))}
          </CardContent>
        </Card>
      )}

      <LiveStates state={state} emptyLabel={t('net.empty')} technical="node-exporter" />

      {state.phase === 'ready' &&
        views.map((n) => (
          <Card key={n.node}>
            <CardHeader>
              <CardTitle className="font-mono text-lg">{n.node}</CardTitle>
            </CardHeader>
            <CardContent className="space-y-2">
              {nodeNotes(n, machines !== null).map(([key, params]) => (
                <p key={key} className="text-xs text-warning">
                  {t(key, params)}
                </p>
              ))}
              {n.ifaces.map((i) => {
                const master = n.members?.get(i.device)
                const role: [MessageKey, Record<string, string | number>] | null =
                  i.kind === 'bond'
                    ? ['net.role.bond', {}]
                    : master
                      ? ['net.inMaster', { master }]
                      : i.kind === 'virtual'
                        ? ['net.role.virtual', {}]
                        : null
                const bad = i.rxErrs + i.txErrs + i.rxDrop + i.txDrop
                return (
                  <div
                    key={i.device}
                    className="p-3 rounded-lg border border-border bg-secondary/30 space-y-2"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-xs">
                        <span className="font-mono font-bold">{i.device}</span>
                        <span className="text-muted-foreground ml-2">
                          {role ? t(role[0], role[1]) : ''}
                        </span>
                      </span>
                      {bad > 0 && (
                        <Badge variant="outline" className="text-xs text-warning border-warning/40 gap-1">
                          <WarningCircle size={11} />
                          {t('net.errDrop', { count: bad })}
                        </Badge>
                      )}
                    </div>
                    <div className="grid grid-cols-2 sm:grid-cols-4 gap-2 text-xs text-muted-foreground">
                      <Micro v={fmt(i.rxBytes)} l={t('net.rxBytes')} tone="accent" />
                      <Micro v={fmt(i.txBytes)} l={t('net.txBytes')} tone="primary" />
                      <Micro v={pkts(i.rxPackets)} l={t('net.rxPkts')} />
                      <Micro v={pkts(i.txPackets)} l={t('net.txPkts')} />
                    </div>
                  </div>
                )
              })}
            </CardContent>
          </Card>
        ))}

      <Badge variant="outline" className="text-xs text-muted-foreground">
        {t('net.footer')}
      </Badge>
    </div>
  )
}

/** Why a node's card says less than it should. Keys with their parameters, in reading order. */
function nodeNotes(
  n: NetNode & { partial: boolean; members: Map<string, string> | null },
  agentRead: boolean,
): Array<[MessageKey, Record<string, string>]> {
  if (n.unread) return [['net.note.unread', {}]]
  const notes: Array<[MessageKey, Record<string, string>]> = []
  if (n.ifaces.length === 0) notes.push(['net.note.noIfaces', {}])
  if (n.missing.length) notes.push(['net.note.notFound', { list: n.missing.join(', ') }])
  if (n.partial) notes.push([agentRead ? 'net.note.partial' : 'net.note.partialNoAgent', {}])
  return notes
}

function Micro({ v, l, tone }: { v: string; l: string; tone?: 'accent' | 'primary' }) {
  const c = tone === 'accent' ? 'text-accent' : tone === 'primary' ? 'text-primary' : 'text-foreground'
  return (
    <div>
      <div className={`font-bold ${c}`}>{v}</div>
      {l}
    </div>
  )
}
