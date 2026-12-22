import { Rack, coreListPath, createFrameClient, frameListPath } from '@/lib/frame-sdk'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Badge } from '@/components/ui/badge'
import { useLiveResource } from '@/hooks/useLiveResource'
import { LiveStates } from '@/components/LiveStates'
import { TONE_TEXT, inverseScoreTone } from '@/lib/thresholds'
import { Stack, Cpu, CheckCircle, XCircle, HardDrives } from '@phosphor-icons/react'
import { useI18n } from '@/i18n/context'
import { richText } from '@/i18n/rich'
import { PageHeader } from '@/components/Primitives'
import { fixed } from '@/i18n'

const frame = createFrameClient()

export function RacksView() {
  const { t, tn } = useI18n()
  const { state, reload } = useLiveResource<Rack[]>(
    () => frame.cluster.racks(),
    [],
    // racks() reads FrameNode CRs for the rack label, real Nodes for physical
    // topology + readiness, and Pods for the per-node pod count.
    [frameListPath('framenodes'), coreListPath('nodes'), coreListPath('pods')],
  )
  const racks = state.phase === 'ready' ? state.data : []

  return (
    <div className="space-y-6">
      <PageHeader state={state} onReload={reload}>
        <CardContent>
          <p className="text-sm text-muted-foreground">
            {richText(t('racks.desc'), {
              topo: <span className="font-mono">topology.frame.io/rack</span>,
              label: <span className="font-mono">frame.plume-labs.io/rack</span>,
              spec: <span className="font-mono">spec.rack</span>,
              unracked: <span className="font-mono">unracked</span>,
            })}
          </p>
        </CardContent>
      </PageHeader>

      <LiveStates state={state} emptyLabel={t('racks.empty')} />

      {state.phase === 'ready' &&
        racks.map((r) => (
          <Card key={r.name}>
            <CardHeader>
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div className="flex items-center gap-3">
                  <Stack className="text-primary" size={22} weight="duotone" />
                  <div>
                    <CardTitle className="font-mono text-lg">{r.name}</CardTitle>
                    <p className="text-xs text-muted-foreground font-mono">
                      {tn('racks.nodes', r.nodes.length)} · {fixed(r.totalCpu, 0)} vCPU · {fixed(r.totalMem, 0)} GiB · {tn('racks.pods', r.totalPods)}
                    </p>
                  </div>
                </div>
                <Badge variant="outline" className={`font-mono ${r.readyNodes === r.nodes.length ? 'text-accent' : 'text-warning'} border-current`}>
                  {t('racks.ready', { ready: r.readyNodes, total: r.nodes.length })}
                </Badge>
              </div>
              {r.physical && (
                <div className="mt-2 flex flex-wrap items-center gap-2 text-[11px] font-mono">
                  <Badge variant="secondary" className="gap-1">
                    <HardDrives size={12} />{t('racks.host', { hypervisor: r.physical.hypervisor })} · {r.physical.pcpu} pCPU · {r.physical.pmemGiB} GiB
                  </Badge>
                  {r.physical.pcpu > 0 && (
                    // Some oversubscription is the point of virtualising; past
                    // 2× the guests start contending for real cores, and past 4×
                    // scheduling latency is the dominant cost. Flagging anything
                    // over 1× made the normal case look like a problem.
                    <span className={TONE_TEXT[inverseScoreTone(r.totalCpu / r.physical.pcpu, 2, 4)]}>
                      {t('racks.oversub', { used: fixed(r.totalCpu, 0), pcpu: r.physical.pcpu, ratio: fixed(r.totalCpu / r.physical.pcpu, 1) })}
                    </span>
                  )}
                </div>
              )}
            </CardHeader>
            <CardContent className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
              {r.nodes.map((n) => (
                <div key={n.name} className="p-3 rounded-lg border border-border bg-secondary/30 space-y-2">
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-mono text-xs font-bold truncate flex items-center gap-1">
                      <Cpu size={12} className="text-primary" />
                      {n.name}
                    </span>
                    {n.ready ? <CheckCircle size={13} className="text-accent" /> : <XCircle size={13} className="text-destructive" />}
                  </div>
                  <div className="text-[10px] text-muted-foreground font-mono">{n.role}</div>
                  <div className="grid grid-cols-3 gap-2 text-[10px] text-muted-foreground font-mono">
                    <div><div className="text-foreground font-bold">{n.cpuCores}</div>vCPU</div>
                    <div><div className="text-foreground font-bold">{fixed(n.memGiB, 0)}</div>GiB</div>
                    <div><div className="text-foreground font-bold">{n.pods}</div>{t('racks.podsUnit')}</div>
                  </div>
                </div>
              ))}
            </CardContent>
          </Card>
        ))}
    </div>
  )
}
