import { afterEach, describe, expect, it, vi } from 'vitest'

import { ModelFileError, NeedMore, pickFile, readHeader, readModel, readSearch, searchModels } from './huggingface'

// A GGUF header, as the format says.
type V = number | string | number[] | string[]
function gguf(meta: Record<string, V>, tensors: [string, number][] = []): Uint8Array {
  const out: number[] = []
  const u32 = (n: number) => out.push(...new Uint8Array(new Uint32Array([n]).buffer))
  const u64 = (n: number) => out.push(...new Uint8Array(new BigUint64Array([BigInt(n)]).buffer))
  const text = (s: string) => {
    const b = new TextEncoder().encode(s)
    u64(b.length)
    out.push(...b)
  }
  u32(0x46554747); u32(3); u64(tensors.length); u64(Object.keys(meta).length)
  for (const [k, v] of Object.entries(meta)) {
    text(k)
    if (Array.isArray(v)) {
      u32(9); u32(typeof v[0] === 'string' ? 8 : 4); u64(v.length)
      v.forEach((x) => (typeof x === 'string' ? text(x) : u32(x)))
    } else if (typeof v === 'string') { u32(8); text(v) }
    else { u32(4); u32(v) }
  }
  for (const [name, offset] of tensors) { text(name); u32(1); u64(1); u32(0); u64(offset) }
  return new Uint8Array(out)
}
const LLAMA = {
  'general.architecture': 'llama', 'llama.block_count': 32, 'llama.context_length': 131072, 'llama.embedding_length': 4096,
  'llama.attention.head_count': 32, 'llama.attention.head_count_kv': 8, 'tokenizer.ggml.tokens': ['a', 'bc'],
}

describe('readHeader', () => {
  it('reads what sizing needs', () => {
    expect(readHeader(gguf(LLAMA), 0)).toEqual({
      layers: 32, kvHeads: 8, headDim: 128, maxContext: 131072, experts: 0, expertBytes: 0,
    })
  })
  it('counts only the layers that hold a cache, and the head’s own size', () => {
    const h = readHeader(gguf({ ...LLAMA, 'llama.attention.head_count_kv': [4, 0, 0, 4], 'llama.attention.key_length': 256 }), 0)
    expect(h).toMatchObject({ layers: 2, kvHeads: 4, headDim: 256 })
  })
  it('weighs the experts', () => {
    const b = gguf({ ...LLAMA, 'llama.expert_count': 8 }, [['blk.0.ffn_up_exps.weight', 1000], ['blk.0.attn_q.weight', 0], ['blk.1.ffn_up_exps.weight', 5000]])
    const data = Math.ceil(b.length / 32) * 32
    expect(readHeader(b, data + 8000).expertBytes).toBe(4000 + 3000)
  })
  it('asks for more rather than guess', () => {
    const b = gguf(LLAMA)
    expect(() => readHeader(b.slice(0, b.length - 1), 0)).toThrow(NeedMore)
  })
  it('refuses what is not a model, and absurd counts', () => {
    expect(() => readHeader(new Uint8Array(64), 0)).toThrow(ModelFileError)
    expect(() => readHeader(gguf({ ...LLAMA, 'llama.block_count': 0 }), 0)).toThrow(ModelFileError)
    const other = gguf(LLAMA)
    other[0] = 0
    expect(() => readHeader(other, 0)).toThrow(ModelFileError)
    const b = gguf(LLAMA)
    new DataView(b.buffer).setBigUint64(16, 1n << 40n, true)
    expect(() => readHeader(b, 0)).toThrow(ModelFileError)
  })
})

