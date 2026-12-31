import type { ClusterNodeInfo } from '@/lib/hearthrack-sdk'
import type { Install } from '@/lib/installs'
import type { Machine } from '@/lib/machines'

/** One line of the Machines screen: a physical machine, a cluster node, or both. */
export interface FleetRow {
  name: string
  machine?: Machine
  node?: ClusterNodeInfo
  /** The install still under way on this machine. */
  install?: Install
}

/**
 * Joins the two reads on `machine.nodeRef`, the only declared link: nothing is
 * matched by resemblance. Every machine and every node is in at least one row.
 * Two machines naming the same node each show it, rather than one being dropped.
 */
export function joinFleet(machines: Machine[], nodes: ClusterNodeInfo[], installs: Install[] = []): FleetRow[] {
  const byName = new Map(nodes.map((n) => [n.name, n]))
  const claimed = new Set<string>()
  const rows: FleetRow[] = machines.map((machine) => {
    const node = byName.get(machine.nodeRef)
    if (node) claimed.add(node.name)
    // Finished installs are history; without a date there is no telling which is the latest.
    const install = installs.find(
      (i) => i.machineRef === machine.name && i.phase !== 'Ready' && i.phase !== 'Failed',
    )
    return { name: node?.name ?? machine.name, machine, node, install }
  })
  for (const node of nodes) if (!claimed.has(node.name)) rows.push({ name: node.name, node })
  return rows.sort((a, b) => a.name.localeCompare(b.name))
}
