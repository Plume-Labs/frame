import { describe, it, expect } from 'vitest'
import { collectFindings, unreadSources, BACKUP_STALE_MS } from './findings'
import type { RegistryAlert } from './alert-registry'
import { isTarget } from './nav'
import { translate, type Message } from '@/i18n'
import type { BackupStatus, CephStatus, ClusterNodeInfo } from './frame-sdk'

const NOW = 1_700_000_000_000

const en = (x: string | Message | undefined) => (typeof x === 'object' ? translate('en', x.key, x.params) : x)

function node(name: string, over: Partial<ClusterNodeInfo> = {}): ClusterNodeInfo {
  return {
    name,
    ready: true,
    roles: [],
    kubeletVersion: 'v1.36.2',
    os: 'linux',
    cpuCores: 4,
    memGiB: 8,
    unschedulable: false,
    ...over,
  }
}

const healthyCeph: CephStatus = {
  health: 'HEALTH_OK',
  version: '20.2.2',
  osds: 3,
  mons: 3,
  bytesTotal: 300,
  bytesUsed: 75,
  bytesAvailable: 225,
  pools: [],
  details: {},
}

function backups(over: Partial<BackupStatus> = {}): BackupStatus {
  return { storageReady: true, schedule: 'daily', lastSuccess: new Date(NOW).toISOString(), recent: [], ...over }
}

describe('collectFindings', () => {
  it('reports nothing when the cluster is healthy', () => {
    expect(
      collectFindings(
        { nodes: [node('a'), node('b')], alerts: { alerts: [], bySeverity: {} }, ceph: healthyCeph, backups: backups() },
        NOW,
      ),
    ).toEqual([])
  })

  it('stays quiet while data is still missing rather than inventing problems', () => {
    expect(collectFindings({}, NOW)).toEqual([])
  })

  it('separates nodes that are down from nodes that were cordoned on purpose', () => {
    const f = collectFindings(
      { nodes: [node('a', { ready: false }), node('b', { unschedulable: true }), node('c')] },
      NOW,
    )
    expect(f.map((x) => x.key)).toEqual(['nodes-not-ready', 'nodes-cordoned'])
    expect(f[0].tone).toBe('destructive')
    expect(f[1].tone).toBe('warning')
  })

  it('does not count a node that is both down and cordoned as cordoned', () => {
    const f = collectFindings({ nodes: [node('a', { ready: false, unschedulable: true })] }, NOW)
    expect(f.map((x) => x.key)).toEqual(['nodes-not-ready'])
  })

  it('grades Ceph HEALTH_WARN below HEALTH_ERR', () => {
    const warn = collectFindings({ ceph: { ...healthyCeph, health: 'HEALTH_WARN' } }, NOW)
    const err = collectFindings({ ceph: { ...healthyCeph, health: 'HEALTH_ERR' } }, NOW)
    expect(warn[0].tone).toBe('warning')
    expect(err[0].tone).toBe('destructive')
  })

  it('flags a backup past the staleness cutoff but not one just inside it', () => {
    const stale = new Date(NOW - BACKUP_STALE_MS - 1000).toISOString()
    const fresh = new Date(NOW - BACKUP_STALE_MS + 1000).toISOString()
    expect(collectFindings({ backups: backups({ lastSuccess: stale }) }, NOW).map((f) => f.key)).toEqual([
      'backup-stale',
    ])
    expect(collectFindings({ backups: backups({ lastSuccess: fresh }) }, NOW)).toEqual([])
  })

  it('treats a never-completed backup as its own finding, not as a fresh one', () => {
    // The staleness branch compares a date; with no date it would never fire,
    // so "never backed up" would otherwise pass as healthy.
    const f = collectFindings({ backups: backups({ lastSuccess: null }) }, NOW)
    expect(f.map((x) => x.key)).toEqual(['backup-none'])
  })

  it('reports unreachable backup storage instead of its age', () => {
    const f = collectFindings({ backups: backups({ storageReady: false, lastSuccess: null }) }, NOW)
    expect(f.map((x) => x.key)).toEqual(['backup-storage'])
    expect(f[0].tone).toBe('destructive')
  })

  it('caps the alert list so the card stays a summary', () => {
    const alerts = {
      alerts: Array.from({ length: 9 }, (_, i) => ({
        name: `Alert${i}`,
        severity: i === 0 ? 'critical' : 'warning',
        state: 'firing',
        summary: '',
        namespace: 'ns',
        startsAt: `${i}`,
        labels: {},
      })),
      bySeverity: {},
    }
    const f = collectFindings({ alerts }, NOW)
    expect(f).toHaveLength(5)
    expect(f[0].tone).toBe('destructive')
    expect(f[1].tone).toBe('warning')
  })

  it('sends each finding to the screen that can act on it', () => {
    const f = collectFindings(
      {
        nodes: [node('a', { ready: false })],
        ceph: { ...healthyCeph, health: 'HEALTH_WARN' },
        backups: backups({ storageReady: false }),
      },
      NOW,
    )
    expect(f.map((x) => [x.screen, x.tab])).toEqual([
      ['nodes', 'nodes'],
      ['storage', undefined],
      ['capacity', 'resilience'],
    ])
  })
})

