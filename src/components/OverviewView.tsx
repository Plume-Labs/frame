import {
  AlertsStatus,
  BackupStatus,
  CephStatus,
  ClusterNodeInfo,
  FrameAPIError,
  InferenceStatus,
  MetricSeries,
  PostureStatus,
  RegistryAlert,
  TaskRecord,
  UPDATE_WATCH_PATHS,
  alertRegistryPath,
  coreListPath,
  createFrameClient,
  crdListPath,
} from '@/lib/frame-sdk'
import { config } from '@/lib/frame-config'
import { formatRate } from '@/lib/inference-rates'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { useLiveResource } from '@/hooks/useLiveResource'
import { useNavigation } from '@/hooks/useNavigation'
import { useNow } from '@/hooks/useNow'
import { Stat, StatGrid, PageHeader } from '@/components/Primitives'
import { TrendRow } from '@/components/Sparkline'
import { StatusBadge } from '@/components/StatusBadge'
import { TONE_TEXT, inverseScoreTone } from '@/lib/thresholds'
import {
  Finding,
  Ongoing,
  UpdateReading,
  collectFindings,
  collectOperations,
  fresh,
  held,
  unreadSources,
} from '@/lib/findings'
import { StaleNotice } from '@/components/LiveStates'
import type { Cache } from '@/lib/caches'
import type { CephAction } from '@/lib/ceph-action'
import type { Database } from '@/lib/databases'
import type { InferenceInstanceCR } from '@/lib/inference-manager'
import type { Install } from '@/lib/installs'
import type { OSDReplacement } from '@/lib/osd-replacement'
import { volumeFillFindings, type VolumeLoadSnapshot } from '@/lib/volume-load'
import type { Machine } from '@/lib/machines'
import { cn } from '@/lib/utils'
import { useI18n } from '@/i18n/context'
import type { Message, MessageKey } from '@/i18n'
import {
  Bell,
  CheckCircle,
  CircleDashed,
  CircleNotch,
  Info,
  Lightning,
  TrendUp,
  Warning,
  WarningOctagon,
} from '@phosphor-icons/react'

const frame = createFrameClient()

const WINDOW_HOURS = 3

/** Series names come from the queries below (and the SDK echoes them back); the screen shows them translated. */
const TREND_LABEL: Record<string, MessageKey> = {
  CPU: 'ov.trend.cpu',
  Memory: 'ov.trend.memory',
  GPU: 'ov.trend.gpu',
  Storage: 'ov.trend.storage',
}

/** The source ids `collectFindings` / `unreadSources` use, named for people. */
const SOURCE_LABEL: Record<string, MessageKey> = {
  nodes: 'ov.src.nodes',
  alerts: 'ov.src.alerts',
  registry: 'ov.src.registry',
  ceph: 'ov.src.ceph',
  backups: 'ov.src.backups',
  machines: 'ov.src.machines',
  caches: 'ov.src.caches',
  databases: 'ov.src.databases',
  volumes: 'ov.src.volumes',
  installs: 'ov.src.installs',
  replacements: 'ov.src.replacements',
  models: 'ov.src.models',
  updates: 'ov.src.updates',
  flags: 'ov.src.flags',
  tasks: 'ov.src.tasks',
  posture: 'ov.src.posture',
}

/** The sources "En cours" is built from: its empty state depends on having read them. */
const OPERATION_SOURCES = ['installs', 'replacements', 'models', 'updates']

/** A 404 is a CRD this install does not have: nothing to read, not a failed read. */
async function ifInstalled<T>(read: Promise<T>): Promise<T | null> {
  try {
    return await read
  } catch (e) {
    if (e instanceof FrameAPIError && e.statusCode === 404) return null
    throw e
  }
}

async function readUpdates(): Promise<UpdateReading> {
  const [releases, requests, running] = await Promise.all([
    frame.updates.releases(),
    frame.updates.requests(),
    frame.updates.running(),
  ])
  return { releases, requests, images: running.map((c) => c.image) }
}

