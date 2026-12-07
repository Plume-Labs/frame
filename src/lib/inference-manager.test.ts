import { describe, expect, it } from 'vitest'

import {
  downloaded, gauge, gpuOf, parameterPatch, parametersFor, progressOf, runningParameters, submitChange, tunedParameters, tuningOf,
  verdictOf, type InferenceInstanceCR,
} from './inference-manager'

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

describe('tuning', () => {
  const model = { name: 'b', contextLength: '40000', threads: '16', parallel: '4', reasoningBudget: '-1' }
  it('starts from what runs: the instance, then its model', () => {
    expect(tuningOf({ model: 'b', threads: '6' }, model)).toEqual({
      contextK: 40000 / 1024, parallel: 4, threads: 6, reasoning: -1, images: true,
    })
  })
  it('writes only what moved', () => {
    const from = tuningOf({ model: 'b', acceptChanges: 'x' }, model)
    expect(tunedParameters({ model: 'b', acceptChanges: 'x' }, from, from)).toEqual({ model: 'b' })
    expect(tunedParameters({ model: 'b' }, from, { ...from, contextK: 64, images: false })).toEqual({
      model: 'b', contextLength: '65536', images: 'false',
    })
  })
  it('starts from the settings that work after a rollback', () => {
    const rollout = { failed: { settings: 'x', since: '' }, lastGood: { parameters: { model: 'a' } } }
    expect(runningParameters(instance({ rollout }))).toEqual({ model: 'a' })
    expect(runningParameters(instance({ rollout: { lastGood: rollout.lastGood } }))).toEqual({ model: 'b' })
  })
  it('changes the model without the other one’s settings', () => {
    expect(parametersFor({ model: 'a', adopt: 'true', modelCache: 'm', contextLength: '1', acceptChanges: 'x' }, 'b')).toEqual({
      model: 'b', adopt: 'true', modelCache: 'm',
    })
  })
  it('patches from what is stored, and never approves', () => {
    expect(parameterPatch({ model: 'a', threads: '4', acceptChanges: 'x' }, { model: 'b', acceptChanges: 'y' })).toEqual({
      model: 'b', threads: null,
    })
  })
})

describe('verdictOf', () => {
  // The operator's own texts: internal/webhook/services/v1beta1/inferencemodel_webhook_test.go.
  const warning = '299 - "inference estimate: gpu 5720Mi of 7680Mi, memory 9392Mi, cpu 4"'
  it('reads the estimate admission gives', () => {
    expect(verdictOf({ warning })).toEqual({ fits: true, over: undefined, gpuMiB: 5720, gpuLimitMiB: 7680 })
  })
  it('reads what does not fit the card', () => {
    const over = { fits: false, over: 'gpu', gpuLimitMiB: 7680 }
    expect(verdictOf({ error: 'model "x" at contextLength 8192 needs 8024Mi (7000Mi weights + 1024Mi KV cache) and the GPU has 7680Mi: lower' }))
      .toEqual({ ...over, gpuMiB: 8024 })
    expect(verdictOf({ error: 'model "x" needs 40000Mi for weights alone, and the GPU has 7680Mi' })).toEqual({ ...over, gpuMiB: 40000 })
  })
  it('holds what the rest of the machine leaves too', () => {
    expect(verdictOf({ warning }, { memGiB: 9 })).toMatchObject({ fits: false, over: 'memory' })
    expect(verdictOf({ warning }, { memGiB: 10, cpu: 3 })).toMatchObject({ fits: false, over: 'cpu' })
    expect(verdictOf({ warning }, { memGiB: 10, cpu: 4 })).toMatchObject({ fits: true })
  })
  it('lets nothing through without an answer', () => {
    expect(verdictOf({ warning: null }).fits).toBe(false)
    expect(verdictOf({ error: 'forbidden' })).toEqual({ fits: false, refusal: 'forbidden' })
  })
})

