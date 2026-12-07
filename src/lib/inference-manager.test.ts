import { describe, expect, it } from 'vitest'

import { downloaded, gauge, gpuOf, type InferenceInstanceCR } from './inference-manager'

describe('gauge', () => {
  it('splits what is used between the models and the rest', () => {
    expect(gauge(64, 40, [24, 2])).toEqual({ total: 64, used: 40, parts: [24, 2], rest: 14 })
  })
  it('draws nothing it did not measure', () => {
    expect(gauge(64, undefined, [24])).toBeNull()
    expect(gauge(undefined, 3, [])).toBeNull()
    expect(gauge(64, 40, [undefined, 2])).toMatchObject({ parts: [0, 2], rest: 38 })
  })
  it('never shows a negative rest: readings are not taken at the same instant', () => {
    expect(gauge(64, 20, [24])?.rest).toBe(0)
  })
})

describe('gpuOf', () => {
  const gpus = [{ namespace: 'models', pod: 'chat-1', memUsedMB: 2048 }]
  it('gives a pod only the card its exporter says it holds', () => {
    expect(gpuOf(gpus, 'models', 'chat-1')).toBe(2)
    expect(gpuOf(gpus, 'models', 'chat-2')).toBeUndefined()
    expect(gpuOf(gpus, 'other', 'chat-1')).toBeUndefined()
    expect(gpuOf([{ memUsedMB: 2048 }], 'models', undefined)).toBeUndefined()
  })
})

const instance = (over: Partial<InferenceInstanceCR['status']> = {}, parameters = {}): InferenceInstanceCR => ({
  metadata: { name: 'chat', namespace: 'models', generation: 3, resourceVersion: '9' },
  spec: { type: 'inference', parameters: { model: 'b', ...parameters } },
  status: { observedGeneration: 3, ...over },
})

describe('downloaded', () => {
  it('lists what answered here, is still in the catalog and is not running', () => {
    const i = instance({ rollout: { served: ['a', 'b', 'gone'], lastGood: { parameters: { model: 'b' } } } })
    expect(downloaded(i, ['a', 'b', 'never-run'])).toEqual(['a'])
    expect(downloaded(undefined, ['a'])).toEqual([])
  })
})