/** Zero reports means the CVEs were not read: none scanned yet, or that half of the read failed. */
async function readPosture(): Promise<PostureStatus | null> {
  const posture = await frame.cluster.posture()
  return posture?.vulns.images ? posture : null
}

/** The four cluster-level series worth carrying on a landing page. */
const TREND_QUERIES = [
  { metric: 'CPU', q: '100 * (1 - avg(rate(node_cpu_seconds_total{mode="idle"}[5m])))', unit: '%' },
  { metric: 'Memory', q: '100 * (1 - sum(node_memory_MemAvailable_bytes) / sum(node_memory_MemTotal_bytes))', unit: '%' },
  { metric: 'GPU', q: 'avg(DCGM_FI_DEV_GPU_UTIL)', unit: '%' },
  { metric: 'Storage', q: '100 * ceph_cluster_total_used_bytes / ceph_cluster_total_bytes', unit: '%' },
]

/**
 * The landing screen.
 *
 * Every other screen answers one question well and none of them says whether
 * anything needs you right now — the app opened on Jobs, so finding a problem
 * meant knowing which screen to check first. This is that missing first read:
 * what is wrong, where the cluster is heading, and what it is serving.
 *
 * Its tiles navigate. A row saying two nodes are not ready is only useful if it
 * takes you to the nodes, which is why the screen state had to move into a
 * context before this could exist.
 */
