import { describe, expect, it } from 'vitest'
import { bmcEvent, filterEvents } from '@/lib/bmc-events'
import type { ClusterEvent } from '@/lib/hearthrack-sdk'

const ev = (reason: string, involvedObject: string): ClusterEvent => ({
  reason,
  involvedObject,
  message: '2026-01-02T03:04:05Z Fan 3 Failed',
  type: 'Warning',
  count: 1,
})

describe('filterEvents', () => {
  const events = [
    ...Array.from({ length: 300 }, (_, i) => ({ ...ev('Pulled', `Pod/p-${i}`), type: 'Normal' })),
    ev('BMCWarning', 'HearthMachine/machine-a'),
    ev('BMCCritical', 'HearthMachine/machine-b'),
    ev('BackOff', 'Pod/machine-b-agent'),
  ]

  it('filtre avant de tronquer : un événement BMC reste visible derrière un flot d’autres', () => {
    expect(filterEvents(events, 'hardware', '', 100).map((e) => e.reason)).toEqual(['BMCWarning', 'BMCCritical'])
    expect(filterEvents(events, 'all', '', 100)).toHaveLength(100)
  })

  it('garde ce que chaque filtre annonce', () => {
    const got = (filter: 'hardware-critical' | 'warning') =>
      filterEvents(events, filter, '', 1000).map((e) => e.reason)
    expect(got('hardware-critical')).toEqual(['BMCCritical'])
    expect(got('warning')).toEqual(['BMCWarning', 'BMCCritical', 'BackOff'])
  })

  it('cherche une machine dans le nom de l’objet, sans casse', () => {
    const got = filterEvents(events, 'all', ' MACHINE-B ', 1000)
    expect(got.map((e) => e.involvedObject)).toEqual(['HearthMachine/machine-b', 'Pod/machine-b-agent'])
  })
})

describe('bmcEvent', () => {
  it('lit la sévérité et la machine d’un événement BMC', () => {
    expect(bmcEvent(ev('BMCCritical', 'HearthMachine/machine-a'))).toEqual({ severity: 'critical', machine: 'machine-a' })
    expect(bmcEvent(ev('BMCWarning', 'HearthMachine/machine-a'))?.severity).toBe('warning')
  })

  it('ignore tout autre événement, même sur une machine', () => {
    expect(bmcEvent(ev('PowerAction', 'HearthMachine/machine-a'))).toBeNull()
    expect(bmcEvent(ev('BMCCritical', 'Pod/machine-a'))).toBeNull()
    expect(bmcEvent(ev('BMCCritical', 'HearthMachine'))).toBeNull()
  })
})
