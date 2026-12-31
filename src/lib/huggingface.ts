// Finding a model on Hugging Face, from the browser.
//
// The operator fetches nothing it is told to: a search from the cluster would be a way
// to make it call any address. The browser calls one host, and the store it redirects a
// file's bytes to, with no credentials, bounded in time and in size; what comes back is data, shown as text. Nothing here is trusted
// further on: the apiserver checks the repository's name, and the size, again.

export const HOST = 'https://huggingface.co'
const TIMEOUT_MS = 8000
const MAX_RESULTS = 10
/** Enough for the header of any GGUF in use, whose tokenizer is most of it. */
const MAX_HEADER = 48 << 20
const REPO = /^[A-Za-z0-9][A-Za-z0-9._-]{0,95}\/[A-Za-z0-9][A-Za-z0-9._-]{0,95}$/

export type ModelKind = 'chat' | 'search' | 'voice'

export interface FoundModel {
  id: string
  kind: ModelKind
}

/** What an InferenceModel needs to know of a model, read off its file. */
export interface ModelFile {
  hfRepo: string
  weightsMiB: number
  layers: number
  kvHeads: number
  headDim: number
  maxContext: number
  vision: boolean
  /** A mixture of experts: they stay in the server's memory. */
  experts?: { layers: number; hostMemoryMiB: number }
}

/** Why a model cannot be used, as a message key. */
export class ModelFileError extends Error {
  constructor(readonly key: 'mgr.hf.noFile' | 'mgr.hf.unreadable' | 'mgr.hf.split') {
    super(key)
  }
}

async function get(path: string, init: RequestInit = {}): Promise<Response> {
  const res = await fetch(HOST + path, {
    ...init,
    credentials: 'omit',
    referrerPolicy: 'no-referrer',
    signal: AbortSignal.timeout(init.headers ? TIMEOUT_MS * 8 : TIMEOUT_MS),
  })
  if (!res.ok) throw new Error(`huggingface.co: ${res.status}`)
  return res
}

const PIPELINE: Record<string, ModelKind> = {
  'feature-extraction': 'search',
  'sentence-similarity': 'search',
  'automatic-speech-recognition': 'voice',
  'text-to-speech': 'voice',
}
const FILTER: Record<ModelKind, string> = {
  chat: 'filter=gguf',
  search: 'pipeline_tag=feature-extraction',
  voice: 'pipeline_tag=automatic-speech-recognition',
}

/** What a search returned, of which only what is expected is kept. */
export function readSearch(body: unknown): FoundModel[] {
  if (!Array.isArray(body)) return []
  const out: FoundModel[] = []
  for (const m of body.slice(0, MAX_RESULTS) as Record<string, unknown>[]) {
    const id = m?.id
    if (typeof id !== 'string' || !REPO.test(id)) continue
    const known = typeof m.pipeline_tag === 'string' ? PIPELINE[m.pipeline_tag] : undefined
    if (known) out.push({ id, kind: known })
    else if (Array.isArray(m.tags) && m.tags.includes('gguf')) out.push({ id, kind: 'chat' })
  }
  return out
}

export async function searchModels(query: string, kind: ModelKind | ''): Promise<FoundModel[]> {
  const q = new URLSearchParams({ search: query.trim().slice(0, 100), limit: String(MAX_RESULTS), sort: 'downloads' })
  return readSearch(await (await get(`/api/models?${q}&${FILTER[kind || 'chat']}`)).json())
}

// ── Which file ───────────────────────────────────────────────────────────────

const PREFERRED = ['Q4_K_M', 'UD-Q4_K_M', 'UD-Q4_K_XL', 'Q4_K_XL', 'Q4_K_S', 'Q4_0', 'Q5_K_M', 'Q3_K_M', 'Q8_0']

