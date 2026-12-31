import { describe, expect, it } from 'vitest'

import {
  addedBody, addedTitle, blockedBy, bySpace, catalogName, contextsToTry, downloaded, enginesFor, gauge, gpuOf, instanceName, isAdded, newModel, parameterPatch, parametersFor, progressOf, runningParameters, submitChange, tunedParameters, UnexpectedError, tuningOf, unchangedSince, undoChange,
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
    expect(verdictOf({ warning })).toEqual({ fits: true, over: undefined, gpuMiB: 5720, gpuLimitMiB: 7680, memMiB: 9392, cpu: 4 })
  })
  it('reads what does not fit the card', () => {
    const over = { fits: false, over: 'gpu', gpuLimitMiB: 7680 }
    expect(verdictOf({ error: 'model "x" at contextLength 8192 needs 8024Mi (7000Mi weights + 1024Mi KV cache) and the GPU has 7680Mi: lower' }))
      .toEqual({ ...over, gpuMiB: 8024 })
    expect(verdictOf({ error: 'model "x" needs 40000Mi for weights alone, and the GPU has 7680Mi' })).toEqual({ ...over, gpuMiB: 40000 })
  })
  it('reads it from a warning too: a model may be added that fits nowhere', () => {
    expect(verdictOf({ warning: '299 - "inference estimate: does not fit: model \\"x\\" needs 40000Mi for weights alone, and the GPU has 7680Mi"' }))
      .toEqual({ fits: false, over: 'gpu', gpuMiB: 40000, gpuLimitMiB: 7680 })
    expect(verdictOf({ warning: '299 - "inference estimate: does not fit: model \\"x\\" is odd"' })).toEqual({ fits: false, refusal: 'model "x" is odd' })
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
    expect(await submitChange(c, instance(), { threads: '8' }, [], noSleep)).toBe(5)
    expect(c.sent).toEqual([{ threads: '8', acceptChanges: null }, { acceptChanges: '0123456789abcdef' }])
  })
  it('approves no more than the user was shown', async () => {
    const change = (changes: string[]) => at(4, { observedGeneration: 4, rollout: { pending: { code: 'c', changes } } })
    const threads = '--threads: ["4"], the model says ["8"]'
    const image = 'image: a, the model says b'
    const c = client([change([image, threads])], [])
    const e = await submitChange(c, instance(), { threads: '8' }, [], noSleep).catch((x) => x)
    expect(e).toBeInstanceOf(UnexpectedError)
    expect(e.changes).toEqual([image])
    expect(c.sent).toHaveLength(1)
    // Shown, it is the user's to confirm; another one since is not.
    expect(await submitChange(client([change([image, threads]), at(5, {})], []), instance(), { threads: '8' }, [image], noSleep)).toBe(5)
    await expect(submitChange(client([change(['image: a, the model says c'])], []), instance(), { threads: '8' }, [image], noSleep)).rejects.toThrow('unexpected changes')
    // Another model brings its own flags, and no other image.
    const model = ['--hf-repo: ["x/y"], the model says ["z/y"]', '--ctx-size: ["1"], the model says ["2"]']
    expect(await submitChange(client([change(model), at(5, {})], []), instance(), { model: 'c' }, [], noSleep)).toBe(5)
    await expect(submitChange(client([change([...model, image])], []), instance(), { model: 'c' }, [], noSleep)).rejects.toThrow('unexpected changes')
  })
  it('approves nothing once someone else changed the instance', async () => {
    const c = client([at(4, { observedGeneration: 3 })], [at(5, { observedGeneration: 5, ...pending })])
    await expect(submitChange(c, instance(), {}, [], noSleep)).rejects.toThrow('mgr.err.moved')
    expect(c.sent).toHaveLength(1)
  })
  it('approves nothing when there is nothing to approve', async () => {
    const c = client([at(4, { observedGeneration: 4 })], [])
    expect(await submitChange(c, instance(), {}, [], noSleep)).toBe(4)
    expect(c.sent).toHaveLength(1)
  })
  it('looks again when status moved under the approval, and stops at any other refusal', async () => {
    const seen = at(4, { observedGeneration: 4, ...pending })
    const conflict = Object.assign(new Error('conflict'), { statusCode: 409 })
    expect(await submitChange(client([seen, conflict, at(5, {})], [seen]), instance(), {}, [], noSleep)).toBe(5)
    const denied = Object.assign(new Error('denied'), { statusCode: 403 })
    await expect(submitChange(client([seen, denied], [seen]), instance(), {}, [], noSleep)).rejects.toThrow('denied')
  })
  it('is undone when the user says no to what comes with it, and nothing else is', async () => {
    const stored = { model: 'b', threads: '8' }
    const now = { ...at(4, {}), spec: { ...instance().spec, parameters: { ...stored, acceptChanges: 'x' } } }
    const c = client([now], [now])
    await undoChange(c, instance(), stored, { model: 'a', parallel: '2' })
    expect(c.sent).toEqual([{ model: 'a', threads: null, parallel: '2' }])
    const moved = client([], [{ ...now, spec: { ...now.spec, parameters: { ...stored, threads: '9' } } }])
    await expect(undoChange(moved, instance(), stored, { model: 'a' })).rejects.toThrow('mgr.err.moved')
    expect(moved.sent).toEqual([])
  })
  it('gives up on an operator that does not answer', async () => {
    const silent = at(4, { observedGeneration: 3 })
    await expect(submitChange(client([silent], [silent, silent]), instance(), {}, [], noSleep, 2)).rejects.toThrow('mgr.err.slow')
  })
})

