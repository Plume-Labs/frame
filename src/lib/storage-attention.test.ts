import { describe, it, expect } from 'vitest'
import { attentionItems, undeclaredOsdDiskItems, unreadableDiagnosticItems, type AttentionInputs } from './storage-attention'
import type { DiskRow } from './disk-inventory'
import { buildOsdRows } from './ceph-diagnostic'
import { buildPoolRows, daemonQuorum, objectHealth, setFlags } from './ceph-pools'
import { mdArrays } from './disk-inventory'
import { healthyPods, healthyProm, hwMachine, osdPod, setSample } from './testdata/ceph-cluster'
import { translate, type Message } from '@/i18n'

const txt = (x?: { text: string | Message }) => (!x ? undefined : typeof x.text === 'string' ? x.text : translate('en', x.text.key, x.text.params)) as string


const NOW = Date.parse('2026-09-27T12:20:00Z')

function inputs(prom = healthyProm(), pods = healthyPods(), over: Partial<AttentionInputs> = {}): AttentionInputs {
  const machine = hwMachine()
  machine.storage!.divergences = []
  const pools = buildPoolRows(prom)
  return {
    promAvailable: true,
    osds: buildOsdRows({ prom, pods, machines: [machine], now: NOW }),
    pools,
    flags: setFlags(prom.flags),
    health: 'HEALTH_OK',
    healthDetails: {},
    quorum: daemonQuorum(prom),
    objects: objectHealth(prom, pools),
    mdArrays: mdArrays(prom.mdDisks, prom.mdRequired, prom.mdState),
    machines: [machine],
    hearthStorageCount: 1,
    certificateNotAfter: null,
    now: 0,
    ...over,
  }
}

const codes = (i: AttentionInputs) => attentionItems(i).map((a) => a.code)