describe('collectFindings: targets', () => {
  it('every finding lands on a screen and tab the console has', () => {
    const alert = { name: 'A', severity: 'critical', state: 'firing', summary: '', namespace: 'ns', startsAt: '1', labels: {} }
    const down = { type: 'StorageDegraded', status: 'True' }
    const link = { type: 'LinkSaturated', status: 'True' }
    const unready = { name: 'x', namespace: 'ns', ready: false, reason: 'R', message: '' }
    const inputs = [
      { alerts: { alerts: [alert], bySeverity: {} } },
      { nodes: [node('a', { ready: false }), node('b', { unschedulable: true })] },
      { ceph: { ...healthyCeph, health: 'HEALTH_ERR' } },
      { volumes: [{ key: 'ns/v', namespace: 'ns', name: 'v', usePct: 95, severity: 'critical' as const }] },
      { backups: backups({ storageReady: false }) },
      { backups: backups({ lastSuccess: undefined }) },
      { backups: backups({ lastSuccess: new Date(NOW - 2 * BACKUP_STALE_MS).toISOString() }) },
      { machines: [{ name: 'm', storageConditions: [down, link] }] },
      { caches: [unready], databases: [unready] },
    ]
    for (const input of inputs) {
      const found = collectFindings(input, NOW)
      expect(found.length).toBeGreaterThan(0)
      for (const f of found) expect(isTarget(f.screen, f.tab), f.key).toBe(true)
    }
  })
})

describe('collectFindings — machine checks and services', () => {
  const machine = (name: string, conditions: { type: string; status: string; message?: string }[]) => ({
    name,
    storageConditions: conditions,
  })
  const service = (name: string, over: Partial<{ ready: boolean; reason: string; message: string }> = {}) => ({
    name,
    namespace: 'app',
    ready: true,
    reason: 'Ready',
    message: '',
    ...over,
  })

  it('groups one failing check across machines into one finding, on the tab that shows it', () => {
    const f = collectFindings(
      {
        machines: [
          machine('pve-00', [{ type: 'DiskWearHigh', status: 'True' }]),
          machine('pve-01', [{ type: 'DiskWearHigh', status: 'True' }]),
          machine('pve-02', [{ type: 'DiskWearHigh', status: 'False' }]),
        ],
      },
      NOW,
    )
    expect(f).toHaveLength(1)
    expect(f[0]).toMatchObject({ tone: 'warning', screen: 'storage', tab: 'storage-health' })
    expect(f[0].detail).toBe('pve-00, pve-01')
  })

  it('treats a degraded mirror as destructive and sends a network check to Links', () => {
    const f = collectFindings(
      {
        machines: [
          machine('pve-00', [
            { type: 'StorageDegraded', status: 'True', message: 'rpool DEGRADED' },
            { type: 'LinkSaturated', status: 'True' },
          ]),
        ],
      },
      NOW,
    )
    const degraded = f.find((x) => x.key === 'check-StorageDegraded')
    expect(degraded).toMatchObject({ tone: 'destructive' })
    expect(degraded?.detail).toContain('rpool DEGRADED')
    expect(f.find((x) => x.key === 'check-LinkSaturated')).toMatchObject({ screen: 'network', tab: 'network-links' })
  })

  it('does not report a check that is Unknown or not yet assessed', () => {
    const f = collectFindings({ machines: [machine('pve-00', [{ type: 'ScrubErrors', status: 'Unknown' }])] }, NOW)
    expect(f).toEqual([])
  })

  it('reports a lost queue as destructive and other unready services as warnings', () => {
    const f = collectFindings(
      {
        caches: [service('jobs', { ready: false, reason: 'InstanceLost', message: 'volume replaced' }), service('lru')],
        databases: [service('app-db', { ready: false, reason: 'Provisioning' })],
      },
      NOW,
    )
    const cache = f.find((x) => x.screen === 'caches')
    expect(cache?.tone).toBe('destructive')
    expect(en(cache?.label)).toBe('Cache app/jobs not ready')
    expect(f.find((x) => x.screen === 'databases')).toMatchObject({ tone: 'warning', detail: 'Provisioning' })
    expect(f).toHaveLength(2)
  })
})