describe('unchangedSince', () => {
  it('sees another administrator’s settings, and not the approval', () => {
    expect(unchangedSince({ model: 'a', acceptChanges: 'x' }, { model: 'a' })).toBe(true)
    expect(unchangedSince({ model: 'a' }, { model: 'a', threads: '8' })).toBe(false)
    expect(unchangedSince({ model: 'a', threads: '8' }, { model: 'a' })).toBe(false)
  })
})

describe('blockedBy', () => {
  const with_ = (status: string, reason: string) => instance({ conditions: [{ type: 'Ready', status, reason, message: 'annotate it' }] })
  it('gives the message of a refused volume', () => {
    expect(blockedBy(with_('False', 'VolumeNotDedicated'))).toBe('annotate it')
  })
  it('says nothing of a stop, a rollout or a served instance', () => {
    for (const [status, reason] of [['False', 'Stopped'], ['False', 'RolloutInProgress'], ['False', 'RollingBack'], ['True', 'Adopted']]) {
      expect(blockedBy(with_(status, reason))).toBeUndefined()
    }
    expect(blockedBy(undefined)).toBeUndefined()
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

describe('a model beside the others', () => {
  it('is named as a Service can be, and as nothing else is', () => {
    expect(instanceName('org-3b.model_x', [])).toBe('org-3b-model-x')
    expect(instanceName('3b', [])).toBe('m-3b')
    expect(addedTitle('org-3b.model_x', 'org-3b-model-x')).toBe('org-3b.model_x')
    expect(addedTitle('org-3b.model_x', 'org-3b-model-x-2')).toBe('org-3b.model_x (org-3b-model-x-2)')
    expect(addedTitle(undefined, 'a')).toBe('a')
    expect(instanceName('a', ['a', 'a-2'])).toBe('a-3')
    expect(instanceName('x'.repeat(39) + '-yyy', [])).toMatch(/^[a-z][-a-z0-9]{0,38}[a-z0-9]$/)
  })
  it('is an instance of its own, and adopts nothing', () => {
    const body = addedBody({ namespace: 'models', name: 'a', serviceClass: 'LOW', parameters: { model: 'm', placement: 'cpu' } })
    expect(body.metadata).toEqual({ name: 'a', namespace: 'models' })
    expect(isAdded(body as never)).toBe(true)
    expect(isAdded(instance({}, { adopt: 'true' }))).toBe(false)
    expect(isAdded(instance({}, { adopt: 'true', placement: 'cpu' }))).toBe(false)
  })
  it('goes first where no other is', () => {
    const at = (name: string, freeGiB: number, models: string[] = []) => ({ name, freeGiB, models, serviceClass: 'LOW', card: false })
    expect(bySpace([at('chat', 60, ['chat']), at('small', 2), at('large', 30)]).map((s) => s.name)).toEqual(['large', 'small', 'chat'])
  })
  // The operator's own texts: internal/services/provider/inference/placement_test.go.
  it('is told why it cannot go there', () => {
    expect(verdictOf({ error: 'x: needs 21 of cpu and node n has 20000m left' })).toMatchObject({ fits: false, over: 'cpu' })
    expect(verdictOf({ error: 'needs 27936Mi of memory and node n has 24576Mi left' })).toMatchObject({ fits: false, over: 'memory' })
    expect(verdictOf({ error: 'namespace "models" is not set aside for new models: an' })).toEqual({ fits: false, over: 'place' })
    expect(verdictOf({ error: 'namespaces "models" not found' })).toEqual({ fits: false, over: 'place' })
  })
  it('is stopped, and not said to be restored, when it does not start', () => {
    const conditions = [{ type: 'Ready', status: 'False', reason: 'Stopped' }]
    expect(progressOf(instance({ conditions, rollout: { failed: { settings: 'x', since: '', message: 'boom' } } }), 3))
      .toEqual({ phase: 'stopped', step: 2, message: 'boom' })
  })
})

describe('another model', () => {
  const file = { hfRepo: 'Org/Some_Model-GGUF:UD-Q4_K_XL', weightsMiB: 4000, layers: 40, kvHeads: 2, headDim: 256, maxContext: 262144, vision: true }
  it('gets a name the catalog takes', () => {
    expect(catalogName(file.hfRepo)).toBe('org-some-model-ud-q4-k-xl')
    expect(catalogName('A/' + 'x'.repeat(62) + '-y:Q4')).toMatch(/^[a-z0-9]([-a-z0-9.]{0,61}[a-z0-9])?$/)
  })
  it('runs on the same server, with the flags Hearthrack knows and no other', () => {
    const running = { name: 'b', image: 'img', kvCacheType: 'q8_0', threads: '16', parallel: '4', extraArgs: '--anything' }
    expect(newModel({ ...file, experts: { layers: 40, hostMemoryMiB: 9000 } }, running as never).spec).toEqual({
      weightsMiB: 4000, layers: 40, kvHeads: 2, headDim: 256, hfRepo: file.hfRepo, contextLength: 131072,
      extraArgs: ['--jinja', '--metrics'], image: 'img', kvCacheType: 'q8_0', threads: 16, parallel: 4,
      cpuMoELayers: 40, hostMemoryMiB: 9000,
    })
  })
  it('never offers more context than the model has', () => {
    expect(newModel({ ...file, maxContext: 40960 }, undefined).spec.contextLength).toBe(40960)
  })
  it('tries shorter conversations until one fits', () => {
    expect(contextsToTry(128)).toEqual([128, 64, 32, 16, 8])
    expect(contextsToTry(40)).toEqual([40, 16, 8])
    expect(contextsToTry(8)).toEqual([8])
  })
  it('offers only the engine it can run', () => {
    const on = (['chat', 'search', 'voice'] as const).flatMap(enginesFor).filter((e) => e.available)
    expect(on.map((e) => e.name)).toEqual(['llama.cpp'])
  })
})