describe('bandeau À traiter', () => {
  it('reste vide sur un cluster sain', () => {
    expect(attentionItems(inputs())).toEqual([])
  })

  it('dit que Prometheus manque au lieu de se taire', () => {
    expect(codes(inputs(healthyProm(), healthyPods(), { promAvailable: false }))).toContain('prometheus-unavailable')
  })

  it('nomme les flags posés', () => {
    const prom = healthyProm()
    setSample(prom, 'flags', { __name__: 'ceph_osd_flag_noout' }, 1)
    setSample(prom, 'flags', { __name__: 'ceph_osd_flag_norebalance' }, 1)
    const item = attentionItems(inputs(prom)).find((a) => a.code === 'osd-flags')
    expect(txt(item)).toBe('Flags set: noout, norebalance')
    expect(item?.severity).toBe('warning')
  })

  // The migration state of 27/09: four HDD OSDs up and in, holding nothing.
  it('signale les OSD up/in sans aucun PG, groupés', () => {
    const prom = healthyProm()
    for (const id of [3, 4, 5, 6]) setSample(prom, 'osdPgs', { ceph_daemon: `osd.${id}` }, 0)
    const item = attentionItems(inputs(prom)).find((a) => a.code === 'osd-no-pg')
    expect(txt(item)).toContain('4 OSD without any PG: osd.3-6')
    expect(txt(item)).toContain('hdd')
  })

  it('ne compte pas comme vide un OSD dont le nombre de PG est inconnu', () => {
    const prom = healthyProm()
    prom.osdPgs = []
    expect(codes(inputs(prom))).not.toContain('osd-no-pg')
  })

  it('attribue les slow ops BlueStore aux OSD dont le compteur bouge', () => {
    const prom = healthyProm()
    setSample(prom, 'bluestoreSlow', { ceph_daemon: 'osd.0' }, 2)
    const details = { BLUESTORE_SLOW_OP_ALERT: { message: '1 OSD(s) experiencing slow operations in BlueStore' } }
    const item = attentionItems(inputs(prom, healthyPods(), { healthDetails: details })).find((a) => a.code === 'slow-ops')
    expect(txt(item)).toContain('→ osd.0')
    expect(item?.severity).toBe('info')
    for (const health of ['HEALTH_WARN', '']) {
      const warned = attentionItems(inputs(prom, healthyPods(), { health, healthDetails: details })).find((a) => a.code === 'slow-ops')
      expect(warned?.severity).toBe('warning')
    }
  })

  it('dit quand les slow ops ne sont attribuées à aucun OSD', () => {
    const details = { BLUESTORE_SLOW_OP_ALERT: { message: '3 OSD(s) experiencing slow operations in BlueStore' } }
    const item = attentionItems(inputs(healthyProm(), healthyPods(), { healthDetails: details })).find((a) => a.code === 'slow-ops')
    expect(txt(item)).toContain('not attributed')
  })

  it('remonte un pool dégradé en le nommant', () => {
    const prom = healthyProm()
    setSample(prom, 'pgStates', { __name__: 'ceph_pg_degraded', pool_id: '2' }, 5)
    const item = attentionItems(inputs(prom)).find((a) => a.code === 'pool-pg-trouble')
    expect(txt(item)).toBe('Pool replicapool: 5 degraded')
  })

  it('ne demande rien pour des PG qui se déplacent, sauf si une copie manque', () => {
    const prom = healthyProm()
    setSample(prom, 'pgStates', { __name__: 'ceph_pg_remapped', pool_id: '2' }, 5)
    setSample(prom, 'pgStates', { __name__: 'ceph_pg_backfilling', pool_id: '2' }, 5)
    const severity = () => attentionItems(inputs(prom)).find((a) => a.code === 'pool-pg-trouble')?.severity
    expect(severity()).toBe('info')
    setSample(prom, 'pgStates', { __name__: 'ceph_pg_undersized', pool_id: '2' }, 1)
    expect(severity()).toBe('warning')
  })

  it('compte un disque que le BMC ou SMART dit défaillant, même masqué à l-OS', () => {
    const m = hwMachine()
    m.inventory!.drives.find((d) => d.serialNumber === 'SER-MASK')!.health = 'Critical'
    m.inventory!.drives.find((d) => d.serialNumber === 'SER-HDD1')!.health = 'Warning'
    for (const serial of ['SER-HDD1', 'SER-SSD1']) m.storage!.observed.find((d) => d.serialNumber === serial)!.smart = { passed: false }
    const failing = attentionItems(inputs(healthyProm(), healthyPods(), { machines: [m] })).filter((a) => a.code === 'disk-failing')
    expect(failing.map((a) => a.severity)).toEqual(['critical', 'critical', 'critical'])
    for (const serial of ['SER-MASK', 'SER-HDD1', 'SER-SSD1']) expect(failing.filter((a) => txt(a).includes(serial))).toHaveLength(1)
  })

  it('reprend le motif de Ceph quand aucune règle ne le nomme', () => {
    const over = { health: 'HEALTH_WARN', healthDetails: { MON_DISK_LOW: { message: 'mon a is low on space' } } }
    expect(attentionItems(inputs(healthyProm(), healthyPods(), over))).toEqual([
      { severity: 'warning', code: 'ceph-health', text: 'mon a is low on space' },
    ])
  })

  it('ajoute les codes Ceph sans règle quoi qu-il se passe par ailleurs', () => {
    const extra = [{ severity: 'warning' as const, code: 'osd-disk-undeclared', text: 'x' }]
    const healthDetails = { OSD_FULL: { message: '1 full osd(s)', severity: 'HEALTH_ERR' } }
    const items = attentionItems(inputs(healthyProm(), healthyPods(), { health: 'HEALTH_ERR', healthDetails, extra }))
    expect(items[0]).toEqual({ severity: 'critical', code: 'ceph-health', text: '1 full osd(s)' })
    expect(items.map((a) => a.code)).toContain('osd-disk-undeclared')
  })

  it('ne redit pas un code que sa règle a déjà nommé, et le dit si elle s-est tue', () => {
    const over = { health: 'HEALTH_WARN', healthDetails: { OSD_DOWN: { message: '1 osds down', severity: 'HEALTH_WARN' } } }
    const prom = healthyProm()
    expect(codes(inputs(prom, healthyPods(), over))).toEqual(['ceph-health'])
    setSample(prom, 'osdUp', { ceph_daemon: 'osd.2' }, 0)
    expect(codes(inputs(prom, healthyPods(), over))).toEqual(['osd-down'])
  })

  it('met un OSD down avant tout le reste', () => {
    const prom = healthyProm()
    setSample(prom, 'osdUp', { ceph_daemon: 'osd.2' }, 0)
    setSample(prom, 'flags', { __name__: 'ceph_osd_flag_noscrub' }, 1)
    const items = attentionItems(inputs(prom))
    expect(items[0]).toMatchObject({ severity: 'critical', code: 'osd-down' })
  })

  it('signale un OSD instable avec l-état de son pod', () => {
    const pods = healthyPods()
    pods[0] = osdPod(0, { phase: 'Pending', ready: false, initDone: 1, initTotal: 4, waiting: 'init activate' })
    const item = attentionItems(inputs(healthyProm(), pods)).find((a) => a.code === 'osd-unstable')
    expect(txt(item)).toContain('osd.0 (node-a) unstable — pod in init 1/4')
  })

  it('remonte les divergences BMC ↔ OS sans langage de panne', () => {
    const items = attentionItems(inputs(healthyProm(), healthyPods(), { machines: [hwMachine()] }))
    const div = items.find((a) => a.code === 'disk-divergence')
    expect(txt(div)).toContain('SER-MASK')
    expect(txt(div).toLowerCase()).not.toContain('fail')
    expect(div?.severity).toBe('info')
  })

  it('signale un miroir md dégradé', () => {
    const prom = healthyProm()
    setSample(prom, 'mdDisks', { device: 'md0', state: 'active' }, 1)
    setSample(prom, 'mdDisks', { device: 'md0', state: 'failed' }, 1)
    expect(codes(inputs(prom))).toContain('md-degraded')
  })

  it('dit que le certificat du dashboard expire à J-30', () => {
    const now = Date.parse('2026-09-28T00:00:00Z')
    expect(codes(inputs(healthyProm(), healthyPods(), { certificateNotAfter: '2026-10-20T00:00:00Z', now }))).toContain('dashboard-cert-expiring')
    expect(codes(inputs(healthyProm(), healthyPods(), { certificateNotAfter: '2027-10-20T00:00:00Z', now }))).toEqual([])
  })

  it('dit qu-aucune HearthStorage n-est déclarée, mais pas quand la liste est inconnue', () => {
    expect(codes(inputs(healthyProm(), healthyPods(), { hearthStorageCount: 0 }))).toContain('no-hearthstorage')
    expect(codes(inputs(healthyProm(), healthyPods(), { hearthStorageCount: null }))).not.toContain('no-hearthstorage')
  })
})