describe('pickFile', () => {
  const f = (rfilename: string, size = 10) => ({ rfilename, size })
  it('takes the usual quantisation, with every part of it', () => {
    expect(pickFile({ siblings: [f('m-Q8_0.gguf'), f('Q4/m-Q4_K_M-00002-of-00002.gguf', 5), f('Q4/m-Q4_K_M-00001-of-00002.gguf', 7), f('mmproj-F16.gguf', 3)] }))
      .toEqual({ quant: 'Q4_K_M', path: 'Q4/m-Q4_K_M-00001-of-00002.gguf', bytes: 12, parts: 2, visionBytes: 3 })
    expect(pickFile({ siblings: [f('m-UD-Q4_K_XL.gguf')] })?.quant).toBe('UD-Q4_K_XL')
  })
  it('reads a name in any case', () => {
    expect(pickFile({ siblings: [f('m-q2_k.gguf', 4), f('m-q4_k_m.gguf', 9)] })).toMatchObject({ quant: 'q4_k_m', bytes: 9 })
  })
  it('counts once what is there twice, whole and in parts', () => {
    const parts = [f('Q4/m-Q4_K_M-00001-of-00002.gguf', 5), f('Q4/m-Q4_K_M-00002-of-00002.gguf', 6)]
    for (const siblings of [[f('m-Q4_K_M.gguf', 11), ...parts], [...parts, f('m-Q4_K_M.gguf', 11)]]) {
      expect(pickFile({ siblings })).toMatchObject({ path: 'm-Q4_K_M.gguf', bytes: 11, parts: 1 })
    }
  })
  it('does not add two models of one repository up', () => {
    expect(pickFile({ siblings: [f('small-Q4_K_M.gguf', 4), f('large-Q4_K_M.gguf', 9)] })).toMatchObject({ bytes: 9, parts: 1 })
  })
  it('takes the smallest otherwise, and nothing that is not a model', () => {
    expect(pickFile({ siblings: [f('m-Q6_K.gguf', 9), f('m-IQ2_M.gguf', 4), f('imatrix-Q4_K_M.gguf', 1)] })?.quant).toBe('IQ2_M')
    expect(pickFile({ siblings: [f('../m-Q4_K_M.gguf'), f('m-Q4_K_M.bin'), { rfilename: 3 }] })).toBeNull()
    expect(pickFile('x')).toBeNull()
  })
})

describe('readSearch', () => {
  it('keeps only what it expects', () => {
    expect(readSearch([
      { id: 'org/chat-GGUF', tags: ['gguf'] },
      { id: 'org/embed', pipeline_tag: 'sentence-similarity', tags: ['gguf'] },
      { id: 'org/hear', pipeline_tag: 'automatic-speech-recognition' },
      { id: 'org/other', tags: [] },
      { id: '../../etc/x', tags: ['gguf'] },
      { id: 'https://elsewhere.example/a', tags: ['gguf'] },
      { id: '<img src=x>/y', tags: ['gguf'] },
      null,
    ])).toEqual([
      { id: 'org/chat-GGUF', kind: 'chat' }, { id: 'org/embed', kind: 'search' }, { id: 'org/hear', kind: 'voice' },
    ])
    expect(readSearch({ error: 'x' })).toEqual([])
  })
})

describe('the requests', () => {
  afterEach(() => vi.unstubAllGlobals())
  const stub = (answer: (url: string, init: RequestInit) => Response) => {
    const calls: [string, RequestInit][] = []
    vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
      calls.push([url, init])
      return answer(url, init)
    })
    return calls
  }
  it('go to one host, without credentials, whatever is typed', async () => {
    const calls = stub(() => Response.json([]))
    await searchModels('@elsewhere.example/?x&limit=9999#', '')
    const url = new URL(calls[0][0])
    expect(url.origin).toBe('https://huggingface.co')
    expect(url.searchParams.getAll('limit')).toEqual(['10'])
    expect(calls[0][1]).toMatchObject({ credentials: 'omit', referrerPolicy: 'no-referrer' })
    await expect(readModel('../../x')).rejects.toThrow(ModelFileError)
    expect(calls).toHaveLength(1)
  })
  it('read a range and never a whole model', async () => {
    const siblings = [{ rfilename: 'm-Q4_K_M.gguf', size: 4 << 20 }]
    const header = new Uint8Array(gguf(LLAMA))
    let status = 206
    const calls = stub((url) => (url.includes('/api/') ? Response.json({ siblings }) : new Response(header, { status })))
    expect(await readModel('org/m-GGUF')).toMatchObject({ hfRepo: 'org/m-GGUF:Q4_K_M', weightsMiB: 4, vision: false })
    expect(calls[1][1].headers).toEqual({ Range: 'bytes=0-1048575' })
    status = 200
    await expect(readModel('org/m-GGUF')).rejects.toThrow('mgr.hf.unreadable')
  })
  it('refuse experts spread over files that were not read', async () => {
    const siblings = [1, 2].map((n) => ({ rfilename: `m-Q4_K_M-0000${n}-of-00002.gguf`, size: 4 << 20 }))
    const header = new Uint8Array(gguf({ ...LLAMA, 'llama.expert_count': 8 }))
    stub((url) => (url.includes('/api/') ? Response.json({ siblings }) : new Response(header, { status: 206 })))
    await expect(readModel('org/m-GGUF')).rejects.toThrow('mgr.hf.split')
  })
  it('give up on a header that never ends', async () => {
    const siblings = [{ rfilename: 'm-Q4_K_M.gguf', size: 4 << 20 }]
    const calls = stub((url) => (url.includes('/api/') ? Response.json({ siblings }) : new Response(gguf(LLAMA).slice(0, 30), { status: 206 })))
    await expect(readModel('org/m-GGUF')).rejects.toThrow('mgr.hf.unreadable')
    expect(calls.length).toBeLessThan(8)
  })
})
