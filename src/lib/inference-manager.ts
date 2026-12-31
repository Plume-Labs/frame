// The Inference screen's model manager: what each model takes, what an instance runs,
// and how a change goes. Pure, so that it can be tested: vitest runs no `.tsx` here.

import type { MessageKey } from '@/i18n'

import type { ModelFile, ModelKind } from './huggingface'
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
  gpus: { namespace?: string; pod?: string; memUsedMB?: number }[],
  namespace: string,
  pod: string | undefined,
): number | undefined {
  const held = gpus.filter((g) => pod && g.pod === pod && g.namespace === namespace)
  const used = held.flatMap((g) => g.memUsedMB ?? [])
  return used.length ? used.reduce((a, b) => a + b, 0) / 1024 : undefined
}

export function formatAmount(n: number, locale: string): string {
  return n.toLocaleString(locale, { maximumFractionDigits: 1 })
}

/** `status.metrics` of a HearthService: every figure is optional, an absent one is not zero. */
export interface EngineMetrics {
  observedAt?: string
  gpuName?: string
  gpuUtilPercent?: number
  gpuMemoryUsedMiB?: number
  gpuMemoryTotalMiB?: number
  queued?: number
  running?: number
  parallel?: number
  tokensPerSecond?: number
}

/** A HearthService of type inference, as the manager reads it. */
export interface InferenceInstanceCR {
  metadata: { name: string; namespace: string; generation?: number; resourceVersion?: string; uid?: string }
  spec: { type?: string; parameters?: Record<string, string> }
  status?: {
    observedGeneration?: number
    conditions?: { type: string; status: string; reason?: string; message?: string; observedGeneration?: number; lastTransitionTime?: string }[]
    /** What the engine last said of its load, as the manager summarized it (status.metrics). */
    metrics?: EngineMetrics
    rollout?: {
      lastGood?: { parameters?: Record<string, string> }
      trying?: { settings: string; since: string }
      failed?: { settings: string; since: string; message?: string; restored?: boolean }
      pending?: { code: string; changes?: string[] }
      served?: string[]
    }
  }
}

/** Whether an instance was added beside the others, and so may be removed. */
export function isAdded(i: InferenceInstanceCR): boolean {
  return !!i.spec.parameters?.placement && !i.spec.parameters.adopt
}

/** An added model's name on screen: its model's, and its own once the two differ. */
export function addedTitle(model: string | undefined, name: string): string {
  if (!model) return name
  return instanceName(model, []) === name ? model : `${model} (${name})`
}

/** An instance to add. */
export interface AddedModel {
  namespace: string
  name: string
  serviceClass: string
  parameters: Record<string, string>
}

export function addedBody(a: AddedModel) {
  return {
    apiVersion: 'services.hearthrack.com/v1beta1',
    kind: 'HearthService',
    metadata: { name: a.name, namespace: a.namespace },
    spec: { type: 'inference', serviceClass: a.serviceClass, parameters: a.parameters },
  }
}

/** A name nobody has, that a Service takes: it is the model's address, and its alias. */
export function instanceName(model: string, taken: string[]): string {
  const slug = model.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+/, '')
  const base = (/^[a-z]/.test(slug) ? slug : `m-${slug}`).slice(0, 40).replace(/-+$/, '')
  for (let n = 1; ; n++) {
    const name = n === 1 ? base : `${base}-${n}`
    if (!taken.includes(name)) return name
  }
}

/** A machine a model may be added to. */
export interface Server {
  name: string
  serviceClass: string
  freeGiB?: number
  /** It holds a card. */
  card: boolean
  /** The models that run there. */
  models: string[]
}

/** Where to offer a model first: not beside another, then where memory is free. */
export function bySpace(servers: Server[]): Server[] {
  return [...servers].sort((a, b) => Math.sign(a.models.length) - Math.sign(b.models.length) || (b.freeGiB ?? 0) - (a.freeGiB ?? 0))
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

/** Whether an instance's parameters are still those the user set out from. */
export function unchangedSince(opened: Record<string, string>, now: Record<string, string>): boolean {
  return Object.keys(parameterPatch(opened, now)).length === 0
}

// ── Whether it fits ──────────────────────────────────────────────────────────

export interface Verdict {
  fits: boolean
  /** What does not, or why nobody can say. */
  over?: 'gpu' | 'memory' | 'cpu' | 'place'
  refusal?: string
  memMiB?: number
  cpu?: number
  gpuMiB?: number
  gpuLimitMiB?: number
}

/** What the rest of the machine leaves, in GiB and threads; undefined is not measured. */
export interface Room {
  memGiB?: number
  cpu?: number
}

const ESTIMATE = /inference estimate: gpu (\d+)Mi of (\d+)Mi, memory (\d+)Mi, cpu (\d+)/
const NO_FIT = /inference estimate: does not fit: (.*)"/s
// What a placed instance is refused for: internal/services/provider/inference/placement_test.go.
const NO_PLACE = /not set aside for new models|namespaces "[^"]*" not found/
const SHORT = /needs \S+ of (memory|cpu) and node \S+ has \S+ left/
const TOO_BIG = /needs (\d+)Mi\b.*\bGPU has (\d+)Mi/s