export function OverviewView() {
  const { t } = useI18n()
  const cephNs = config().namespaces.ceph
  const veleroNs = config().namespaces.velero
  // Sourced from the same integration config ceph() itself reads osd/mon pods
  // from, so a Settings edit to either can never make the watch diverge from
  // the fetch. Both default to rook-ceph and usually match, hence the dedupe.
  const cephPodNamespaces = [...new Set([
    config().integrations.cephOsd.namespace,
    config().integrations.cephMon.namespace,
  ])]

  // A mix, call by call: some read real objects (watch), some read a proxied
  // metric with nothing to watch (poll).
  const nodes = useLiveResource<ClusterNodeInfo[]>(
    () => frame.cluster.nodes(),
    [],
    [coreListPath('nodes')],
    undefined,
  )
  const alerts = useLiveResource<AlertsStatus | null>(
    () => frame.cluster.alerts(),
    [],
    [],
    30_000,
  )
  const registry = useLiveResource<RegistryAlert[]>(
    () => frame.cluster.alertRegistry(),
    [],
    [alertRegistryPath()],
    undefined,
  )
  const ceph = useLiveResource<CephStatus>(() => frame.cluster.ceph(), [], [
    crdListPath('ceph.rook.io', 'v1', 'cephclusters', cephNs),
    crdListPath('ceph.rook.io', 'v1', 'cephblockpools', cephNs),
    ...cephPodNamespaces.map((ns) => coreListPath('pods', ns)),
  ])
  const backups = useLiveResource<BackupStatus | null>(() => frame.cluster.backups(), [], [
    crdListPath('velero.io', 'v1', 'backups', veleroNs),
    crdListPath('velero.io', 'v1', 'backupstoragelocations', veleroNs),
    crdListPath('velero.io', 'v1', 'schedules', veleroNs),
  ])
  // Same reads, same watch paths as the Health, Links, Caches and Databases
  // tabs, so a condition flipping there flips here at the same moment.
  const machines = useLiveResource<Machine[]>(() => frame.machines.list(), [], [frame.machines.watchPath()], 30_000)
  const caches = useLiveResource<Cache[]>(() => frame.caches.list(), [], [frame.caches.watchPath()])
  const databases = useLiveResource<Database[]>(() => frame.databases.list(), [], [frame.databases.watchPath()])
  const volumeFill = useLiveResource<Pick<VolumeLoadSnapshot, 'volUsed' | 'volCapacity'> | null>(
    () => frame.cluster.volumeFill(),
    [],
    [],
    60_000,
  )
  const installs = useLiveResource<Install[] | null>(
    () => ifInstalled(frame.installs.list()), [], [frame.installs.watchPath()], 30_000)
  const replacements = useLiveResource<OSDReplacement[] | null>(
    () => ifInstalled(frame.osdReplacements.list()), [], [frame.osdReplacements.watchPath()], 30_000)
  const models = useLiveResource<InferenceInstanceCR[] | null>(
    () => ifInstalled(frame.inference.instances()), [], [frame.inference.instancesPath()])
  const updates = useLiveResource<UpdateReading | null>(
    () => ifInstalled(readUpdates()), [], [...UPDATE_WATCH_PATHS], 30_000)
  const flags = useLiveResource<CephAction[] | null>(
    () => ifInstalled(frame.cephActions.list()), [], [frame.cephActions.watchPath()], 60_000)
  const tasks = useLiveResource<TaskRecord[] | null>(() => ifInstalled(frame.tasks.list(100)), [], [], 30_000)
  const posture = useLiveResource<PostureStatus | null>(readPosture, [], [
    crdListPath('aquasecurity.github.io', 'v1alpha1', 'vulnerabilityreports'),
  ])
  const inference = useLiveResource<InferenceStatus | null>(() => frame.cluster.inference(), [], [], 10_000)
  const trendState = useLiveResource<MetricSeries[] | null>(
    () => frame.cluster.range(TREND_QUERIES, WINDOW_HOURS),
    [],
    [],
    30_000,
  )
  // Ticks so an install that stops moving turns into a finding without a write to watch.
  const now = useNow(30_000)

  const sources = {
    nodes, alerts, registry, ceph, backups, machines, caches, databases, volumes: volumeFill,
    installs, replacements, models, updates, flags, tasks, posture,
  }
  const loading = Object.values(sources).some((r) => r.state.phase === 'loading')

  function reloadAll() {
    ;[...Object.values(sources), inference, trendState].forEach((r) => r.reload())
  }

  const inputFrom = (read: typeof held) => {
    const volumes = read(volumeFill.state)
    return {
      nodes: read(nodes.state),
      alerts: read(alerts.state),
      registry: read(registry.state),
      ceph: read(ceph.state),
      backups: read(backups.state),
      machines: read(machines.state),
      caches: read(caches.state),
      databases: read(databases.state),
      volumes: volumes ? volumeFillFindings(volumes) : undefined,
      installs: read(installs.state),
      replacements: read(replacements.state),
      models: read(models.state),
      updates: read(updates.state),
      flags: read(flags.state),
      tasks: read(tasks.state),
      posture: read(posture.state),
    }
  }
  // Stale data still lists its findings; what only it says is marked, and is not an operation under way.
  const confirmed = inputFrom(fresh)
  const findings = collectFindings(inputFrom(held), now)
  const confirmedKeys = new Set(collectFindings(confirmed, now).map((f) => f.key))
  const operations = collectOperations(confirmed, now)
  const unread = unreadSources(Object.fromEntries(Object.entries(sources).map(([name, r]) => [name, r.state])))

  const names = (ids: string[]) => ids.map((id) => (SOURCE_LABEL[id] ? t(SOURCE_LABEL[id]) : id)).join(', ')
  const note = (only: (id: string) => boolean = () => true) =>
    (['loading', 'failed', 'stale'] as const)
      .map((why) => [why, unread[why].filter(only)] as const)
      .filter(([, ids]) => ids.length > 0)
      .map(([why, ids]) => t(`ov.unread.${why}`, { list: names(ids) }))
      .join(' · ')
  const unreadNote = note()
  const operationsNote = note((id) => OPERATION_SOURCES.includes(id))

  return (
    <div className="space-y-6">
      <PageHeader
        state={loading ? { phase: 'loading' } : { phase: 'ready', data: null }}
        onReload={reloadAll}
        summary={
          <Verdict
            findings={findings}
            unreadNote={unreadNote}
            unmonitored={unread.unavailable.length > 0 ? t('ov.notMonitored', { list: names(unread.unavailable) }) : ''}
          />
        }
      />

      <div className="grid grid-cols-1 lg:grid-cols-2 gap-4 items-start">
        <Card>
          <CardHeader>
            <CardTitle className="font-mono text-base flex items-center gap-2">
              <Bell size={16} className="text-primary" /> {t('ov.todo')}
            </CardTitle>
          </CardHeader>
          <CardContent className="space-y-2">
            {findings.map((f) => <FindingRow key={f.key} finding={f} outdated={!confirmedKeys.has(f.key)} />)}
            {findings.length === 0 && (
              <p className="text-sm font-mono text-muted-foreground">
                {unreadNote ? t('ov.incomplete', { note: unreadNote }) : t('ov.todo.none')}
              </p>
            )}
          </CardContent>
        </Card>
        <Card>
          <CardHeader>
            <CardTitle className="font-mono text-base flex items-center gap-2">
              <CircleNotch size={16} className="text-primary" /> {t('ov.ongoing')}
            </CardTitle>
          </CardHeader>
          <CardContent className="space-y-2">
            {operations.map((o) => <OngoingRow key={o.key} item={o} />)}
            {operationsNote ? (
              <p className="text-sm font-mono text-muted-foreground">{t('ov.incomplete', { note: operationsNote })}</p>
            ) : (
              operations.length === 0 && (
                <p className="text-sm font-mono text-muted-foreground">{t('ov.ongoing.none')}</p>
              )
            )}
          </CardContent>
        </Card>
      </div>

      <TrendCard state={trendState.state} />

      <ServingCard state={inference.state} />
    </div>
  )
}

