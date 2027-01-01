import { describe, it, expect } from 'vitest'
import { collectFindings, collectOperations, fresh, held, unreadSources, BACKUP_STALE_MS } from './findings'
import type { Install } from './installs'
import type { OSDReplacement } from './osd-replacement'
import type { InferenceInstanceCR } from './inference-manager'
import type { ReleaseView, UpdateRequestView } from './hearthrack-sdk'
import type { RegistryAlert } from './alert-registry'
import { isTarget } from './nav'
import { translate, type Message } from '@/i18n'
import type { BackupStatus, CephStatus, ClusterNodeInfo } from './hearthrack-sdk'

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
        { nodes: [node('a'), node('b')], alerts: { alerts: [] }, ceph: healthyCeph, backups: backups() },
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

  it('caps the alert list so the card stays a summary, and says how many are left out', () => {
    const alerts = {
      alerts: Array.from({ length: 9 }, (_, i) => ({
        fingerprint: `f${i}`,
        name: `Alert${i}`,
        severity: i === 0 ? 'critical' : 'warning',
        state: 'firing',
        summary: '',
        namespace: 'ns',
        startsAt: `${i}`,
        labels: {},
      })),
    }
    const f = collectFindings({ alerts }, NOW)
    const rows = f.filter((x) => x.key !== 'alerts-more')
    expect(rows).toHaveLength(5)
    expect(f.find((x) => x.key === 'alerts-more')?.label).toMatchObject({ params: { count: alerts.alerts.length - rows.length } })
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
      ['backups', 'resilience'],
      ['storage', undefined],
    ])
  })
})

