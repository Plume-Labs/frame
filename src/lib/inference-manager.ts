// The Inference screen's model manager: what each model takes, what an instance runs,
// and how a change goes. Pure, so that it can be tested: vitest runs no `.tsx` here.

import type { ModelSettings } from './inference-models'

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

// ── What an instance is tuned by ─────────────────────────────────────────────

/** A catalog entry as `toInferenceModel` reads it: every option, as a string. */
export type CatalogModel = { name: string; image?: string; hfRepo?: string; mmproj?: string } & Partial<ModelSettings>

export interface Tuning {
  /** Thousands (1024) of tokens. */
  contextK: number
  parallel: number
  threads: number
  /** Tokens; -1 is no limit, and undefined the server's own choice. */
  reasoning: number | undefined
  images: boolean
}

export const LIMITS = { contextK: [8, 128, 8], parallel: [1, 8, 1], threads: [1, 24, 1], reasoning: [0, 8000, 500] } as const

/**
 * What to start from: the settings that run. After a rollback the spec still holds the
 * ones that failed.
 */
export function runningParameters(i: InferenceInstanceCR): Record<string, string> {
  const ro = i.status?.rollout
  return { ...((ro?.failed && ro.lastGood?.parameters) || i.spec.parameters) }
}

export function tuningOf(params: Record<string, string>, m: CatalogModel | undefined): Tuning {
  const num = (p: string | undefined, d: string | undefined, fallback: number) => Number(p || d) || fallback
  const reasoning = params.reasoningBudget ?? m?.reasoningBudget
  return {
    contextK: num(params.contextLength, m?.contextLength, 4096) / 1024,
    parallel: num(params.parallel, m?.parallel, 1),
    threads: num(params.threads, m?.threads, 4),
    reasoning: reasoning === undefined || reasoning === '' ? undefined : Number(reasoning),
    images: params.images !== 'false',
  }
}

/** The parameters of `next`, where it moved: a slider nobody touched writes nothing. */
export function tunedParameters(params: Record<string, string>, from: Tuning, next: Tuning): Record<string, string> {
  const out = { ...params }
  delete out.acceptChanges
  if (next.contextK !== from.contextK) out.contextLength = String(Math.round(next.contextK * 1024))
  if (next.parallel !== from.parallel) out.parallel = String(next.parallel)
  if (next.threads !== from.threads) out.threads = String(next.threads)
  if (next.reasoning !== from.reasoning && next.reasoning !== undefined) out.reasoningBudget = String(next.reasoning)
  if (next.images !== from.images) out.images = String(next.images)
  return out
}

/** The same model's parameters for another one: its own defaults, in the same place. */
export function parametersFor(params: Record<string, string>, model: string): Record<string, string> {
  const out: Record<string, string> = { ...params, model }
  for (const k of ['acceptChanges', 'contextLength', 'parallel', 'threads', 'reasoningBudget', 'images']) delete out[k]
  return out
}

/** A merge patch from what is stored: null removes. Never the approval, which is its own write. */
export function parameterPatch(stored: Record<string, string>, next: Record<string, string>): Record<string, string | null> {
  const out: Record<string, string | null> = {}
  for (const k of new Set([...Object.keys(stored), ...Object.keys(next)])) {
    if (k !== 'acceptChanges' && stored[k] !== next[k]) out[k] = next[k] ?? null
  }
  return out
}

// ── Whether it fits ──────────────────────────────────────────────────────────

export interface Verdict {
  fits: boolean
  /** What does not, or why nobody can say. */
  over?: 'gpu' | 'memory' | 'cpu'
  refusal?: string
  gpuMiB?: number
  gpuLimitMiB?: number
}

/** What the rest of the machine leaves, in GiB and threads; undefined is not measured. */
export interface Room {
  memGiB?: number
  cpu?: number
}

const ESTIMATE = /inference estimate: gpu (\d+)Mi of (\d+)Mi, memory (\d+)Mi, cpu (\d+)/
const TOO_BIG = /needs (\d+)Mi\b.*\bGPU has (\d+)Mi/s

/**
 * The server's answer to a dry run, as a verdict. The card's is admission's own: this
 * reads it and computes nothing. Neither an estimate nor a refusal is no verdict, which
 * does not fit: the button stays shut.
 */