describe('disque d-OSD absent de la liste du CephCluster', () => {
  it('ne signale que les disques d-OSD au verdict négatif', () => {
    const base = { osd: { name: 'osd.4' }, bay: '2I:6:7', serial: 'SER-HDD4', byIdPath: '/dev/disk/by-id/wwn-x' }
    const rows = [
      { ...base, declaredInCeph: false },
      { ...base, serial: 'SER-HDD3', declaredInCeph: true },
      { ...base, serial: 'SER-HDD1', declaredInCeph: null },
      { ...base, serial: 'SER-SSD1', osd: null, declaredInCeph: false },
    ] as unknown as DiskRow[]
    const items = undeclaredOsdDiskItems('srv-hw', rows)
    expect(items).toHaveLength(1)
    expect(items[0]).toMatchObject({ code: 'osd-disk-undeclared', severity: 'warning' })
    expect(txt(items[0])).toContain('osd.4 on srv-hw 2I:6:7 (SER-HDD4)')
  })
})

describe('absence de données', () => {
  // Prometheus answers but the ceph-mgr series are gone (mgr restarting,
  // scrape broken): the OSDs are only known from their pods.
  it('signale les OSD sans aucune lecture du mgr au lieu d-un bandeau vide', () => {
    const prom = healthyProm()
    prom.osdMeta = []
    prom.osdUp = []
    prom.osdIn = []
    const items = attentionItems(inputs(prom))
    const item = items.find((a) => a.code === 'osd-unknown')
    expect(txt(item)).toContain('7 OSD without any ceph-mgr reading: osd.0-6')
    expect(items.length).toBeGreaterThan(0)
  })

  it('ne double pas l-alerte Prometheus injoignable par une ligne par OSD inconnu', () => {
    const prom = healthyProm()
    prom.osdUp = []
    const items = attentionItems(inputs(prom, healthyPods(), { promAvailable: false }))
    expect(items.map((a) => a.code)).toContain('prometheus-unavailable')
    expect(items.map((a) => a.code)).not.toContain('osd-unknown')
  })

  it('rend une ligne quand la lecture du diagnostic échoue', () => {
    expect(unreadableDiagnosticItems('HTTP 503')).toEqual([
      { severity: 'warning', code: 'diagnostic-unreadable', text: { key: 'sa.diagUnreadable', params: { message: 'HTTP 503' } } },
    ])
  })

  it('nomme un disque sans série et un doublon de série', () => {
    const m = hwMachine()
    m.storage!.divergences = []
    m.inventory!.drives.push({ ...m.inventory!.drives[0], serialNumber: '', location: '2I:6:9' })
    const clone = hwMachine()
    clone.name = 'srv-clone'
    clone.storage!.divergences = []
    const codes = attentionItems(inputs(healthyProm(), healthyPods(), { machines: [m, clone] })).map((a) => txt(a))
    expect(codes.some((t) => t.includes('bay 2I:6:9 reported without a serial'))).toBe(true)
    expect(codes.some((t) => t.startsWith('Serial SER-HDD3 listed by several machines: srv-hw, srv-clone'))).toBe(true)
  })
})