describe('collectFindings: targets', () => {
  it('every finding lands on a screen and tab the console has', () => {
    const alert = { fingerprint: 'a', name: 'A', severity: 'critical', state: 'firing', summary: '', namespace: 'ns', startsAt: '1', labels: {} }
    const down = { type: 'StorageDegraded', status: 'True' }
    const link = { type: 'LinkSaturated', status: 'True' }
    const unready = { name: 'x', namespace: 'ns', ready: false, reason: 'R', message: '' }
    const inputs = [
      { alerts: { alerts: [alert] } },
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
    fingerprint: 'c'.repeat(32),
    alertName: 'DiskFull',
    severity: 'critical',
    namespace: 'hearthrack-system',
    state: 'Firing',
    startsAt: '2026-11-18T00:00:00Z',
    endsAt: '',
    lastReceivedAt: '',
    deliveries: [],
    labels: {},
    ...over,
  })

  it('reports a firing alert the manager raised itself, which Alertmanager never shows', () => {
    const f = collectFindings({ alerts: { alerts: [] }, registry: [reg()] }, NOW)
    expect(f).toHaveLength(1)
    expect(f[0]).toMatchObject({ label: 'DiskFull', tone: 'destructive', screen: 'alerts', tab: 'alerts' })
  })

  it('does not list the same alert twice when both sources have it', () => {
    const f = collectFindings(
      {
        alerts: {
          alerts: [{ fingerprint: 'c'.repeat(32), name: 'DiskFull', severity: 'critical', state: 'active', summary: '', namespace: 'hearthrack-system', startsAt: 'x', labels: {} }],
        },
        registry: [reg()],
      },
      NOW,
    )
    expect(f).toHaveLength(1)
  })

  it('mentions, without raising it, an alert the registry kept open after Alertmanager dropped it', () => {
    const stuck = reg({ fingerprint: '00000000000000aa', lastReceivedAt: new Date(NOW - 60_000).toISOString() })
    const f = collectFindings({ alerts: { alerts: [] }, registry: [stuck] }, NOW)
    expect(f).toMatchObject([{ key: 'alerts-unconfirmed', tone: 'primary', label: { params: { count: 1 } } }])
  })

  it('reports a new registry alert when the Alertmanager list predates a failed refresh', () => {
    const fresh = reg({ fingerprint: '00000000000000aa', alertName: 'New', lastReceivedAt: new Date(NOW - 60_000).toISOString() })
    const f = collectFindings({ alerts: { alerts: [] }, alertsStale: true, registry: [fresh] }, NOW)
    expect(f.map((x) => x.label)).toEqual(['New'])
  })

  it('without Alertmanager, reports only what it said within the last day', () => {
    const at = (h: number) => new Date(NOW - h * 3600_000).toISOString()
    const recent = reg({ name: 'r', fingerprint: '00000000000000aa', alertName: 'Recent', lastReceivedAt: at(5) })
    const old = reg({ name: 'o', fingerprint: '00000000000000bb', alertName: 'Old', lastReceivedAt: at(24 * 30) })
    for (const alerts of [undefined, null]) {
      expect(collectFindings({ alerts, registry: [recent, old] }, NOW).filter((f) => f.tone !== 'primary').map((f) => f.label)).toEqual(['Recent'])
    }
  })

  it('gives a slot to a critical registry alert before the live warnings that would fill them all', () => {
    const live = Array.from({ length: 5 }, (_, i) => ({
      fingerprint: `f${i}`, name: `Live${i}`, severity: 'warning', state: 'active', summary: '', namespace: 'ns', startsAt: 'x', labels: {},
    }))
    const f = collectFindings({ alerts: { alerts: live }, registry: [reg({ alertName: 'Crit' })] }, NOW)
    expect(f[0]).toMatchObject({ label: 'Crit', tone: 'destructive' })
    expect(f.find((x) => x.key === 'alerts-more')).toMatchObject({ tone: 'warning', label: { params: { count: 1 } } })
  })

  it('ignores resolved registry alerts', () => {
    expect(collectFindings({ registry: [reg({ state: 'Resolved' })] }, NOW)).toEqual([])
  })

  it('gives the remaining slots to critical registry alerts first', () => {
    const live = Array.from({ length: 4 }, (_, i) => ({
      fingerprint: `f${i}`, name: `Live${i}`, severity: 'warning', state: 'active', summary: '', namespace: 'ns', startsAt: 'x', labels: {},
    }))
    const f = collectFindings(
      {
        alerts: { alerts: live },
        registry: [reg({ name: 'w', alertName: 'Warn', severity: 'warning' }), reg({ name: 'c', alertName: 'Crit' })],
      },
      NOW,
    )
    expect(f.map((x) => x.label)).toContain('Crit')
    expect(f.map((x) => x.label)).not.toContain('Warn')
  })

  it('keeps an alert of the same rule on another object', () => {
    const f = collectFindings(
      {
        alerts: { alerts: [{ fingerprint: 'def', name: 'DiskFull', severity: 'critical', state: 'active', summary: '', namespace: 'hearthrack-system', startsAt: 'x', labels: {} }] },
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

describe('collectFindings: urgency', () => {
  it('lists destructive findings before warnings, and warnings before information', () => {
    const f = collectFindings(
      {
        nodes: [node('a', { unschedulable: true })],
        updates: { releases: [release('1.0.0'), release('1.1.0')], requests: [], images: ['img:1.0.0'] },
        backups: backups({ storageReady: false }),
      },
      NOW,
    )
    expect(f.map((x) => x.tone)).toEqual(['destructive', 'warning', 'primary'])
  })
})

describe('unread sources say nothing', () => {
  it('holds stale data but does not call it fresh', () => {
    expect(held({ phase: 'ready', data: [1], staleError: '503' } as { phase: string; data: number[] })).toEqual([1])
    expect(held({ phase: 'error' })).toBeUndefined()
    expect(fresh({ phase: 'loading' })).toBeUndefined()
    expect(fresh({ phase: 'error' })).toBeUndefined()
    expect(fresh({ phase: 'ready', data: [1], staleError: '503' })).toBeUndefined()
    expect(fresh({ phase: 'ready', data: [1] })).toEqual([1])
  })
})

const release = (version: string): ReleaseView => ({
  name: version, version, channel: 'stable', images: { manager: `img:${version}` }, minFrom: '',
  rollbackSafeTo: '', notes: '', revoked: false, verified: true, publishedAt: '',
})
const request = (phase: string): UpdateRequestView => ({
  name: 'u', createdAt: '', targetVersion: '1.1.0', rollback: false, force: false, phase, step: '', message: '',
  fromVersion: '1.0.0', requestedBy: '', startedAt: '', finishedAt: '', components: [],
})
const install = (over: Partial<Install> = {}): Install => ({
  name: 'i', namespace: 'ns', machineRef: 'm', hostname: 'h', address: '', layoutKind: '', clusterMode: '',
  phase: 'Installing', phaseSince: new Date(NOW).toISOString(), failedPhase: '', message: '', nodeName: '',
  kubeconfigSecret: '', ...over,
})
const replacement = (phase: string, over: Partial<OSDReplacement> = {}): OSDReplacement => ({
  name: 'r', resourceVersion: '1', namespace: 'ns', createdAt: '1', osdID: 3, serial: 's', purgeApprovalSerial: '',
  wipeApprovalSerial: '', cancel: false, resume: 0, phase, pausedPhase: '', observedResume: 0, message: '',
  phaseSince: null, host: '', machineRef: '', oldDisk: null, newDisk: null, pgs: '', purgeRequested: false,
  purged: false, approvalArmed: true, events: [], ...over,
})
const model = (status: string, reason: string, rollout: object = {}): InferenceInstanceCR => ({
  metadata: { name: 'mod', namespace: 'ns', generation: 1 },
  spec: {},
  status: { observedGeneration: 1, conditions: [{ type: 'Ready', status, reason }], rollout },
})

describe('operations: not over is in progress, waiting or stuck is to do as well', () => {
  const both = (input: Parameters<typeof collectFindings>[0]) => {
    const todo = collectFindings(input, NOW)
    const ongoing = collectOperations(input)
    for (const t of [...todo, ...ongoing]) expect(isTarget(t.screen, t.tab), t.key).toBe(true)
    return [todo.length, ongoing.length]
  }

  it('asks for a replacement awaiting approval, follows one that is running', () => {
    expect(both({ replacements: [replacement('AwaitingPurgeApproval')] })).toEqual([1, 1])
    expect(both({ replacements: [replacement('Draining')] })).toEqual([0, 1])
    expect(both({ replacements: [replacement('Succeeded')] })).toEqual([0, 0])
  })

  it('follows a moving install, reports a stalled or failed one, forgets a failure that was retried', () => {
    const old = new Date(NOW - 24 * 3600_000).toISOString()
    expect(both({ installs: [install()] })).toEqual([0, 1])
    expect(both({ installs: [install({ phaseSince: old })] })).toEqual([1, 1])
    expect(both({ installs: [install({ phase: 'Failed' })] })).toEqual([1, 0])
    expect(both({ installs: [install({ phase: 'Failed', phaseSince: old }), install({ name: 'j', phase: 'Ready' })] })).toEqual([0, 0])
  })

  it('reports a trial that outlasts the stall limit, timed from its own start', () => {
    const ago = (minutes: number) => new Date(NOW - minutes * 60_000).toISOString()
    // Not ready for a day: only the trial's age counts.
    const at = (rollout?: object) => {
      const m = model('False', 'RolloutInProgress', rollout)
      m.status!.conditions![0].lastTransitionTime = ago(24 * 60)
      return m
    }
    const trial = (minutes: number) => at({ trying: { settings: 'x', since: ago(minutes) } })
    expect(both({ models: [trial(5)] })).toEqual([0, 1])
    expect(both({ models: [trial(31)] })).toEqual([1, 1])
    expect(collectFindings({ models: [trial(31)] }, NOW)[0].tone).toBe('warning')
    // A restart with nothing on trial has no start to time.
    expect(both({ models: [at()] })).toEqual([0, 1])
  })

  it('does not call a model a person stopped a fault', () => {
    expect(both({ models: [model('False', 'Stopped')] })).toEqual([0, 0])
    expect(both({ models: [model('False', 'Stopped', { failed: { settings: 'x', since: '' } })] })).toEqual([1, 0])
    expect(both({ models: [model('False', 'RollingBack')] })).toEqual([0, 1])
  })

  it('leaves alone a model handed back, and follows one that restarts', () => {
    expect(both({ models: [model('False', 'Paused')] })).toEqual([0, 0])
    expect(both({ models: [model('False', 'RolloutInProgress')] })).toEqual([0, 1])
  })

  it('makes critical vulnerabilities urgent, and only those', () => {
    const posture = (critical: number) => ({
      vulns: { critical, high: 3, medium: 0, low: 0, images: 1 },
      topImages: [{ image: 'img:1', critical, high: 3 }],
      misconfigs: { critical: 0, high: 0, medium: 0, low: 0, resources: 0 },
      topChecks: [],
    })
    expect(collectFindings({ posture: posture(2) }, NOW)).toMatchObject([{ tone: 'destructive', screen: 'security' }])
    expect(collectFindings({ posture: posture(0) }, NOW)).toEqual([])
    expect(both({ posture: posture(1) } as Parameters<typeof collectFindings>[0])).toEqual([1, 0])
  })

  it('follows an update in flight and offers no other one meanwhile', () => {
    const reading = { releases: [release('1.0.0'), release('1.1.0')], images: ['img:1.0.0'] }
    expect(both({ updates: { ...reading, requests: [request('Applying')] } })).toEqual([0, 1])
    // Failed: the failure, and the release still on offer.
    expect(both({ updates: { ...reading, requests: [request('Failed')] } })).toEqual([2, 0])
  })

  it('offers no release when the running version is unknown', () => {
    expect(both({ updates: { releases: [release('1.1.0')], requests: [], images: [] } })).toEqual([0, 0])
  })

  it('reports only recently failed actions', () => {
    const task = (ago: number) => ({
      name: 't', user: 'u', verb: 'patch', action: 'a', target: 'x', phase: 'Failed' as const,
      startedAt: new Date(NOW - ago).toISOString(),
    })
    expect(collectFindings({ tasks: [task(1000)] }, NOW)).toHaveLength(1)
    expect(collectFindings({ tasks: [task(48 * 3600_000)] }, NOW)).toEqual([])
  })
})
