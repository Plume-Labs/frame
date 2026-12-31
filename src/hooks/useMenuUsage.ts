import { useEffect, useState } from 'react'
import { createHearthrackClient, HearthrackAPIError } from '@/lib/hearthrack-sdk'
import type { ScreenId, Usage } from '@/lib/nav'

const hearthrack = createHearthrackClient()

/**
 * A read that says "used" or "not used". A 404 from the apiserver (CRD or
 * integration absent) is "not used"; any other failure is unknown.
 */
export async function usageOf(read: () => Promise<boolean>): Promise<Usage> {
  try {
    return (await read()) ? 'used' : 'unused'
  } catch (e) {
    return e instanceof HearthrackAPIError && e.statusCode === 404 ? 'unused' : 'unknown'
  }
}

/** Used if any part is used; unused only if every part is definitely unused. */
export function anyUsed(parts: Usage[]): Usage {
  if (parts.includes('used')) return 'used'
  return parts.every((p) => p === 'unused') ? 'unused' : 'unknown'
}

// Only the « Avancé » screens with a cheap yes/no read of the apiserver. The
// others are never probed and never hidden: they have something to show on any
// cluster, or (GPU, burst buffer, racks) reading them means scraping exporters
// on every node or listing all pods.
export const PROBES: Partial<Record<ScreenId, () => Promise<Usage>>> = {
  scheduling: async () =>
    anyUsed(
      await Promise.all([
        usageOf(async () => (await hearthrack.scheduler.listPolicies()).items.length > 0),
        usageOf(async () => (await hearthrack.resources.listServiceClasses()).items.length > 0),
        usageOf(async () => (await hearthrack.cluster.volcano()).queues.length > 0),
      ]),
    ),
  lineage: () => usageOf(async () => (await hearthrack.cluster.workflows()).length > 0),
  'provisioned-nodes': () => usageOf(async () => (await hearthrack.nodes.list()).items.length > 0),
}

/**
 * Which « Avancé » screens the cluster uses, read once per page load.
 * Absent means not probed or not read yet, which `shownInMenu` treats as shown.
 */
export function useMenuUsage(): Partial<Record<ScreenId, Usage>> {
  // Called by the shell, not the menu: on a phone the menu remounts each time its sheet opens.
  const [usage, setUsage] = useState<Partial<Record<ScreenId, Usage>>>({})
  useEffect(() => {
    let cancelled = false
    for (const [screen, probe] of Object.entries(PROBES)) {
      void probe().then((u) => {
        if (!cancelled) setUsage((prev) => ({ ...prev, [screen]: u }))
      })
    }
    return () => {
      cancelled = true
    }
  }, [])
  return usage
}