describe('OSD redémarré récemment', () => {
  it('compte un OSD qui redémarre en boucle, même prêt et sous HEALTH_OK', () => {
    const at = (iso: string, over: object) => {
      const pods = healthyPods()
      pods[3] = osdPod(3, { lastTerminationAt: iso, startedAt: iso, ...over })
      return attentionItems(inputs(healthyProm(), pods)).filter((a) => a.code.startsWith('osd-'))
    }
    const recent = '2026-09-27T12:17:00Z'
    const [loop] = at(recent, { restarts: 40 })
    expect(loop).toMatchObject({ severity: 'warning', code: 'osd-unstable' })
    expect(txt(loop)).toContain('keeps restarting, 40 restarts, last 3 min ago')
    // Few restarts, but the previous run was short too.
    expect(at(recent, { restarts: 2, lastRunMs: 5 * 60_000 })[0].severity).toBe('warning')
    expect(at(recent, { restarts: 2, lastRunMs: 30 * 86_400_000 })[0].severity).toBe('info')
    // Many restarts, all old: over.
    expect(at('2026-09-27T02:00:00Z', { restarts: 40 })).toEqual([])
  })

  it('dit depuis quand il est stable, en information, sans l-appeler instable', () => {
    const pods = healthyPods()
    pods[3] = osdPod(3, { restarts: 5, lastTerminationAt: '2026-09-27T11:33:00Z', startedAt: '2026-09-27T11:33:00Z' })
    const items = attentionItems(inputs(healthyProm(), pods))
    const item = items.find((a) => a.code === 'osd-settling')
    expect(item).toMatchObject({ severity: 'info' })
    expect(txt(item)).toBe('osd.3 (node-hw) restarted recently: stable for 47 min, 5 restarts in total — watched until 1 h without a restart')
    expect(items.map((a) => a.code)).not.toContain('osd-unstable')
  })
})