/** The one sentence: a bad day or not, and never "all well" over an unread or unmonitored source. */
function Verdict({ findings, unreadNote, unmonitored }: { findings: Finding[]; unreadNote: string; unmonitored: string }) {
  const { t, tn } = useI18n()
  const attention = findings.filter((f) => f.tone !== 'primary')
  const urgent = attention.filter((f) => f.tone === 'destructive').length
  const [VerdictIcon, tone, text] =
    attention.length > 0
      ? ([
          urgent > 0 ? WarningOctagon : Warning,
          urgent > 0 ? 'destructive' : 'warning',
          [
            tn('ov.verdict.attention', attention.length),
            urgent > 0 ? tn('ov.verdict.urgent', urgent) : '',
            unreadNote ? t('ov.incomplete', { note: unreadNote }) : '',
            unmonitored,
          ].filter(Boolean).join(' '),
        ] as const)
      : unreadNote || unmonitored
        ? ([
          CircleDashed,
          'muted',
          [unreadNote ? t('ov.cannotSay', { note: unreadNote }) : '', unmonitored].filter(Boolean).join(' '),
        ] as const)
        : ([CheckCircle, 'accent', t('ov.verdict.ok')] as const)
  return (
    <div role="status" className="flex items-start gap-2 font-mono">
      <VerdictIcon size={18} aria-hidden="true" className={cn('mt-0.5 shrink-0', TONE_TEXT[tone])} />
      <span>{text}</span>
    </div>
  )
}

/** Colour, icon and word: never colour alone. */
const URGENCY_LOOK = {
  destructive: [WarningOctagon, 'ov.tone.urgent'],
  warning: [Warning, 'ov.tone.look'],
  primary: [Info, 'ov.tone.info'],
} as const

/** One actionable line: what is wrong, how bad, and where to go about it. */
function FindingRow({ finding, outdated }: { finding: Finding; outdated: boolean }) {
  const { t, tm } = useI18n()
  const { navigate } = useNavigation()
  const text = (x: string | Message) => (typeof x === 'string' ? x : tm(x))
  const [ToneIcon, word] = URGENCY_LOOK[finding.tone as keyof typeof URGENCY_LOOK] ?? URGENCY_LOOK.warning
  return (
    <button
      type="button"
      onClick={() => navigate(finding.screen, finding.tab)}
      className="w-full flex items-start gap-3 p-3 rounded-lg border border-border bg-secondary/30 hover:bg-secondary/60 transition-colors text-left"
    >
      <ToneIcon size={16} aria-hidden="true" className={cn('mt-0.5 shrink-0', TONE_TEXT[finding.tone])} />
      <span className="min-w-0 flex-1 font-mono">
        <span className="block text-xs font-bold">
          <span className={TONE_TEXT[finding.tone]}>{t(word)}</span> · {text(finding.label)}
          {outdated && <span className="font-normal text-muted-foreground"> · {t('ov.outdated')}</span>}
        </span>
        <span className="block text-xs text-muted-foreground truncate">{text(finding.detail)}</span>
      </span>
      <span className="text-xs font-mono text-muted-foreground shrink-0">{t('ov.open')}</span>
    </button>
  )
}

