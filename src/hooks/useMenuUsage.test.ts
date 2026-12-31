import { afterEach, describe, expect, it, vi } from 'vitest'
import { HearthrackAPIError } from '@/lib/hearthrack-sdk'
import { PROBES, anyUsed, usageOf } from './useMenuUsage'

describe('usageOf', () => {
  it('reads a yes or a no as used or unused', async () => {
    expect(await usageOf(async () => true)).toBe('used')
    expect(await usageOf(async () => false)).toBe('unused')
  })

  it('counts an absent integration as unused, and any other failure as unknown', async () => {
    expect(await usageOf(async () => Promise.reject(new HearthrackAPIError(404, 'not deployed')))).toBe('unused')
    expect(await usageOf(async () => Promise.reject(new HearthrackAPIError(403, 'forbidden')))).toBe('unknown')
    expect(await usageOf(async () => Promise.reject(new HearthrackAPIError(500, 'boom')))).toBe('unknown')
    expect(await usageOf(async () => Promise.reject(new TypeError('network')))).toBe('unknown')
  })
})

describe('anyUsed', () => {
  it('is unused only when every part is', () => {
    expect(anyUsed(['unused', 'unused'])).toBe('unused')
    expect(anyUsed(['unused', 'used', 'unknown'])).toBe('used')
    expect(anyUsed(['unused', 'unknown'])).toBe('unknown')
  })
})

describe('PROBES', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('never scrapes an exporter through the apiserver proxy', async () => {
    const fetched = vi.fn(async (_url: string) => new Response(JSON.stringify({ items: [{ metadata: { name: 'p' }, spec: { nodeName: 'n' }, status: { phase: 'Running', podIP: '10.0.0.1', conditions: [{ type: 'Ready', status: 'True' }] } }] })))
    vi.stubGlobal('window', {})
    vi.stubGlobal('fetch', fetched)
    await Promise.all(Object.values(PROBES).map((probe) => probe()))
    expect(fetched).toHaveBeenCalled()
    for (const [url] of fetched.mock.calls) expect(url).not.toMatch(/\/proxy\/.*metrics/)
  })
})
