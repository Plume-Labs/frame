import { useLiveResource, type LiveState } from '@/hooks/useLiveResource'
import {
  AlertsStatus,
  BackupStatus,
  CephStatus,
  ClusterNodeInfo,
  HearthrackAPIError,
  PostureStatus,
  RegistryAlert,
  TaskRecord,
  UPDATE_WATCH_PATHS,
  alertRegistryPath,
  coreListPath,
  createHearthrackClient,
  crdListPath,
} from '@/lib/hearthrack-sdk'
import { config } from '@/lib/hearthrack-config'
import type { collectFindings, UpdateReading } from '@/lib/findings'
import type { Cache } from '@/lib/caches'
import type { CephAction } from '@/lib/ceph-action'
import type { Database } from '@/lib/databases'
import type { InferenceInstanceCR } from '@/lib/inference-manager'
import type { Install } from '@/lib/installs'
import type { Machine } from '@/lib/machines'
import type { OSDReplacement } from '@/lib/osd-replacement'
import { volumeFillFindings, type VolumeLoadSnapshot } from '@/lib/volume-load'

const hearthrack = createHearthrackClient()

// The top bar runs on every screen: one slow poll per source, paused in a hidden
// tab, and no watch but nodes (each watch holds a connection, and pod events
// would re-read without end).
const SLOW_MS = 60_000
// Cluster-wide report lists and the task history: too heavy to re-read every minute.
const HEAVY_SLOW_MS = 600_000

/** A 404 is a CRD this install does not have: nothing to read, not a failed read. */
async function ifInstalled<T>(read: Promise<T>): Promise<T | null> {
  try {
    return await read
  } catch (e) {
    if (e instanceof HearthrackAPIError && e.statusCode === 404) return null
    throw e
  }
}

async function readUpdates(): Promise<UpdateReading> {
  const [releases, requests, running] = await Promise.all([
    hearthrack.updates.releases(),
    hearthrack.updates.requests(),
    hearthrack.updates.running(),
  ])
  return { releases, requests, images: running.map((c) => c.image) }
}

/** Zero reports means the CVEs were not read: none scanned yet, or that half of the read failed. */
async function readPosture(): Promise<PostureStatus | null> {
  // No finding comes from the misconfigurations: the Security screen reads those.
  const posture = await hearthrack.cluster.posture({ configAudit: false })
  return posture?.vulns.images ? posture : null
}