describe('submitChange', () => {
  const pending = { rollout: { pending: { code: '0123456789abcdef' } } }
  const at = (generation: number, status: Partial<InferenceInstanceCR['status']>): InferenceInstanceCR => ({
    ...instance(status), metadata: { name: 'chat', namespace: 'models', generation, resourceVersion: '9' },
  })
  function client(patches: (InferenceInstanceCR | Error)[], gets: InferenceInstanceCR[]) {
    const sent: Record<string, string | null>[] = []
    return {
      sent,
      get: async () => gets.shift()!,
      patch: async (_: InferenceInstanceCR, p: Record<string, string | null>) => {
        sent.push(p)
        const next = patches.shift()!
        if (next instanceof Error) throw next
        return next
      },
    }
  }
  const noSleep = async () => {}

  it('approves the change the operator names, once it has seen these settings', async () => {
    const stale = at(4, { observedGeneration: 3, rollout: { pending: { code: 'ffffffffffffffff' } } })
    const c = client([stale, at(5, {})], [stale, at(4, { observedGeneration: 4, ...pending })])
    expect(await submitChange(c, instance(), { threads: '8' }, noSleep)).toBe(5)
    expect(c.sent).toEqual([{ threads: '8', acceptChanges: null }, { acceptChanges: '0123456789abcdef' }])
  })
  it('approves nothing once someone else changed the instance', async () => {
    const c = client([at(4, { observedGeneration: 3 })], [at(5, { observedGeneration: 5, ...pending })])
    await expect(submitChange(c, instance(), {}, noSleep)).rejects.toThrow('mgr.err.moved')
    expect(c.sent).toHaveLength(1)
  })
  it('approves nothing when there is nothing to approve', async () => {
    const c = client([at(4, { observedGeneration: 4 })], [])
    expect(await submitChange(c, instance(), {}, noSleep)).toBe(4)
    expect(c.sent).toHaveLength(1)
  })
  it('looks again when status moved under the approval, and stops at any other refusal', async () => {
    const seen = at(4, { observedGeneration: 4, ...pending })
    const conflict = Object.assign(new Error('conflict'), { statusCode: 409 })
    expect(await submitChange(client([seen, conflict, at(5, {})], [seen]), instance(), {}, noSleep)).toBe(5)
    const denied = Object.assign(new Error('denied'), { statusCode: 403 })
    await expect(submitChange(client([seen, denied], [seen]), instance(), {}, noSleep)).rejects.toThrow('denied')
  })
  it('gives up on an operator that does not answer', async () => {
    const silent = at(4, { observedGeneration: 3 })
    await expect(submitChange(client([silent], [silent, silent]), instance(), {}, noSleep, 2)).rejects.toThrow('mgr.err.slow')
  })
})

describe('progressOf', () => {
  const ready = (status: string, reason: string, rollout = {}, observedGeneration = 5) =>
    progressOf(instance({ observedGeneration, conditions: [{ type: 'Ready', status, reason, message: 'm' }], rollout }), 5)
  const trying = { trying: { settings: 'x', since: '' } }
  const failed = { failed: { settings: 'x', since: '', message: 'boom' } }
  it('waits for the operator to see the change', () => {
    expect(ready('True', 'Adopted', {}, 4)).toEqual({ phase: 'running', step: 0 })
  })
  it('follows it', () => {
    expect(ready('False', 'RolloutInProgress', trying)).toEqual({ phase: 'running', step: 1 })
    expect(ready('False', 'Trying', trying)).toEqual({ phase: 'running', step: 2 })
    expect(ready('True', 'Adopted')).toEqual({ phase: 'done', step: 3 })
  })
  it('says it was undone, and that the old one is back only once it is', () => {
    expect(ready('False', 'RollingBack', failed)).toMatchObject({ phase: 'rollingBack', message: 'boom' })
    expect(ready('False', 'RolledBack', failed)).toMatchObject({ phase: 'rollingBack' })
    expect(ready('True', 'RolledBack', failed)).toMatchObject({ phase: 'rolledBack', message: 'boom' })
  })
  it('says a change was never applied', () => {
    expect(ready('False', 'TemplateDiffers').message).toBeUndefined()
    expect(ready('False', 'NotAdoptable')).toMatchObject({ phase: 'refused', message: 'm' })
  })
})