/** One operation under way: what, which step, and where to follow it. */
function OngoingRow({ item }: { item: Ongoing }) {
  const { t, tm } = useI18n()
  const { navigate } = useNavigation()
  const { steps, current } = item.operation
  return (
    <button
      type="button"
      onClick={() => navigate(item.screen, item.tab)}
      className="w-full flex items-start gap-3 p-3 rounded-lg border border-border bg-secondary/30 hover:bg-secondary/60 transition-colors text-left"
    >
      <span className="min-w-0 flex-1 font-mono">
        <span className="block text-xs font-bold">{tm(item.title)}</span>
        <span className="block text-xs text-muted-foreground">
          {t('ov.op.step', { n: current + 1, total: steps.length, step: t(steps[current].label, steps[current].vars) })}
        </span>
      </span>
      {item.badge && <StatusBadge {...item.badge} />}
    </button>
  )
}

function TrendCard({ state }: { state: ReturnType<typeof useLiveResource<MetricSeries[] | null>>['state'] }) {
  const { t } = useI18n()
  const trend = state.phase === 'ready' ? state.data : null
  if (!trend) return null
  return (
    <>
      <StaleNotice state={state} />
      <Card>
        <CardHeader>
          <CardTitle className="font-mono text-base flex items-center gap-2">
            <TrendUp size={16} className="text-primary" /> {t('ov.cluster', { hours: WINDOW_HOURS })}
          </CardTitle>
        </CardHeader>
        <CardContent className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-6">
          {trend.map((series) => (
            <TrendRow
              key={series.metric}
              series={series}
              label={TREND_LABEL[series.metric] ? t(TREND_LABEL[series.metric]) : undefined}
              windowHours={WINDOW_HOURS}
              tone={inverseScoreTone(series.current, 75, 90)}
            />
          ))}
        </CardContent>
      </Card>
    </>
  )
}

function ServingCard({ state }: { state: ReturnType<typeof useLiveResource<InferenceStatus | null>>['state'] }) {
  const { t } = useI18n()
  const { navigate } = useNavigation()
  const inf = state.phase === 'ready' ? state.data : null
  return (
    <>
      <StaleNotice state={state} />
      <Card>
        <CardHeader>
          <CardTitle className="font-mono text-base flex items-center gap-2">
            <Lightning size={16} className="text-primary" /> {t('ov.serving')}
            <button
              type="button"
              onClick={() => navigate('inference')}
              className="ml-auto text-[10px] font-mono text-muted-foreground hover:text-foreground"
            >
              {t('ov.open')}
            </button>
          </CardTitle>
        </CardHeader>
        <CardContent>
          {inf ? (
            <StatGrid count={4}>
              <Stat label={t('ov.serving.decode')} value={formatRate(inf.predictedTokensPerSec)} tone="accent" size="md" />
              <Stat label={t('ov.serving.kv')} value={`${inf.kvUsePct.toFixed(0)}%`} size="md" />
              <Stat label={t('ov.serving.processing')} value={`${inf.requestsProcessing}`} size="md" />
              <Stat
                label={t('ov.serving.deferred')}
                value={`${inf.requestsDeferred}`}
                size="md"
                tone={inf.requestsDeferred > 0 ? 'warning' : 'foreground'}
              />
            </StatGrid>
          ) : (
            <p className="text-sm text-muted-foreground font-mono">
              {state.phase === 'loading'
                ? t('ov.reading')
                : state.phase === 'error'
                  ? t('ov.serving.error')
                  : t('ov.serving.none')}
            </p>
          )}
        </CardContent>
      </Card>
    </>
  )
}