export function verdictOf(answer: { warning?: string | null; error?: string }, room: Room = {}): Verdict {
  if (answer.error !== undefined) {
    const m = TOO_BIG.exec(answer.error)
    return m
      ? { fits: false, over: 'gpu', gpuMiB: Number(m[1]), gpuLimitMiB: Number(m[2]) }
      : { fits: false, refusal: answer.error }
  }
  const m = ESTIMATE.exec(answer.warning ?? '')
  if (!m) return { fits: false, refusal: '' }
  const [gpuMiB, gpuLimitMiB, memMiB, cpu] = m.slice(1).map(Number)
  let over: Verdict['over']
  if (room.memGiB !== undefined && memMiB / 1024 > room.memGiB) over = 'memory'
  else if (room.cpu !== undefined && cpu > room.cpu) over = 'cpu'
  return { fits: !over, over, gpuMiB, gpuLimitMiB }
}

// ── Applying it ──────────────────────────────────────────────────────────────

export interface ChangeClient {
  get(namespace: string, name: string): Promise<InferenceInstanceCR>
  /** Refused with a 409 if the instance is no longer the one given. */
  patch(i: InferenceInstanceCR, params: Record<string, string | null>): Promise<InferenceInstanceCR>
}

/** Someone else changed the instance meanwhile, or the operator does not answer. */
export class ChangeError extends Error {
  constructor(readonly key: 'mgr.err.moved' | 'mgr.err.slow') {
    super(key)
  }
}

/**
 * Writes the settings, then approves the one change they make: the confirmation the user
 * just gave. The code is the operator's, for these settings on the server as it stands;
 * if anyone else changes either, nothing is approved.
 *
 * Returns the generation to follow.
 */
export async function submitChange(
  c: ChangeClient,
  i: InferenceInstanceCR,
  params: Record<string, string | null>,
  sleep: (ms: number) => Promise<void>,
  tries = 60,
): Promise<number> {
  let now = await c.patch(i, { ...params, acceptChanges: null })
  const generation = now.metadata.generation ?? 0
  for (let n = 0; n < tries; n++) {
    if (now.metadata.generation !== generation) throw new ChangeError('mgr.err.moved')
    if ((now.status?.observedGeneration ?? 0) >= generation) {
      const code = now.status?.rollout?.pending?.code
      if (!code) return generation
      try {
        return (await c.patch(now, { acceptChanges: code })).metadata.generation ?? 0
      } catch (e) {
        // The operator wrote status in between: look again.
        if ((e as { statusCode?: number } | null)?.statusCode !== 409) throw e
      }
    }
    await sleep(1500)
    now = await c.get(i.metadata.namespace, i.metadata.name)
  }
  throw new ChangeError('mgr.err.slow')
}

export function readyOf(i: InferenceInstanceCR) {
  return i.status?.conditions?.find((c) => c.type === 'Ready')
}

export interface Progress {
  phase: 'running' | 'done' | 'rollingBack' | 'rolledBack' | 'refused'
  /** Stopping, loading, trying, serving. */
  step: 0 | 1 | 2 | 3
  /** The operator's own words, for the details. */
  message?: string
}

/** Where the change of that generation is. */
export function progressOf(i: InferenceInstanceCR, generation: number): Progress {
  const ready = readyOf(i)
  if ((i.status?.observedGeneration ?? 0) < generation || !ready) return { phase: 'running', step: 0 }
  const ro = i.status?.rollout
  if (ready.reason === 'RollingBack') return { phase: 'rollingBack', step: 2, message: ro?.failed?.message }
  if (ro?.failed) {
    return { phase: ready.status === 'True' ? 'rolledBack' : 'rollingBack', step: 2, message: ro.failed.message }
  }
  if (ready.status === 'True') return { phase: 'done', step: 3 }
  if (ro?.trying) return { phase: 'running', step: ready.reason === 'Trying' ? 2 : 1 }
  // That one gives the approval code, which is the console's to handle.
  return { phase: 'refused', step: 0, message: ready.reason === 'TemplateDiffers' ? undefined : ready.message }
}