/**
 * The server's answer to a dry run, as a verdict. The card's is admission's own: this
 * reads it and computes nothing. Neither an estimate nor a refusal is no verdict, which
 * does not fit: the button stays shut.
 */
export function verdictOf(answer: { warning?: string | null; error?: string }, room: Room = {}): Verdict {
  if (answer.error !== undefined) {
    if (NO_PLACE.test(answer.error)) return { fits: false, over: 'place' }
    const short = SHORT.exec(answer.error)
    if (short) return { fits: false, over: short[1] as 'memory' | 'cpu', refusal: short[0] }
    const m = TOO_BIG.exec(answer.error)
    return m
      ? { fits: false, over: 'gpu', gpuMiB: Number(m[1]), gpuLimitMiB: Number(m[2]) }
      : { fits: false, refusal: answer.error }
  }
  const none = NO_FIT.exec(answer.warning ?? '')
  if (none) return verdictOf({ error: none[1].replace(/\\(.)/g, '$1') })
  const m = ESTIMATE.exec(answer.warning ?? '')
  if (!m) return { fits: false, refusal: '' }
  const [gpuMiB, gpuLimitMiB, memMiB, cpu] = m.slice(1).map(Number)
  let over: Verdict['over']
  if (room.memGiB !== undefined && memMiB / 1024 > room.memGiB) over = 'memory'
  else if (room.cpu !== undefined && cpu > room.cpu) over = 'cpu'
  return { fits: !over, over, gpuMiB, gpuLimitMiB, memMiB, cpu }
}

// ── Applying it ──────────────────────────────────────────────────────────────

export interface ChangeClient {
  get(namespace: string, name: string): Promise<InferenceInstanceCR>
  /** Refused with a 409 if the instance is no longer the one given. */
  patch(i: InferenceInstanceCR, params: Record<string, string | null>): Promise<InferenceInstanceCR>
}

const FLAGS: Record<string, string[]> = {
  contextLength: ['--ctx-size'],
  parallel: ['--parallel'],
  threads: ['--threads'],
  reasoningBudget: ['--reasoning-budget'],
  images: ['--mmproj', '--no-mmproj'],
  // What differs from one model to the next, when it was made by newModel.
  model: [
    '--hf-repo', '--model', '--ctx-size', '--parallel', '--threads', '--reasoning-budget', '--mmproj', '--no-mmproj',
    '--cache-type-k', '--cache-type-v', '--n-cpu-moe', '--gpu-layers', '--jinja', '--metrics',
  ],
}

/**
 * What the operator would change that the user was not told of: neither listed on the
 * screen, nor what the settings they moved are for.
 */
export function unexpectedChanges(changes: string[], shown: string[], params: Record<string, string | null>): string[] {
  const flags = new Set(Object.keys(params).flatMap((k) => FLAGS[k] ?? []))
  return changes.filter((c) => !shown.includes(c) && !flags.has(c.split(':')[0]))
}

