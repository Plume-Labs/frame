import type { ClusterEvent } from '@/lib/hearthrack-sdk'

// The HearthMachine controller reports a new Warning or Critical entry of a
// machine's BMC event log as a Kubernetes Event with one of these reasons
// (internal/controller/hearthrack/hearthmachine_bmcevents.go). A Kubernetes Event is
// only Normal or Warning, so the BMC severity lives in the reason.
const bmcReasons = { BMCCritical: 'critical', BMCWarning: 'warning' } as const

export type BMCSeverity = (typeof bmcReasons)[keyof typeof bmcReasons]

/** The BMC severity and machine of a BMC log Event, or null for any other Event. */
export function bmcEvent(e: ClusterEvent): { severity: BMCSeverity; machine: string } | null {
  const severity = bmcReasons[e.reason as keyof typeof bmcReasons]
  const [kind, machine] = e.involvedObject.split('/')
  if (!severity || kind !== 'HearthMachine' || !machine) return null
  return { severity, machine }
}

/** What the Events screen keeps: everything, Warnings only, BMC events, or critical BMC events. */
export type EventFilter = 'all' | 'warning' | 'hardware' | 'hardware-critical'

/**
 * The events matching filter and query (a case-insensitive part of the object
 * name, e.g. a machine), at most limit of them. Filtering comes before the
 * limit, so a machine's events stay reachable on a cluster that produces many.
 */
export function filterEvents(events: ClusterEvent[], filter: EventFilter, query: string, limit: number): ClusterEvent[] {
  const q = query.trim().toLowerCase()
  return events
    .filter((e) => {
      const bmc = bmcEvent(e)
      if (filter === 'warning' && e.type !== 'Warning') return false
      if (filter === 'hardware' && !bmc) return false
      if (filter === 'hardware-critical' && bmc?.severity !== 'critical') return false
      return !q || e.involvedObject.toLowerCase().includes(q)
    })
    .slice(0, limit)
}
