import { PtpNode, MetricSeries, createHearthrackClient } from '@/lib/hearthrack-sdk'
import { Badge } from '@/components/ui/badge'
import { useLiveResource } from '@/hooks/useLiveResource'
import { TuningDashboard, EntityTile } from '@/components/TuningDashboard'
import { TrendRow } from '@/components/Sparkline'
import { inverseScoreTone, scoreTone } from '@/lib/thresholds'
import { useI18n } from '@/i18n/context'
import type { MessageKey } from '@/i18n'
import { fixed } from '@/i18n'

const hearthrack = createHearthrackClient()

const usFmt = (s: number) => `${fixed(s * 1e6, 2)} µs`

const WINDOW_HOURS = 3

/**
 * Offset is the symptom, frequency adjustment is the cause: a clock held on
 * target by an ever-growing correction is drifting underneath, and only the
 * second series shows it. Both are absolute — sign says which way, not how bad.
 */
const TREND_QUERIES = [
  { metric: 'Max offset', q: 'max(abs(node_timex_offset_seconds)) * 1e6', unit: ' µs' },
  { metric: 'Max freq adjustment', q: 'max(abs(node_timex_frequency_adjustment_ratio - 1)) * 1e6', unit: ' ppm' },
]

// A clock inside 100 µs is fine for scheduling and log correlation; past 1 ms
// ordering across nodes stops being trustworthy.
const OFFSET_GOOD_S = 100e-6
const OFFSET_OK_S = 1e-3

/** The query's own metric name → its translated label. */
const TREND_LABEL: Record<string, MessageKey> = {
  'Max offset': 'ptp.trend.maxOffset',
  'Max freq adjustment': 'ptp.trend.maxFreq',
}

export function PtpView() {
  const { t } = useI18n()
  // Both read node-exporter/Prometheus metrics, not Kubernetes objects — there
  // is nothing to watch. Clock offset drifts over minutes, not seconds.
  const { state, reload } = useLiveResource<PtpNode[]>(() => hearthrack.cluster.ptp(), [], [], 30_000)
  const { state: trendState } = useLiveResource<MetricSeries[] | null>(
    () => hearthrack.cluster.range(TREND_QUERIES, WINDOW_HOURS),
    [],
    [],
    30_000,
  )
  const nodes = state.phase === 'ready' ? state.data : []
  const trend = trendState.phase === 'ready' ? trendState.data : null

  const synced = nodes.filter((n) => n.synced).length
  const maxOff = nodes.reduce((m, n) => Math.max(m, Math.abs(n.offsetSeconds)), 0)
  const syncedPct = nodes.length > 0 ? (synced / nodes.length) * 100 : 0

  return (
    <TuningDashboard
      state={state}
      summary={nodes.length > 0 && t('ptp.source')}
      onReload={reload}
      emptyLabel={t('ptp.empty')}
      stats={[
        { label: t('ptp.stat.synced'), value: `${synced} / ${nodes.length}`, tone: scoreTone(syncedPct, 100, 50) },
        { label: t('ptp.stat.maxOffset'), value: usFmt(maxOff), tone: inverseScoreTone(maxOff, OFFSET_GOOD_S, OFFSET_OK_S) },
        { label: t('ptp.stat.source'), value: 'ptp_kvm PHC', size: 'sm' },
      ]}
      trendState={trendState}
      trend={
        trend && (
          <>
            {trend.map((series) => (
              <TrendRow
                key={series.metric}
                series={series}
                label={TREND_LABEL[series.metric] ? t(TREND_LABEL[series.metric]) : undefined}
                windowHours={WINDOW_HOURS}
                format={(v) => fixed(v, 2)}
              />
            ))}
          </>
        )
      }
      entitiesTitle={t('ptp.perNode')}
      entities={nodes}
      entityKey={(n) => n.node}
      entityRank={(n) => (n.synced ? 0 : 1)}
      renderEntity={(n) => (
        <EntityTile
          name={n.node}
          badge={
            <Badge
              variant="outline"
              className={`text-xs ${n.synced ? 'text-accent' : 'text-destructive'}`}
            >
              {n.synced ? t('ptp.synced') : t('ptp.unsynced')}
            </Badge>
          }
        >
          <div className="grid grid-cols-3 gap-2 text-xs text-muted-foreground">
            <div>
              <div className="text-foreground font-bold">{usFmt(n.offsetSeconds)}</div>
              {t('ptp.offset')}
            </div>
            <div>
              <div className="text-foreground font-bold">{fixed(n.freqPpm, 1)}</div>
              {t('ptp.ppmAdj')}
            </div>
            <div>
              <div className="text-foreground font-bold">{usFmt(n.maxErrorSeconds)}</div>
              {t('ptp.maxErr')}
            </div>
          </div>
        </EntityTile>
      )}
      configTitle={t('ptp.config')}
      config={`# node-prep.sh loads the paravirtual PHC, persisted across reboots
modprobe ptp_kvm                       # -> /dev/ptp0, fed by the hypervisor
echo ptp_kvm > /etc/modules-load.d/ptp_kvm.conf

# chrony/systemd-timesyncd discipline the system clock from it; node-exporter's
# timex collector reports the result as node_timex_* (offset, maxerror, freq).`}
    />
  )
}
