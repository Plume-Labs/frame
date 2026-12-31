import { BurstNode, MetricSeries, createHearthrackClient } from '@/lib/hearthrack-sdk'
import { Progress } from '@/components/ui/progress'
import { useLiveResource } from '@/hooks/useLiveResource'
import { TuningDashboard, EntityTile } from '@/components/TuningDashboard'
import { TrendRow } from '@/components/Sparkline'
import { inverseScoreTone } from '@/lib/thresholds'
import { useI18n } from '@/i18n/context'
import type { MessageKey } from '@/i18n'
import { fixed } from '@/i18n'

const hearthrack = createHearthrackClient()
const GiB = 1024 ** 3

const WINDOW_HOURS = 3

/**
 * A scratch tier is supposed to fill and drain. The level alone cannot tell a
 * healthy burst from a leak, so the second series tracks how fast it is moving:
 * a rising level with no drain is staged data nobody cleaned up.
 */
const TREND_QUERIES = [
  {
    metric: 'Staged',
    q: 'sum(node_filesystem_size_bytes{mountpoint="/burst-buffer"} - node_filesystem_avail_bytes{mountpoint="/burst-buffer"}) / 1024^3',
    unit: ' GiB',
  },
  {
    metric: 'Fill rate',
    q: 'sum(rate(node_filesystem_avail_bytes{mountpoint="/burst-buffer"}[10m])) * -1 / 1024^2',
    unit: ' MiB/s',
  },
]

const TREND_LABEL: Record<string, MessageKey> = {
  Staged: 'burst.trend.staged',
  'Fill rate': 'burst.trend.fill',
}

export function BurstBufferView() {
  const { t } = useI18n()
  // node-exporter/Prometheus metrics, not objects — nothing to watch. A
  // scratch tier fills and drains over minutes, so 30s is plenty fresh.
  const { state, reload } = useLiveResource<BurstNode[]>(() => hearthrack.cluster.burstBuffer(), [], [], 30_000)
  const { state: trendState } = useLiveResource<MetricSeries[] | null>(
    () => hearthrack.cluster.range(TREND_QUERIES, WINDOW_HOURS),
    [],
    [],
    30_000,
  )
  const nodes = state.phase === 'ready' ? state.data : []
  const trend = trendState.phase === 'ready' ? trendState.data : null

  const total = nodes.reduce((s, n) => s + n.totalBytes, 0)
  const used = nodes.reduce((s, n) => s + n.usedBytes, 0)
  const usedPct = total ? (used / total) * 100 : 0

  return (
    <TuningDashboard
      state={state}
      onReload={reload}
      emptyLabel={t('burst.empty')}
      stats={[
        { label: t('burst.stat.nodes'), value: `${nodes.length}` },
        { label: t('burst.stat.capacity'), value: `${fixed(total / GiB, 1)} GiB` },
        {
          label: t('burst.stat.staged'),
          value: `${fixed(used / GiB, 2)} GiB`,
          // Scratch is meant to be used, so only a nearly-full tier is a problem
          // — that is when a job that needs to stage data starts failing.
          tone: inverseScoreTone(usedPct, 75, 90),
        },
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
      entitiesTitle={t('burst.perNode')}
      entities={nodes}
      entityKey={(n) => n.node}
      entityColumns={2}
      renderEntity={(n) => {
        const pct = n.totalBytes ? (n.usedBytes / n.totalBytes) * 100 : 0
        return (
          <EntityTile name={n.node}>
            <div className="space-y-1">
              <Progress value={pct} className="h-2" />
              <div className="flex justify-between text-xs text-muted-foreground">
                <span>{t('burst.stagedOf', { value: fixed(n.usedBytes / GiB, 2) })}</span>
                <span>{t('burst.ssd', { value: fixed(n.totalBytes / GiB, 1) })}</span>
              </div>
            </div>
          </EntityTile>
        )
      }}
      configTitle={t('burst.config')}
      config={`# node-prep.sh formats the ssd=1 disk and mounts it by UUID
mkfs.ext4 /dev/sdX
echo "UUID=<uuid> /burst-buffer ext4 defaults,nofail 0 2" >> /etc/fstab

# Read back from node-exporter as node_filesystem_*{mountpoint="/burst-buffer"}`}
    />
  )
}