describe('unreadSources', () => {
  it('separates loading, failed, stale and unavailable sources', () => {
    expect(
      unreadSources({
        nodes: { phase: 'ready', data: [] },
        ceph: { phase: 'loading' },
        alerts: { phase: 'error' },
        machines: { phase: 'ready', data: [], staleError: '503' },
        backups: { phase: 'ready', data: null },
      }),
    ).toEqual({ loading: ['ceph'], failed: ['alerts'], stale: ['machines'], unavailable: ['backups'] })
  })

  it('is empty when every source was read', () => {
    expect(unreadSources({ nodes: { phase: 'ready', data: [] } })).toEqual({
      loading: [],
      failed: [],
      stale: [],
      unavailable: [],
    })
  })
})

describe('collectFindings: alert registry', () => {
  const reg = (over: Partial<RegistryAlert> = {}): RegistryAlert => ({
    name: 'fa-1',
    fingerprint: 'abc',
    alertName: 'DiskFull',
    severity: 'critical',
    namespace: 'frame-system',
    state: 'Firing',
    startsAt: '2026-11-18T00:00:00Z',
    endsAt: '',
    deliveries: [],
    labels: {},
    ...over,
  })

  it('reports a firing registry alert Alertmanager no longer shows', () => {
    const f = collectFindings({ alerts: { alerts: [], bySeverity: {} }, registry: [reg()] }, NOW)
    expect(f).toHaveLength(1)
    expect(f[0]).toMatchObject({ label: 'DiskFull', tone: 'destructive', screen: 'security', tab: 'alerts' })
  })

  it('does not list the same alert twice when both sources have it', () => {
    const f = collectFindings(
      {
        alerts: {
          alerts: [{ name: 'DiskFull', severity: 'critical', state: 'active', summary: '', namespace: 'frame-system', startsAt: 'x', labels: {} }],
          bySeverity: {},
        },
        registry: [reg()],
      },
      NOW,
    )
    expect(f).toHaveLength(1)
  })

  it('ignores resolved registry alerts', () => {
    expect(collectFindings({ registry: [reg({ state: 'Resolved' })] }, NOW)).toEqual([])
  })

  it('gives the remaining slots to critical registry alerts first', () => {
    const live = Array.from({ length: 4 }, (_, i) => ({
      name: `Live${i}`, severity: 'warning', state: 'active', summary: '', namespace: 'ns', startsAt: 'x', labels: {},
    }))
    const f = collectFindings(
      {
        alerts: { alerts: live, bySeverity: {} },
        registry: [reg({ name: 'w', alertName: 'Warn', severity: 'warning' }), reg({ name: 'c', alertName: 'Crit' })],
      },
      NOW,
    )
    expect(f).toHaveLength(5)
    expect(f[4].label).toBe('Crit')
  })

  it('keeps an alert whose namespace differs from the live one', () => {
    const f = collectFindings(
      {
        alerts: { alerts: [{ name: 'DiskFull', severity: 'critical', state: 'active', summary: '', namespace: 'other', startsAt: 'x', labels: {} }], bySeverity: {} },
        registry: [reg()],
      },
      NOW,
    )
    expect(f).toHaveLength(2)
  })
})

describe('findings are messages, not English strings', () => {
  it('counts nodes with a plural message and names the check on a machine finding', () => {
    const one = collectFindings({ nodes: [node('a', { ready: false })] }, NOW)
    const two = collectFindings({ nodes: [node('a', { ready: false }), node('b', { ready: false })] }, NOW)
    expect(en(one[0].label)).toBe('1 node not ready')
    expect(en(two[0].label)).toBe('2 nodes not ready')
    expect(translate('fr', (two[0].label as Message).key, (two[0].label as Message).params)).toBe('2 nœuds non prêts')
  })
})
