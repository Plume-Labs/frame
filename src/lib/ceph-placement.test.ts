import { describe, it, expect } from 'vitest'
import { translate, type Message } from '@/i18n'
import { cephCapacityEntry, crushWeights, placementOf, placementSourceLine, poolPlacement, type CephPlacement } from './ceph-placement'
import { capacityLine } from './storage'
import { buildPoolRows } from './ceph-pools'
import { attentionItems, certificateItems } from './storage-attention'
import { buildOsdRows } from './ceph-diagnostic'
import { daemonQuorum, objectHealth, setFlags } from './ceph-pools'
import { mdArrays } from './disk-inventory'
import { healthyPods, healthyProm, hwMachine, setSample } from './testdata/ceph-cluster'

const en = (x: string | Message | undefined) => (x === undefined || typeof x === 'string' ? (x as string) : translate('en', x.key, x.params))

// status.cephPlacement as the controller writes it from the anonymised
// dashboard fixtures (internal/cephmgr/testdata).
function collected(): CephPlacement {
  return {
    state: 'Collected',
    collectedAt: '2026-09-27T21:00:00Z',
    pools: [
      { name: 'replicapool', size: 4, minSize: 2, crushRule: '20 hdd2_ssd2' },
      { name: '.mgr', size: 4, minSize: 2, crushRule: '20 hdd2_ssd2' },
    ],
    osds: [0, 1, 2].map((id) => ({ id, crushWeight: '2.0000', deviceClass: 'ssd' })).concat(
      [3, 4, 5, 6].map((id) => ({ id, crushWeight: '1.0900', deviceClass: 'hdd' })),
    ),
  }
}

const entry = (over: Partial<{ type: string; usable: string; placement: CephPlacement | null }> = {}) => ({
  type: over.type ?? 'ceph-rbd',
  capacity: { usable: over.usable ?? '', used: '', raw: '10Ti' },
  cephPlacement: over.placement ?? null,
})

describe('capacité utilisable par la HearthStorage', () => {
  // The prod entry once applied: raw 11398044549120 B / replication 4,
  // as the controller computes it (bytesToQuantityString).
  it('affiche l-utilisable dès qu-une entrée ceph le porte, et le brut seulement sans elle', () => {
    const withEntry = cephCapacityEntry([entry({ type: 'local-path', usable: '1Ti' }), entry({ usable: '2849511137280' })])
    expect(en(capacityLine(withEntry!.capacity))).toBe('2849511137280 usable (raw 10Ti)')
    expect(cephCapacityEntry([entry({ type: 'local-path', usable: '1Ti' })])).toBeUndefined()
  })
})

describe('placement ceph-mgr', () => {
  it('lit poids CRUSH et règles, et laisse absent ce que la lecture ne couvre pas', () => {
    const p = collected()
    expect(crushWeights(p).get(3)).toBe(1.09)
    expect(crushWeights(p).has(7)).toBe(false)
    const rows = buildPoolRows(healthyProm(), poolPlacement(p))
    expect(rows.find((r) => r.name === 'replicapool')).toMatchObject({ minSize: 2, crushRule: '20 hdd2_ssd2' })
    expect(rows.find((r) => r.name === 'store.rgw.log')).toMatchObject({ minSize: null, crushRule: null })
  })

  it('préfère une lecture réussie parmi les entrées ceph', () => {
    const failed: CephPlacement = { state: 'Error', message: 'x' }
    expect(placementOf([entry({ placement: failed }), entry({ placement: collected() })])?.state).toBe('Collected')
    expect(placementOf([entry({ type: 'local-path', placement: collected() })])).toBeNull()
  })

  it('dit d-où viennent les chiffres, ou pourquoi ils manquent', () => {
    const line = (p: Parameters<typeof placementSourceLine>[0]) => {
      const m = placementSourceLine(p)
      return translate('en', m.key, m.params)
    }
    expect(line(null)).toContain('not collected (no ceph HearthStorage entry)')
    expect(line({ state: 'NotConfigured' })).toContain('no read-only dashboard account')
    expect(line({ state: 'AuthRefused', message: 'x', collectedAt: 'T' })).toBe(
      'min_size, CRUSH rule and CRUSH weight: the dashboard refused the account — no retry until the account in the Secret changes; showing the read of T',
    )
    expect(line({ state: 'Error', message: 'dashboard login: HTTP 401', collectedAt: 'T' })).toBe(
      'min_size, CRUSH rule and CRUSH weight: last read failed — dashboard login: HTTP 401; showing the read of T',
    )
    expect(line({ state: 'Error', message: 'partial read', poolsReadAt: 'T2', osdsReadAt: 'T1' })).toBe(
      'min_size, CRUSH rule and CRUSH weight: last read failed — partial read; lists as read: pools T2, OSDs T1',
    )
  })
})

describe('bandeau et poids CRUSH', () => {
  function items(weights?: Map<number, number>) {
    const prom = healthyProm()
    for (const id of [3, 4, 5, 6]) setSample(prom, 'osdPgs', { ceph_daemon: `osd.${id}` }, 0)
    const pools = buildPoolRows(prom)
    const machine = hwMachine()
    machine.storage!.divergences = []
    const text = attentionItems({
      promAvailable: true,
      osds: buildOsdRows({ prom, pods: healthyPods(), machines: [machine], now: 0, crushWeights: weights }),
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
    }).find((i) => i.code === 'osd-no-pg')!.text
    return en(text)
  }

  it('dit « poids 0 » quand le mgr le dit, « règle » quand le poids est positif, et ne tranche pas sans lecture', () => {
    expect(items()).toContain('CRUSH weight 0 or not selected by any rule? (weight not collected)')
    expect(items(new Map([[3, 0], [4, 0], [5, 0], [6, 0]]))).toContain('CRUSH weight 0: they take no data')
    expect(items(new Map([[3, 1.09], [4, 1.09], [5, 1.09], [6, 1.09]]))).toContain("CRUSH weight 1.09 — not selected by any pool's CRUSH rule")
  })
})

describe('échéance du certificat du dashboard', () => {
  const now = Date.parse('2026-09-28T00:00:00Z')
  it('ne dit rien à plus de 30 jours, ni sans date', () => {
    expect(certificateItems('2026-10-29T00:00:00Z', now)).toEqual([])
    expect(certificateItems(undefined, now)).toEqual([])
    expect(certificateItems(null, now)).toEqual([])
  })
  it('avertit à J-30 et en dessous, avec le nombre de jours', () => {
    const items = certificateItems('2026-10-27T12:00:00Z', now)
    expect(items.map((i) => [i.severity, i.code])).toEqual([['warning', 'dashboard-cert-expiring']])
    expect(en(items[0].text)).toContain('expires in 29 days')
    expect(certificateItems('2026-10-28T00:00:00Z', now).map((i) => i.code)).toEqual(['dashboard-cert-expiring'])
  })
  it('passe en critique une fois expiré', () => {
    expect(certificateItems('2026-09-27T00:00:00Z', now).map((i) => i.code)).toEqual(['dashboard-cert-expired'])
  })
})