/** The quantisation to take: a common middle ground, or the smallest there is. */
export function pickFile(body: unknown): { path: string; quant: string; bytes: number; parts: number; visionBytes: number } | null {
  const siblings = (body as { siblings?: unknown } | null)?.siblings
  if (!Array.isArray(siblings)) return null
  // One file or a set of parts; a repository may hold both of the same thing.
  const files = new Map<string, { quant: string; path: string; bytes: number; parts: number; split: boolean }>()
  let visionBytes = 0
  for (const s of siblings as Record<string, unknown>[]) {
    const { rfilename: path, size } = s ?? {}
    if (typeof path !== 'string' || typeof size !== 'number' || !path.endsWith('.gguf') || path.split('/').includes('..')) continue
    if (/mmproj/i.test(path)) {
      visionBytes = Math.max(visionBytes, size)
      continue
    }
    const m = /^(.*?(?:^|[-._/])((?:UD-)?I?Q[0-9][A-Z0-9_]*))(-[0-9]{5}-of-[0-9]{5})?\.gguf$/i.exec(path)
    if (!m || /imatrix/i.test(path)) continue
    const [, stem, quant, part] = m
    const key = `${stem}${part ? '/split' : ''}`
    const q = files.get(key) ?? { quant, path, bytes: 0, parts: 0, split: !!part }
    files.set(key, { ...q, path: path < q.path ? path : q.path, bytes: q.bytes + size, parts: q.parts + 1 })
  }
  // The whole file first, then the larger: an estimate errs that way.
  const all = [...files.values()].sort((a, b) => Number(a.split) - Number(b.split) || b.bytes - a.bytes)
  const picked =
    PREFERRED.map((p) => all.find((f) => f.quant.toUpperCase() === p)).find(Boolean) ?? all.sort((a, b) => a.bytes - b.bytes)[0]
  return picked ? { quant: picked.quant, path: picked.path, bytes: picked.bytes, parts: picked.parts, visionBytes } : null
}

// ── The file's own header ────────────────────────────────────────────────────

/** The header goes on past what was read. */
export class NeedMore extends Error {}

export interface Header {
  layers: number
  kvHeads: number
  headDim: number
  maxContext: number
  experts: number
  /** What the experts' tensors take, when asked. */
  expertBytes: number
}

const SIZES: Record<number, number> = { 0: 1, 1: 1, 2: 2, 3: 2, 4: 4, 5: 4, 6: 4, 7: 1, 10: 8, 11: 8, 12: 8 }

/**
 * Reads a GGUF header (github.com/ggml-org/ggml/blob/master/docs/gguf.md). The bytes are
 * a stranger's: every length is checked against what was read, and every count bounded.
 */
