import { GpuInfo, MetricSeries, createHearthrackClient } from '@/lib/hearthrack-sdk'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Badge } from '@/components/ui/badge'
import { useLiveResource } from '@/hooks/useLiveResource'
import { LiveStates, OneNodeNotice, StaleNotice } from '@/components/LiveStates'
import { Stat, Meter, PageHeader } from '@/components/Primitives'
import { TrendRow } from '@/components/Sparkline'
import { GpuGroups } from '@/components/GpuGroups'
import { TEMP_OK_C, cardsOf, mean, sum } from '@/lib/gpus'
import { formatTops, peakTops, summarizeTops } from '@/lib/tops'
import { inverseScoreTone, TONE_TEXT } from '@/lib/thresholds'
import { Thermometer, Lightning, TrendUp } from '@phosphor-icons/react'
import { useI18n } from '@/i18n/context'
import type { MessageKey } from '@/i18n'
import { fixed } from '@/i18n'

const hearthrack = createHearthrackClient()

const WINDOW_HOURS = 3

/**
 * The three signals that explain each other: utilisation is the work, power is
 * what that work draws, and temperature is what the card does with the heat.
 * Utilisation flat while temperature climbs is a cooling problem; power capped
 * below the limit while utilisation sits at 100% is a throttle.
 */
const TREND_QUERIES = [
  { metric: 'Utilisation', q: 'avg(DCGM_FI_DEV_GPU_UTIL)', unit: '%' },
  { metric: 'Temperature', q: 'max(DCGM_FI_DEV_GPU_TEMP)', unit: '°C' },
  { metric: 'Power draw', q: 'sum(max by (UUID, Hostname, gpu) (DCGM_FI_DEV_POWER_USAGE))', unit: ' W' },
]

// The comfortable ceiling; TEMP_OK_C is where sustained throughput is clipped.
const TEMP_GOOD_C = 75

const TREND_LABEL: Record<string, MessageKey> = {
  Utilisation: 'gpu.trend.util',
  Temperature: 'gpu.trend.temp',
  'Power draw': 'gpu.trend.power',
}

export function GpuView() {
  const { t, tn } = useI18n()
  // DCGM's own /metrics, not a Kubernetes object — nothing to watch. A GPU
  // utilisation/temp/power gauge is exactly the kind of reading that moves
  // second to second, so it gets the fast end of the polling range.
  const { state, reload } = useLiveResource<GpuInfo[]>(() => hearthrack.cluster.gpus(), [], [], 10_000)
  const { state: trendState } = useLiveResource<MetricSeries[] | null>(
    () => hearthrack.cluster.range(TREND_QUERIES, WINDOW_HOURS),
    [],
    [],
    30_000,
  )
  const gpus = state.phase === 'ready' ? state.data : []
  const trend = trendState.phase === 'ready' ? trendState.data : null
  const cards = cardsOf(gpus)
  const tops = summarizeTops(cards)
  const avgUtil = mean(cards.map((g) => g.utilPct))
  const power = sum(cards.map((g) => g.powerW))
  const pct = (v?: number) => (v === undefined ? '—' : `${v}%`)
  const models = [...new Set(gpus.map((g) => g.model))]

  const renderGpu = (g: GpuInfo) => {
    const mem = g.memTotalMB && g.memUsedMB !== undefined ? { used: g.memUsedMB, total: g.memTotalMB } : undefined
    return (
      <Card>
        <CardHeader>
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div>
              <CardTitle className="text-lg">{g.model} #{g.index}</CardTitle>
            </div>
            <div className="flex gap-2">
              <Badge
                variant="outline"
                className={`text-xs gap-1 ${g.tempC === undefined ? '' : TONE_TEXT[inverseScoreTone(g.tempC, TEMP_GOOD_C, TEMP_OK_C)]}`}
              >
                <Thermometer size={11} />
                {g.tempC ?? '—'}°C
              </Badge>
              <Badge variant="outline" className="text-xs gap-1"><Lightning size={11} />{g.powerW === undefined ? '—' : fixed(g.powerW, 0)}W</Badge>
              <Badge variant="outline" className="text-xs" title={t('gpu.peakTitle')}>
                {formatTops(g.mig ? null : peakTops(g.model))}
              </Badge>
            </div>
          </div>
        </CardHeader>
        <CardContent className="grid grid-cols-1 sm:grid-cols-2 gap-4">
          <Meter label={t('gpu.meter.util')} pct={g.utilPct ?? 0} detail={pct(g.utilPct)} />
          <Meter label={t('gpu.meter.memory')} pct={mem ? (mem.used / mem.total) * 100 : 0} detail={mem ? `${fixed(mem.used / 1024, 1)} / ${fixed(mem.total / 1024, 1)} GiB` : '—'} />
          <div className="grid grid-cols-2 gap-2 text-xs text-muted-foreground sm:col-span-2">
            <div><span className="text-foreground font-bold">{pct(g.encUtil)}</span> {t('gpu.encoder')}</div>
            <div><span className="text-foreground font-bold">{pct(g.decUtil)}</span> {t('gpu.decoder')}</div>
          </div>
        </CardContent>
      </Card>
    )
  }

  return (
    <div className="space-y-6">
      <PageHeader state={state} onReload={reload}>
        {state.phase === 'ready' && (
          <CardContent className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-6 gap-4">
            <Stat label={t('gpu.stat.gpus')} value={`${cards.length}`} tone="accent" />
            <Stat label={t('gpu.stat.peak')} value={tops.known ? formatTops(tops.peak) : '—'} />
            <Stat label={t('gpu.stat.inUse')} value={formatTops(tops.used)} />
            <Stat label={t('gpu.stat.avgUtil')} value={pct(avgUtil === undefined ? undefined : Math.round(avgUtil))} />
            <Stat label={t('gpu.stat.power')} value={power === undefined ? '—' : `${fixed(power, 0)} W`} />
            <Stat label={t('gpu.stat.model')} value={models.length > 1 ? t('gpu.stat.models', { count: models.length }) : (models[0] ?? '—')} size="sm" />
          </CardContent>
        )}
        {state.phase === 'ready' && gpus.length > 0 && (
          <CardContent className="pt-0 text-xs text-muted-foreground">
            {t('gpu.topsNote')}
            {tops.unknown > 0 && ` ${tn('gpu.topsUnknown', tops.unknown)}`}
          </CardContent>
        )}
      </PageHeader>

      <OneNodeNotice gpus={gpus} />

      <StaleNotice state={trendState} />

      {trend && (
        <Card>
          <CardHeader>
            <CardTitle className="text-base flex items-center gap-2">
              <TrendUp size={16} className="text-primary" /> {t('gpu.trendTitle', { hours: WINDOW_HOURS })}
            </CardTitle>
          </CardHeader>
          <CardContent className="grid grid-cols-1 sm:grid-cols-3 gap-6">
            {trend.map((series) => (
              <TrendRow
                key={series.metric}
                series={series}
                label={TREND_LABEL[series.metric] ? t(TREND_LABEL[series.metric]) : undefined}
                windowHours={WINDOW_HOURS}
                tone={series.metric === 'Temperature' ? inverseScoreTone(series.current, TEMP_GOOD_C, TEMP_OK_C) : undefined}
              />
            ))}
          </CardContent>
        </Card>
      )}

      <LiveStates state={state} emptyLabel={t('gpu.empty')} />

      {gpus.length > 0 && <GpuGroups gpus={gpus} className="space-y-4" render={renderGpu} />}
    </div>
  )
}


