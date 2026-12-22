import { describe, expect, it } from 'vitest'
import { FrameAPIError } from '@/lib/frame-sdk'
import { anyUsed, usageOf } from './useMenuUsage'

describe('usageOf', () => {
  it('reads a yes or a no as used or unused', async () => {
    expect(await usageOf(async () => true)).toBe('used')
    expect(await usageOf(async () => false)).toBe('unused')
  })

  it('counts an absent integration as unused, and any other failure as unknown', async () => {
    expect(await usageOf(async () => Promise.reject(new FrameAPIError(404, 'not deployed')))).toBe('unused')
    expect(await usageOf(async () => Promise.reject(new FrameAPIError(403, 'forbidden')))).toBe('unknown')
    expect(await usageOf(async () => Promise.reject(new FrameAPIError(500, 'boom')))).toBe('unknown')
    expect(await usageOf(async () => Promise.reject(new TypeError('network')))).toBe('unknown')
  })

  it('takes only an answer as unused for a read that makes up its own 404', async () => {
    expect(await usageOf(async () => Promise.reject(new FrameAPIError(404, 'no exporter answered')), true)).toBe('unknown')
    expect(await usageOf(async () => false, true)).toBe('unused')
  })
})

describe('anyUsed', () => {
  it('is unused only when every part is', () => {
    expect(anyUsed(['unused', 'unused'])).toBe('unused')
    expect(anyUsed(['unused', 'used', 'unknown'])).toBe('used')
    expect(anyUsed(['unused', 'unknown'])).toBe('unknown')
  })
})