export function readHeader(bytes: Uint8Array, fileBytes: number): Header {
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength)
  let at = 0
  const take = (n: number) => {
    if (at + n > bytes.byteLength) throw new NeedMore()
    at += n
    return at - n
  }
  const u32 = () => view.getUint32(take(4), true)
  const u64 = (max: number) => {
    const n = view.getBigUint64(take(8), true)
    if (n > BigInt(max)) throw new ModelFileError('mgr.hf.unreadable')
    return Number(n)
  }
  const text = () => {
    const n = u64(MAX_HEADER)
    const start = take(n)
    return n > 256 ? '' : new TextDecoder().decode(bytes.subarray(start, at))
  }
  const value = (type: number): number | string => {
    if (type === 8) return text()
    const size = SIZES[type]
    if (!size) throw new ModelFileError('mgr.hf.unreadable')
    const p = take(size)
    if (type === 4) return view.getUint32(p, true)
    if (type === 5) return view.getInt32(p, true)
    if (type === 10 || type === 11) return Number(view.getBigInt64(p, true))
    return 0
  }

  if (u32() !== 0x46554747 || u32() < 2) throw new ModelFileError('mgr.hf.unreadable')
  const tensors = u64(1 << 17)
  const pairs = u64(1 << 14)
  const meta = new Map<string, number | string | number[]>()
  for (let i = 0; i < pairs; i++) {
    const key = text()
    const type = u32()
    if (type !== 9) {
      meta.set(key, value(type))
      continue
    }
    const of = u32()
    const n = u64(1 << 24)
    if (of === 8) for (let j = 0; j < n; j++) take(u64(MAX_HEADER))
    else if (n <= 1024) meta.set(key, Array.from({ length: n }, () => Number(value(of))))
    else take(n * (SIZES[of] ?? MAX_HEADER))
  }

  const arch = String(meta.get('general.architecture') ?? '')
  const list = (k: string) => {
    const v = meta.get(`${arch}.${k}`)
    return Array.isArray(v) ? v : typeof v === 'number' ? [v] : []
  }
  const most = (k: string) => Math.max(0, ...list(k))
  const perLayer = list('attention.head_count_kv')
  const heads = most('attention.head_count')
  const layers = perLayer.length > 1 ? perLayer.filter((n) => n > 0).length : most('block_count')
  const kvHeads = most('attention.head_count_kv') || heads
  const headDim = most('attention.key_length') || Math.ceil(most('embedding_length') / heads)
  const maxContext = most('context_length')
  if (![layers, kvHeads, headDim, maxContext].every((n) => Number.isInteger(n) && n > 0)) {
    throw new ModelFileError('mgr.hf.unreadable')
  }
  const experts = most('expert_count')

  let expertBytes = 0
  if (experts > 0) {
    const all: { name: string; offset: number }[] = []
    for (let i = 0; i < tensors; i++) {
      const name = text()
      const dims = u32()
      if (dims > 8) throw new ModelFileError('mgr.hf.unreadable')
      take(8 * dims + 4)
      all.push({ name, offset: u64(Number.MAX_SAFE_INTEGER) })
    }
    const align = most0(meta.get('general.alignment')) || 32
    const data = Math.ceil(at / align) * align
    all.sort((a, b) => a.offset - b.offset)
    all.forEach((x, i) => {
      if (/_exps\./.test(x.name)) expertBytes += (all[i + 1]?.offset ?? fileBytes - data) - x.offset
    })
  }
  return { layers, kvHeads, headDim, maxContext, experts, expertBytes }
}

function most0(v: number | string | number[] | undefined): number {
  return typeof v === 'number' ? v : 0
}

const MIB = 1 << 20

/** Reads a model's file: its name, what it takes, and what it can do. */
export async function readModel(id: string): Promise<ModelFile> {
  if (!REPO.test(id)) throw new ModelFileError('mgr.hf.noFile')
  const file = pickFile(await (await get(`/api/models/${id}?blobs=true`)).json())
  if (!file) throw new ModelFileError('mgr.hf.noFile')
  const path = `/${id}/resolve/main/${file.path.split('/').map(encodeURIComponent).join('/')}`
  let header: Header | undefined
  for (let size = MIB; !header; size *= 4) {
    const end = Math.min(size, MAX_HEADER)
    const res = await get(path, { headers: { Range: `bytes=0-${end - 1}` } })
    // Without the range, this would be the whole model.
    if (res.status !== 206) throw new ModelFileError('mgr.hf.unreadable')
    try {
      header = readHeader(new Uint8Array(await res.arrayBuffer()), file.bytes)
    } catch (e) {
      if (!(e instanceof NeedMore) || end === MAX_HEADER) throw e instanceof NeedMore ? new ModelFileError('mgr.hf.unreadable') : e
    }
  }
  // Each part lists its own tensors only: the experts of the others would be missed.
  if (header.experts > 0 && file.parts > 1) throw new ModelFileError('mgr.hf.split')
  return {
    hfRepo: `${id}:${file.quant}`,
    weightsMiB: Math.ceil((file.bytes - header.expertBytes + file.visionBytes) / MIB),
    layers: header.layers,
    kvHeads: header.kvHeads,
    headDim: header.headDim,
    maxContext: header.maxContext,
    vision: file.visionBytes > 0,
    experts: header.expertBytes > 0
      ? { layers: header.layers, hostMemoryMiB: Math.ceil(header.expertBytes / MIB) + 2048 }
      : undefined,
  }
}
