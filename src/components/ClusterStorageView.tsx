import {
  AlluxioStats,
  CephStatus,
  MetricSeries,
  StorageEntry,
  createFrameClient,
  coreListPath,
  crdListPath,
} from '@/lib/frame-sdk'
import { useI18n } from '@/i18n/context'
import type { MessageKey } from '@/i18n'
import { capacityLine, cephWarningReasons, formatIec, humanizeCapacity } from '@/lib/storage'
import { useStorageDiagnostic } from '@/components/storage/useStorageDiagnostic'
import { AttentionBanner } from '@/components/storage/AttentionBanner'
import { OsdTable } from '@/components/storage/OsdTable'
import { LiveActiveFlags } from '@/components/CephActionsView'
import { CapacityByClass, PoolsTable } from '@/components/storage/PoolsTable'
import { pgLine } from '@/lib/storage-labels'
import { osdHasWarning } from '@/lib/ceph-diagnostic'
import { cephCapacityEntry } from '@/lib/ceph-placement'
import { config } from '@/lib/frame-config'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Badge } from '@/components/ui/badge'
import { Progress } from '@/components/ui/progress'
import { useLiveResource } from '@/hooks/useLiveResource'
import { LiveStates, StaleNotice } from '@/components/LiveStates'
import { Stat, PageHeader } from '@/components/Primitives'
import { TrendRow } from '@/components/Sparkline'
import { Tone, TONE_TEXT, inverseScoreTone } from '@/lib/thresholds'
import { Stack, Lightning, TrendUp } from '@phosphor-icons/react'
import { fixed } from '@/i18n'

const frame = createFrameClient()

const GiB = 1024 ** 3

const TIER_DETAIL: Record<string, MessageKey> = {
  MEM: 'cst.tier.mem',
  SSD: 'cst.tier.ssd',
  HDD: 'cst.tier.hdd',
}

/** The trend queries' English names stay the join key; this is what the operator reads. */
const TREND_LABEL: Record<string, MessageKey> = {
  'Raw used': 'cst.trend.rawUsed',
  'OSD apply latency': 'cst.trend.apply',
  'OSD commit latency': 'cst.trend.commit',
}

function healthTone(h: string): Extract<Tone, 'accent' | 'warning' | 'destructive'> {
  if (h === 'HEALTH_OK') return 'accent'
  if (h === 'HEALTH_WARN') return 'warning'
  return 'destructive'
}

const SUMMARY: Record<ReturnType<typeof healthTone>, MessageKey> = {
  accent: 'cst.summary.ok',
  warning: 'cst.summary.warn',
  destructive: 'cst.summary.err',
}

/** Alluxio stacked cache tiers (MEM -> SSD -> HDD) + cache hit-rate. Silent if absent. */
function AlluxioTiersCard() {
  const { t } = useI18n()
  // Alluxio's own JSON metrics endpoint, not a Kubernetes object.
  const { state } = useLiveResource<AlluxioStats>(() => frame.cluster.alluxio(), [], [], 30_000)
  if (state.phase !== 'ready') return null
  const a = state.data

  return (
    <>
      <StaleNotice state={state} />
      <Card>
        <CardHeader>
          <CardTitle className="font-mono text-lg flex items-center gap-2">
            <Stack className="text-primary" />
            {t('cst.alluxio')}
            <Badge variant="outline" className="ml-auto font-mono text-accent border-current gap-1">
              <Lightning size={12} />
              {t('cst.cacheHit', { pct: fixed(a.cacheHitRate, 0) })}
            </Badge>
          </CardTitle>
        </CardHeader>
        <CardContent className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4">
          {a.tiers.map((tier) => {
            const pct = tier.totalBytes ? (tier.usedBytes / tier.totalBytes) * 100 : 0
            return (
              <div key={tier.name} className="space-y-1">
                <div className="text-xs text-muted-foreground uppercase tracking-wide">
                  {t('cst.tierName', { name: tier.name })}
                </div>
                <div className="font-mono text-2xl font-bold text-foreground">
                  {fixed(tier.totalBytes / GiB, 1)} GiB
                </div>
                <Progress value={pct} className="h-1" />
                <div className="text-[10px] text-muted-foreground font-mono">
                  {t('cst.tierUsed', { used: fixed(tier.usedBytes / GiB, 1) })} · {TIER_DETAIL[tier.name] ? t(TIER_DETAIL[tier.name]) : ''}
                </div>
              </div>
            )
          })}
        </CardContent>
      </Card>
    </>
  )
}

const WINDOW_HOURS = 3

