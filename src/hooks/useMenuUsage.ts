import { useEffect, useState } from 'react'
import { createFrameClient, FrameAPIError } from '@/lib/frame-sdk'
import type { ScreenId, Usage } from '@/lib/nav'

const frame = createFrameClient()

/**
 * A read that says "used" or "not used". A 404 from the apiserver (CRD or
 * integration absent) is "not used"; any other failure is unknown. Pass
 * `answeredOnly` for a read that makes up its own 404 out of a failed scrape
 * or a pod not ready yet: there only an answer counts.
 */
export async function usageOf(read: () => Promise<boolean>, answeredOnly = false): Promise<Usage> {
  try {
    return (await read()) ? 'used' : 'unused'
  } catch (e) {
    return !answeredOnly && e instanceof FrameAPIError && e.statusCode === 404 ? 'unused' : 'unknown'
  }
}

/** Used if any part is used; unused only if every part is definitely unused. */
export function anyUsed(parts: Usage[]): Usage {
  if (parts.includes('used')) return 'used'
  return parts.every((p) => p === 'unused') ? 'unused' : 'unknown'
}

// Only the « Avancé » screens with a clean yes/no read. The others (node
// tuning, network, placement, capacity) have something to show on any
// cluster, so they are never probed and never hidden.
const PROBES: Partial<Record<ScreenId, () => Promise<Usage>>> = {
  scheduling: async () =>
    anyUsed(
      await Promise.all([
        usageOf(async () => (await frame.scheduler.listPolicies()).items.length > 0),
        usageOf(async () => (await frame.resources.listServiceClasses()).items.length > 0),
        usageOf(async () => (await frame.cluster.volcano()).queues.length > 0),
      ]),
    ),
  // Both throw a 404 of their own when no exporter answered, which may be a
  // scrape that failed: only "answered, none" hides them.
  'burst-buffer': () => usageOf(async () => (await frame.cluster.burstBuffer()).length > 0, true),
  racks: () => usageOf(async () => (await frame.cluster.racks()).some((r) => r.name !== 'unracked' || !!r.physical)),
  lineage: () => usageOf(async () => (await frame.cluster.workflows()).length > 0),
  gpu: () => usageOf(async () => (await frame.cluster.gpus()).length > 0, true),
  'provisioned-nodes': () => usageOf(async () => (await frame.nodes.list()).items.length > 0),
}

/**
 * Which « Avancé » screens the cluster uses, read once per sign-in: the menu
 * must not poll the node exporters or DCGM on every page. Absent means not
 * read yet, which `shownInMenu` treats as shown.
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