/** The change is more than the user was told of: they say whether to go on. */
export class UnexpectedError extends Error {
  constructor(readonly changes: string[]) {
    super('unexpected changes')
  }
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
 * if anyone else changes either, or it does more than `shown` and what was moved, nothing
 * is approved.
 *
 * Returns the generation to follow.
 */
export async function submitChange(
  c: ChangeClient,
  i: InferenceInstanceCR,
  params: Record<string, string | null>,
  shown: string[],
  sleep: (ms: number) => Promise<void>,
  tries = 60,
): Promise<number> {
  let now = await c.patch(i, { ...params, acceptChanges: null })
  const generation = now.metadata.generation ?? 0
  for (let n = 0; n < tries; n++) {
    if (now.metadata.generation !== generation) throw new ChangeError('mgr.err.moved')
    if ((now.status?.observedGeneration ?? 0) >= generation) {
      const pending = now.status?.rollout?.pending
      if (!pending?.code) return generation
      const more = unexpectedChanges(pending.changes ?? [], shown, params)
      if (more.length) throw new UnexpectedError(more)
      try {
        return (await c.patch(now, { acceptChanges: pending.code })).metadata.generation ?? 0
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

/** Puts back the settings a change stored, unless someone changed them since. */
export async function undoChange(
  c: ChangeClient,
  i: InferenceInstanceCR,
  stored: Record<string, string>,
  opened: Record<string, string>,
): Promise<void> {
  const now = await c.get(i.metadata.namespace, i.metadata.name)
  if (!unchangedSince(stored, now.spec.parameters ?? {})) throw new ChangeError('mgr.err.moved')
  await c.patch(now, parameterPatch(stored, opened))
}

export function readyOf(i: InferenceInstanceCR) {
  return i.status?.conditions?.find((c) => c.type === 'Ready')
}

/**
 * What only a person can lift, in the operator's words, which say how. The Deployment
 * shows nothing of it: internal/services/provider/inference/strata.go, checkStrataVolume.
 */
export function blockedBy(i: InferenceInstanceCR | undefined): string | undefined {
  const ready = i && readyOf(i)
  return ready?.status === 'False' && ready.reason === 'VolumeNotDedicated' ? ready.message : undefined
}

export interface Progress {
  phase: 'running' | 'done' | 'rollingBack' | 'rolledBack' | 'stopped' | 'refused'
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
  if (ready.reason === 'Stopped' && ro?.failed) return { phase: 'stopped', step: 2, message: ro.failed.message }
  if (ro?.failed) {
    return { phase: ready.status === 'True' ? 'rolledBack' : 'rollingBack', step: 2, message: ro.failed.message }
  }
  if (ready.status === 'True') return { phase: 'done', step: 3 }
  if (ro?.trying) return { phase: 'running', step: ready.reason === 'Trying' ? 2 : 1 }
  // A restart: the pods are on their way, nothing is tried and nothing is refused.
  if (ready.reason === 'RolloutInProgress') return { phase: 'running', step: 1 }
  // That one gives the approval code, which is the console's to handle.
  return { phase: 'refused', step: 0, message: ready.reason === 'TemplateDiffers' ? undefined : ready.message }
}

// ── Another model ────────────────────────────────────────────────────────────

export type EngineName = 'llama.cpp' | 'vLLM' | 'TEI' | 'Whisper' | 'Piper'

export interface EngineOffer {
  name: EngineName
  /** Why it is the one, or why it cannot be. */
  why: MessageKey
  available: boolean
}

/**
 * The engines for a kind of model. Hearthrack changes the model of llama.cpp only: the
 * others' servers are watched, restarted and stopped, and no more.
 */
export function enginesFor(kind: ModelKind): EngineOffer[] {
  const only = (name: EngineName): EngineOffer => ({ name, why: 'mgr.engine.pilotOnly', available: false })
  switch (kind) {
    case 'chat':
      return [
        { name: 'llama.cpp', why: 'mgr.engine.llamacpp', available: true },
        { name: 'vLLM', why: 'mgr.engine.vllm', available: false },
      ]
    case 'search':
      return [only('TEI')]
    case 'voice':
      return [only('Whisper'), only('Piper')]
  }
}

export interface NewModel {
  name: string
  spec: Record<string, unknown>
  maxContextK: number
  vision: boolean
}

/** A name for the catalog, from the repository and the quantisation. */
export function catalogName(hfRepo: string): string {
  return hfRepo
    .toLowerCase()
    .replace(/-gguf(?=:|$)/, '')
    .replace(/[^a-z0-9.]+/g, '-')
    .slice(0, 63)
    .replace(/^[^a-z0-9]+|[^a-z0-9]+$/g, '')
}

/**
 * The catalog entry for a model found on Hugging Face, beside the one that runs: the same
 * server image, and the cache and threads that suit this card. The flags are these two and
 * no other: none comes from what was found.
 */
export function newModel(file: ModelFile, running: CatalogModel | undefined): NewModel {
  const maxContextK = Math.max(LIMITS.contextK[0], Math.min(LIMITS.contextK[1], Math.floor(file.maxContext / 1024)))
  const spec: Record<string, unknown> = {
    weightsMiB: file.weightsMiB,
    layers: file.layers,
    kvHeads: file.kvHeads,
    headDim: file.headDim,
    hfRepo: file.hfRepo,
    contextLength: maxContextK * 1024,
    extraArgs: ['--jinja', '--metrics'],
  }
  if (running?.image) spec.image = running.image
  if (running?.kvCacheType) spec.kvCacheType = running.kvCacheType
  for (const k of ['threads', 'parallel'] as const) if (running?.[k]) spec[k] = Number(running[k])
  if (file.experts) {
    spec.cpuMoELayers = file.experts.layers
    spec.hostMemoryMiB = file.experts.hostMemoryMiB
  }
  return { name: catalogName(file.hfRepo), spec, maxContextK, vision: file.vision }
}

/** Contexts to try, longest first: the first that fits is where the slider starts. */
export function contextsToTry(maxK: number): number[] {
  const out: number[] = []
  for (let k = maxK; k > LIMITS.contextK[0]; k = Math.max(LIMITS.contextK[0], Math.floor(k / 16) * 8)) out.push(k)
  return [...out, LIMITS.contextK[0]]
}