/**
 * Fill level and latency, because for storage they are the same story told at
 * two speeds: capacity says how long you have, apply latency says whether the
 * OSDs are keeping up right now. A cluster that is 25% full but whose commit
 * latency is climbing is in more trouble than one at 80% and flat.
 */
const TREND_QUERIES = [
  { metric: 'Raw used', q: '100 * ceph_cluster_total_used_bytes / ceph_cluster_total_bytes', unit: '%' },
  { metric: 'OSD apply latency', q: 'avg(ceph_osd_apply_latency_ms)', unit: ' ms' },
  { metric: 'OSD commit latency', q: 'max(ceph_osd_commit_latency_ms)', unit: ' ms' },
]

// Ceph starts refusing writes near full, and the mons warn well before that.
const USED_GOOD_PCT = 70
const USED_OK_PCT = 85
// Apply latency in the tens of ms is normal on spinning-rust-backed RBD; past
// 100ms the "slow ops in BlueStore" warning is usually already firing.
const LATENCY_GOOD_MS = 50
const LATENCY_OK_MS = 100

export function ClusterStorageView() {
  const { t, tm, tn } = useI18n()
  const cephNs = config().namespaces.ceph
  // Pod namespaces come from the same integration config ceph() itself reads
  // them from — cephOsd/cephMon, not namespaces.ceph — so a Settings edit to
  // either can never make the watch diverge from the fetch. Both default to
  // rook-ceph and usually match, hence the dedupe.
  const cephPodNamespaces = [...new Set([
    config().integrations.cephOsd.namespace,
    config().integrations.cephMon.namespace,
  ])]
  // ceph() reads the CephCluster/CephBlockPool CRs plus the osd/mon pods —
  // all real objects, so this watches rather than polls.
  const { state, reload } = useLiveResource<CephStatus>(
    () => frame.cluster.ceph(),
    [],
    [
      crdListPath('ceph.rook.io', 'v1', 'cephclusters', cephNs),
      crdListPath('ceph.rook.io', 'v1', 'cephblockpools', cephNs),
      ...cephPodNamespaces.map((ns) => coreListPath('pods', ns)),
    ],
  )
  // Prometheus/ceph-mgr history — nothing to watch there.
  const { state: trendState } = useLiveResource<MetricSeries[] | null>(
    () => frame.cluster.range(TREND_QUERIES, WINDOW_HOURS),
    [],
    [],
    30_000,
  )
  // FrameStorage entries, read only for the usable figure their reconcile
  // derives (raw / replication) — this screen never computes usable itself,
  // for the same reason capacityLine refuses to guess it.
  const { state: storageState } = useLiveResource<StorageEntry[]>(
    () => frame.storage.list(),
    [],
    [frame.storage.watchPath()],
  )
  const c = state.phase === 'ready' ? state.data : null
  const trend = trendState.phase === 'ready' ? trendState.data : null
  const entries = storageState.phase === 'ready' ? storageState.data : []
  const cephEntry = cephCapacityEntry(entries)
  const usedPct = c && c.bytesTotal ? (c.bytesUsed / c.bytesTotal) * 100 : 0
  const diag = useStorageDiagnostic(storageState.phase === 'ready' ? entries : null)
  const pgLabel = pgLine(diag.pgs)
  const pgText = typeof pgLabel === 'string' ? pgLabel : tm(pgLabel)
  const upCount = diag.osds.filter((o) => o.up === true).length
  const inCount = diag.osds.filter((o) => o.in === true).length

  return (
    <div className="space-y-6">
      <PageHeader
        state={state}
        summary={
          c && (
            <>
              {t(SUMMARY[healthTone(c.health)])}
              {c.bytesTotal > 0 && ` ${t('cst.summary.used', { pct: fixed(usedPct, 0) })}`}
            </>
          )
        }
        onReload={() => {
                reload()
                diag.reload()
              }}
      >
        {c && (
          <CardContent className="space-y-4">
            <div className="grid grid-cols-2 sm:grid-cols-4 gap-4">
              <Stat label={t('cst.health')} value={c.health.replace('HEALTH_', '')} tone={healthTone(c.health)} />
              <Stat
                label={t('cst.osdsUpIn')}
                value={diag.promAvailable ? t('cst.upInOf', { up: upCount, in: inCount, total: diag.osds.length }) : tn('cst.pods', c.osds)}
                tone={diag.promAvailable && (upCount < diag.osds.length || inCount < diag.osds.length) ? 'warning' : undefined}
              />
              <Stat
                label={t('cst.monQuorum')}
                value={diag.promAvailable ? `${diag.quorum.monsInQuorum.length}/${c.mons}` : c.mons}
                tone={diag.quorum.monsOut.length > 0 ? 'warning' : undefined}
              />
              <Stat label={t('cst.version')} value={c.version || '—'} size="sm" tone="muted" />
            </div>

            {c.health !== 'HEALTH_OK' && (
              <ul className={`text-xs font-mono space-y-0.5 list-disc list-inside ${TONE_TEXT[healthTone(c.health)]}`}>
                {cephWarningReasons({ health: c.health, details: c.details }).map((reason) => {
                  const text = typeof reason === 'string' ? reason : tm(reason)
                  return <li key={text}>{text}</li>
                })}
              </ul>
            )}

            <div className="space-y-1">
              <Progress value={usedPct} className="h-3" />
              <div className="text-xs text-muted-foreground font-mono">
                {tm(
                  capacityLine(
                    cephEntry
                      ? humanizeCapacity(cephEntry.capacity)
                      : { usable: '', used: formatIec(c.bytesUsed), raw: formatIec(c.bytesTotal) },
                  ),
                )}
              </div>
            </div>
          </CardContent>
        )}
      </PageHeader>

      {c && <AttentionBanner items={diag.attention} />}

      <StaleNotice state={diag.read} />
      <StaleNotice state={storageState} />
      <StaleNotice state={trendState} />

      {trend && (
        <Card>
          <CardHeader>
            <CardTitle className="font-mono text-base flex items-center gap-2">
              <TrendUp size={16} className="text-primary" /> {t('cst.trendTitle', { hours: WINDOW_HOURS })}
            </CardTitle>
          </CardHeader>
          <CardContent className="grid grid-cols-1 sm:grid-cols-3 gap-6">
            {trend.map((series) => (
              <TrendRow
                key={series.metric}
                series={series}
                label={TREND_LABEL[series.metric] ? t(TREND_LABEL[series.metric]) : undefined}
                windowHours={WINDOW_HOURS}
                format={(v) => fixed(v, 1)}
                tone={
                  series.metric === 'Raw used'
                    ? inverseScoreTone(series.current, USED_GOOD_PCT, USED_OK_PCT)
                    : inverseScoreTone(series.current, LATENCY_GOOD_MS, LATENCY_OK_MS)
                }
              />
            ))}
          </CardContent>
        </Card>
      )}

      <LiveStates state={state} emptyLabel={t('cst.noRook')} />
      {c && <LiveActiveFlags />}

      {/* A warning cell must be readable without a click. */}
      {c && (
        <details className="space-y-6" open={diag.osds.some(osdHasWarning)}>
          <summary className="cursor-pointer font-mono text-sm">{t('stg.technical')}</summary>
          <Card>
            <CardHeader>
              <CardTitle className="font-mono text-base">{t('cst.pgTitle')}</CardTitle>
            </CardHeader>
            <CardContent className="space-y-3 text-xs font-mono">
              {diag.promAvailable ? (
                <>
                  <div>
                    PG {diag.pgs.total}: {pgText}{' '}
                    <span className="text-muted-foreground">{t('cst.pgOverlap')}</span>
                  </div>
                  <div>
                    {t('cst.objects', {
                      degraded: diag.objects.degraded ?? '—',
                      pct: diag.objects.degradedPct !== null ? ` (${fixed(diag.objects.degradedPct, 1)} %)` : '',
                      misplaced: diag.objects.misplaced ?? '—',
                      recovery: formatIec(diag.objects.recoveryBytesPerSec),
                    })}
                  </div>
                  <div>
                    {t('cst.mons', { list: diag.quorum.monsInQuorum.join(', ') || '—' })}
                    {diag.quorum.monsOut.length ? ` · ${t('cst.monsOut', { list: diag.quorum.monsOut.join(', ') })}` : ''} ·{' '}
                    {t('cst.mgrActive', { list: diag.quorum.mgrActive.join(', ') || '—' })}
                    {diag.flags.length ? ` · ${t('cst.flags', { list: diag.flags.join(', ') })}` : ''}
                  </div>
                  <CapacityByClass classes={diag.classes} />
                  <div className="text-muted-foreground">{tm(diag.placementLine)}</div>
                </>
              ) : (
                <p className="text-muted-foreground">{t('cst.promDown')}</p>
              )}
            </CardContent>
          </Card>

          <OsdTable osds={diag.osds} />
          <PoolsTable pools={diag.pools} />
        </details>
      )}

      <AlluxioTiersCard />
    </div>
  )
}

