import { useMemo } from 'react'
import { CephDiagnosticRaw, StorageEntry, createHearthrackClient } from '@/lib/hearthrack-sdk'
import { config } from '@/lib/hearthrack-config'
import type { Message } from '@/i18n'
import { crushWeights, placementOf, placementSourceLine, poolPlacement } from '@/lib/ceph-placement'
import type { Machine } from '@/lib/machines'
import { buildOsdRows, type OsdRow } from '@/lib/ceph-diagnostic'
import {
  buildPoolRows,
  capacityByClass,
  daemonQuorum,
  objectHealth,
  setFlags,
  tallyPgs,
  type ClassCapacity,
  type DaemonQuorum,
  type ObjectHealth,
  type PgTally,
  type PoolRow,
} from '@/lib/ceph-pools'
import { buildDiskRows, ioIndex, mdArrays, type DiskIo, type MdArray } from '@/lib/disk-inventory'
import { attentionItems, undeclaredOsdDiskItems, unreadableDiagnosticItems, unreadableMachinesItems, type AttentionItem } from '@/lib/storage-attention'
import { useLiveResource } from '@/hooks/useLiveResource'
import { useNow } from '@/hooks/useNow'

const hearthrack = createHearthrackClient()

export interface StorageDiagnostic {
  loading: boolean
  error: string | null
  promAvailable: boolean
  osds: OsdRow[]
  pools: PoolRow[]
  pgs: PgTally
  flags: string[]
  classes: ClassCapacity[]
  objects: ObjectHealth
  quorum: DaemonQuorum
  md: MdArray[]
  io: Map<string, DiskIo>
  machines: Machine[]
  cephDevices: string[]
  attention: AttentionItem[]
  /** Where min_size, CRUSH rules and weights come from, or why they are missing. */
  placementLine: Message
  reload: () => void
  /** For `StaleNotice`: the first of its reads kept through a failed refresh, if any. */
  read: { phase: string; staleError?: string; lastRead?: number }
}

/**
 * One read of everything both Storage tabs join: ceph-mgr metrics, OSD
 * pods and HearthMachines. Metrics drift continuously,
 * so this polls (30 s, the agent's own cadence) rather than watches.
 */
/**
 * `storageEntries`: the HearthStorage entries when the caller has read them
 * (null otherwise) — their count feeds the "no HearthStorage" finding, and
 * their status.cephPlacement the CRUSH weights, min_size and CRUSH rules.
 */
export function useStorageDiagnostic(storageEntries: StorageEntry[] | null): StorageDiagnostic {
  const { state, reload } = useLiveResource<CephDiagnosticRaw>(() => hearthrack.cluster.cephDiagnostic(), [], [], 30_000)
  const { state: mState } = useLiveResource<Machine[]>(() => hearthrack.machines.list(), [], [hearthrack.machines.watchPath()], 30_000)

  // Ages and the certificate's remaining life are judged against this; it moves on its own tick, not on a render.
  const now = useNow(30_000)
  const raw = state.phase === 'ready' ? state.data : null
  const machines = useMemo(() => (mState.phase === 'ready' ? mState.data : []), [mState])

  return useMemo(() => {
    const prom = raw?.prom ?? {}
    const placement = placementOf(storageEntries ?? [])
    const osds = buildOsdRows({
      prom,
      pods: raw?.pods ?? [],
      machines,
      now,
      stableAfterMs: config().storage.osdStableAfterMinutes * 60_000,
      crushWeights: crushWeights(placement),
    })
    const pools = buildPoolRows(prom, poolPlacement(placement))
    const flags = setFlags(prom.flags)
    const quorum = daemonQuorum(prom)
    const objects = objectHealth(prom, pools)
    const md = mdArrays(prom.mdDisks, prom.mdRequired, prom.mdState)
    const promAvailable = raw !== null && raw.prom !== null
    const io = ioIndex(prom.diskUtil, prom.diskAwait)
    const cephDevices = raw?.cephDevices ?? []
    const extra = [
      ...(mState.phase === 'error' ? unreadableMachinesItems(mState.message) : []),
      ...machines.flatMap((m) => undeclaredOsdDiskItems(m.name, buildDiskRows(m, osds, io, cephDevices))),
    ]
    return {
      read: state.phase === 'ready' && state.staleError ? state : mState,
      loading: state.phase === 'loading',
      error: state.phase === 'error' ? state.message : null,
      promAvailable,
      osds,
      pools,
      pgs: tallyPgs(prom.pgStates).cluster,
      flags,
      classes: capacityByClass(prom, osds),
      objects,
      quorum,
      md,
      io,
      machines,
      cephDevices,
      attention: raw
        ? attentionItems({
            promAvailable,
            osds,
            pools,
            flags,
            health: raw.health,
            healthDetails: raw.healthDetails,
            quorum,
            objects,
            mdArrays: md,
            machines,
            hearthStorageCount: storageEntries ? storageEntries.length : null,
            certificateNotAfter: placement?.certificateNotAfter ?? null,
            now,
            extra,
          })
        : state.phase === 'error'
          ? unreadableDiagnosticItems(state.message)
          : [],
      placementLine: placementSourceLine(placement),
      reload,
    }
  }, [raw, machines, storageEntries, state, reload, now, mState])
}
