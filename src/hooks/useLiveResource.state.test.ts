import { describe, it, expect } from 'vitest'
import { stateAfterFailure, stateAfterSuccess } from './useLiveResource'

describe('stateAfterFailure', () => {
  it('is a plain error before anything was read', () => {
    expect(stateAfterFailure<number[]>({ phase: 'loading' }, 'boom')).toEqual({ phase: 'error', message: 'boom' })
  })

  it('keeps the last good data and its read time, marked stale, by default', () => {
    const after = stateAfterFailure(stateAfterSuccess([1, 2], 1000), '503')
    expect(after).toEqual({ phase: 'ready', data: [1, 2], lastRead: 1000, staleError: '503' })
  })
})

describe('stateAfterFailure status', () => {
  it('carries the HTTP status into the error state, and omits it when there is none', () => {
    expect(stateAfterFailure({ phase: 'loading' }, 'denied', 403)).toEqual({
      phase: 'error',
      message: 'denied',
      status: 403,
    })
    expect(stateAfterFailure({ phase: 'loading' }, 'down')).not.toHaveProperty('status')
  })
})

describe('a refused refresh', () => {
  it.each([401, 403])('drops the data on %i', (status) => {
    expect(stateAfterFailure(stateAfterSuccess(['x'], 1), 'refused', status)).toEqual({ phase: 'error', message: 'refused', status })
  })
})
