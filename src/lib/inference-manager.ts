// The Inference screen's model manager: what each model takes, what an instance runs,
// and how a change goes. Pure, so that it can be tested: vitest runs no `.tsx` here.

/** One bar: what each model takes, then everything else on the machine. */
export interface Gauge {
  total: number
  used: number
  parts: number[]
  rest: number
}

/**
 * Null when the machine was not measured: a bar is drawn from readings or not at all.
 * A model without a reading has no part of its own, and counts in the rest.
 */
export function gauge(total: number | undefined, used: number | undefined, parts: (number | undefined)[]): Gauge | null {
  if (!total || used === undefined) return null
  const known = parts.map((p) => p ?? 0)
  return { total, used, parts: known, rest: Math.max(0, used - known.reduce((a, b) => a + b, 0)) }
}

/** The card's memory, in GiB, when its exporter says this pod holds it. */
export function gpuOf(
  gpus: { namespace?: string; pod?: string; memUsedMB: number }[],
  namespace: string,
  pod: string | undefined,
): number | undefined {
  const held = gpus.filter((g) => pod && g.pod === pod && g.namespace === namespace)
  return held.length ? held.reduce((n, g) => n + g.memUsedMB, 0) / 1024 : undefined
}

export function formatAmount(n: number, locale: string): string {
  return n.toLocaleString(locale, { maximumFractionDigits: 1 })
}

/** A FrameService of type inference, as the manager reads it. */
export interface InferenceInstanceCR {
  metadata: { name: string; namespace: string; generation?: number; resourceVersion?: string }
  spec: { type?: string; parameters?: Record<string, string> }
  status?: {
    observedGeneration?: number
    conditions?: { type: string; status: string; reason?: string; message?: string; observedGeneration?: number }[]
    rollout?: {
      lastGood?: { parameters?: Record<string, string> }
      trying?: { settings: string; since: string }
      failed?: { settings: string; since: string; message?: string; restored?: boolean }
      pending?: { code: string; changes?: string[] }
      served?: string[]
    }
  }
}

/** Models that answered here, so are in the cache, and that are not running. */
export function downloaded(instance: InferenceInstanceCR | undefined, catalog: string[]): string[] {
  const running = instance?.status?.rollout?.lastGood?.parameters?.model ?? instance?.spec.parameters?.model
  return (instance?.status?.rollout?.served ?? []).filter((m) => m !== running && catalog.includes(m))
}
