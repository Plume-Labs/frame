import { describe, it, expect } from 'vitest'
import type { Machine } from './machines'
import { bondMembership, countedInterfaces, deviceMatcher, missingWanted, parseInterfaces } from './network-interfaces'

// A node with no eth0: a bond over two ports, a lone port, a port without
// link, and the virtual devices a CNI adds. Names are generic.
const counters = (dev: string, rx: number, tx: number) =>
  [
    `node_network_receive_bytes_total{device="${dev}"} ${rx}`,
    `node_network_transmit_bytes_total{device="${dev}"} ${tx}`,
    `node_network_receive_packets_total{device="${dev}"} 10`,
    `node_network_transmit_packets_total{device="${dev}"} 10`,
    `node_network_receive_errs_total{device="${dev}"} 0`,
    `node_network_transmit_errs_total{device="${dev}"} 0`,
    `node_network_receive_drop_total{device="${dev}"} 0`,
    `node_network_transmit_drop_total{device="${dev}"} 0`,
  ].join('\n')

const TEXT = [
  '# HELP node_network_receive_bytes_total Network device statistic receive_bytes.',
  counters('bond0', 3000, 3000),
  counters('port-a', 2000, 1000),
  counters('port-b', 1000, 2000),
  counters('port-c', 500, 500),
  counters('port-d', 0, 0),
  counters('lo', 9999, 9999),
  counters('veth1234', 9999, 9999),
  counters('flannel.1', 700, 700),
  counters('cni0', 9999, 9999),
  'node_bonding_slaves{master="bond0"} 2',
  'node_network_info{address="00:00:00:00:00:00",device="port-a",operstate="up"} 1',
].join('\n')

const machine = (network: Machine['network']) => ({ name: 'm', nodeRef: 'node-a', network }) as Machine

describe('parseInterfaces', () => {
  it('finds bonds and physical ports without any configured name, and no virtual device', () => {
    const ifaces = parseInterfaces(TEXT)
    expect(ifaces.map((i) => i.device).sort()).toEqual(['bond0', 'port-a', 'port-b', 'port-c', 'port-d'])
    expect(ifaces.find((i) => i.device === 'bond0')?.kind).toBe('bond')
    expect(ifaces.every((i) => i.kind !== 'virtual')).toBe(true)
  })

  it('keeps a port that has moved nothing: no traffic is not no interface', () => {
    expect(parseInterfaces(TEXT).some((i) => i.device === 'port-d')).toBe(true)
  })

  it('lists a virtual device only when named, and says which named ones are absent', () => {
    const wanted = ['flannel.1', 'eth0']
    const ifaces = parseInterfaces(TEXT, wanted)
    expect(ifaces.find((i) => i.device === 'flannel.1')?.kind).toBe('virtual')
    expect(ifaces.some((i) => i.device === 'cni0')).toBe(false)
    expect(missingWanted(ifaces, wanted)).toEqual(['eth0'])
  })

  it('reads nothing from text with no netdev series', () => {
    expect(parseInterfaces('node_load1 0.5\n')).toEqual([])
  })
})

describe('countedInterfaces', () => {
  const ifaces = parseInterfaces(TEXT)
  const bytes = (devices: string[]) =>
    ifaces.filter((i) => devices.includes(i.device)).reduce((s, i) => s + i.rxBytes, 0)

  it('counts a bond once, never with the ports it carries', () => {
    const members = bondMembership(
      machine({ bonds: [{ name: 'bond0', members: [{ name: 'port-a' }, { name: 'port-b' }] }], interfaces: [] }),
    )
    const { devices, partial } = countedInterfaces(ifaces, members)
    expect(partial).toBe(false)
    expect(devices).toContain('bond0')
    expect(devices.filter((d) => members!.has(d))).toEqual([])
    // Ports outside the bond still count.
    expect(devices).toContain('port-c')
    expect(bytes(devices)).toBe(bytes(['bond0', 'port-c', 'port-d']))
  })

  it('reads membership from a port naming its master as well', () => {
    const members = bondMembership(machine({ interfaces: [{ name: 'port-a', master: 'bond0' }] }))
    expect(countedInterfaces(ifaces, members).devices).not.toContain('port-a')
  })

  it('counts only the bond, and says so, when membership is unknown', () => {
    const noBond = bondMembership(machine({ interfaces: [{ name: 'port-a' }] }))
    for (const members of [null, bondMembership(machine(null)), bondMembership(machine({ error: 'x' })), noBond]) {
      const { devices, partial } = countedInterfaces(ifaces, members)
      expect(devices).toEqual(['bond0'])
      expect(partial).toBe(true)
    }
  })

  it('needs no membership on a node without a bond', () => {
    const plain = ifaces.filter((i) => i.kind !== 'bond')
    const { devices, partial } = countedInterfaces(plain, null)
    expect(partial).toBe(false)
    expect(devices.sort()).toEqual(plain.map((i) => i.device).sort())
  })
})

describe('deviceMatcher', () => {
  it('matches exactly the names given, dots literal', () => {
    const m = deviceMatcher(['flannel.1', 'port-a', 'port-a'])
    // As PromQL reads it: the string's \\ is one backslash in the regex.
    const re = new RegExp(`^(?:${m.replace(/\\\\/g, '\\')})$`)
    expect(re.test('flannel.1')).toBe(true)
    expect(re.test('flannelx1')).toBe(false)
    expect(re.test('port-a')).toBe(true)
    expect(m.split('|')).toHaveLength(2)
  })
})