/** Every source the verdict rests on: one set, so the top bar and the Overview cannot disagree on it. */
export function useFindingSources(slow = false) {
  const cephNs = config().namespaces.ceph
  const veleroNs = config().namespaces.velero
  // Sourced from the same integration config ceph() itself reads osd/mon pods
  // from, so a Settings edit to either can never make the watch diverge from
  // the fetch. Both default to rook-ceph and usually match, hence the dedupe.
  const cephPodNamespaces = [...new Set([
    config().integrations.cephOsd.namespace,
    config().integrations.cephMon.namespace,
  ])]
  const watch = (paths: string[]) => (slow ? [] : paths)
  const every = (ms?: number, slowMs = SLOW_MS) => (slow ? slowMs : ms)

  // A mix, call by call: some read real objects (watch), some read a proxied
  // metric with nothing to watch (poll). Nodes is the one watch `slow` keeps.
  const nodes = useLiveResource<ClusterNodeInfo[]>(
    () => hearthrack.cluster.nodes(), [], [coreListPath('nodes')], every(), slow)
  const alerts = useLiveResource<AlertsStatus | null>(
    () => hearthrack.cluster.alerts(), [], [], every(30_000), slow)
  const registry = useLiveResource<RegistryAlert[]>(
    () => hearthrack.cluster.alertRegistry(), [], watch([alertRegistryPath()]), every(), slow)
  const ceph = useLiveResource<CephStatus>(
    () => hearthrack.cluster.ceph(), [], watch([
      crdListPath('ceph.rook.io', 'v1', 'cephclusters', cephNs),
      crdListPath('ceph.rook.io', 'v1', 'cephblockpools', cephNs),
      ...cephPodNamespaces.map((ns) => coreListPath('pods', ns)),
    ]), every(), slow)
  const backups = useLiveResource<BackupStatus | null>(
    () => hearthrack.cluster.backups(), [], watch([
      crdListPath('velero.io', 'v1', 'backups', veleroNs),
      crdListPath('velero.io', 'v1', 'backupstoragelocations', veleroNs),
      crdListPath('velero.io', 'v1', 'schedules', veleroNs),
    ]), every(), slow)
  // Same reads, same watch paths as the Health, Links, Caches and Databases
  // tabs, so a condition flipping there flips here at the same moment.
  const machines = useLiveResource<Machine[]>(
    () => hearthrack.machines.list(), [], watch([hearthrack.machines.watchPath()]), every(30_000), slow)
  const caches = useLiveResource<Cache[]>(
    () => hearthrack.caches.list(), [], watch([hearthrack.caches.watchPath()]), every(), slow)
  const databases = useLiveResource<Database[]>(
    () => hearthrack.databases.list(), [], watch([hearthrack.databases.watchPath()]), every(), slow)
  const volumes = useLiveResource<Pick<VolumeLoadSnapshot, 'volUsed' | 'volCapacity'> | null>(
    () => hearthrack.cluster.volumeFill(), [], [], every(60_000), slow)
  const installs = useLiveResource<Install[] | null>(
    () => ifInstalled(hearthrack.installs.list()), [], watch([hearthrack.installs.watchPath()]), every(30_000), slow)
  const replacements = useLiveResource<OSDReplacement[] | null>(
    () => ifInstalled(hearthrack.osdReplacements.list()), [], watch([hearthrack.osdReplacements.watchPath()]), every(30_000), slow)
  const models = useLiveResource<InferenceInstanceCR[] | null>(
    () => ifInstalled(hearthrack.inference.instances()), [], watch([hearthrack.inference.instancesPath()]), every(), slow)
  const updates = useLiveResource<UpdateReading | null>(
    () => ifInstalled(readUpdates()), [], watch([...UPDATE_WATCH_PATHS]), every(30_000), slow)
  const flags = useLiveResource<CephAction[] | null>(
    () => ifInstalled(hearthrack.cephActions.list()), [], watch([hearthrack.cephActions.watchPath()]), every(60_000), slow)
  const tasks = useLiveResource<TaskRecord[] | null>(
    () => ifInstalled(hearthrack.tasks.list()), [], [], every(30_000, HEAVY_SLOW_MS), slow)
  const posture = useLiveResource<PostureStatus | null>(
    readPosture, [], watch([crdListPath('aquasecurity.github.io', 'v1alpha1', 'vulnerabilityreports')]), every(undefined, HEAVY_SLOW_MS), slow)

  return {
    nodes, alerts, registry, ceph, backups, machines, caches, databases, volumes,
    installs, replacements, models, updates, flags, tasks, posture,
  }
}

/** What `collectFindings` takes, each source read through `read` (`held` or `fresh`). */
export function findingsInput(
  s: ReturnType<typeof useFindingSources>,
  read: <T>(state: LiveState<T>) => T | undefined,
): Parameters<typeof collectFindings>[0] {
  const volumes = read(s.volumes.state)
  return {
    nodes: read(s.nodes.state),
    alerts: read(s.alerts.state),
    alertsStale: s.alerts.state.phase === 'ready' && !!s.alerts.state.staleError,
    registry: read(s.registry.state),
    ceph: read(s.ceph.state),
    backups: read(s.backups.state),
    machines: read(s.machines.state),
    caches: read(s.caches.state),
    databases: read(s.databases.state),
    volumes: volumes ? volumeFillFindings(volumes) : undefined,
    installs: read(s.installs.state),
    replacements: read(s.replacements.state),
    models: read(s.models.state),
    updates: read(s.updates.state),
    flags: read(s.flags.state),
    tasks: read(s.tasks.state),
    posture: read(s.posture.state),
  }
}
