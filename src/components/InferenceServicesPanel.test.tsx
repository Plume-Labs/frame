// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { InferenceServicesPanel } from './InferenceServicesPanel'
import { NavigationContext } from '@/hooks/useNavigation'
import { translate } from '@/i18n'
import { INFERENCE_SERVICES, addedDef } from '@/lib/inference-services'
import type { InferenceServiceView } from '@/lib/hearthrack-sdk'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

vi.mock('@/lib/k8s-watch', () => ({ watchPaths: () => () => {}, pollInterval: () => () => {} }))

const fake = vi.hoisted(() => ({ views: [] as unknown[] }))
vi.mock('@/lib/hearthrack-sdk', () => ({
  createHearthrackClient: () => ({
    inference: { list: async () => fake.views, instances: async () => [], instancesPath: () => '/i' },
    inferenceModels: { list: async () => [], watchPath: () => '/m' },
    tasks: { list: async () => [] },
    cluster: { nodes: async () => [], gpus: async () => [] },
    workloads: { probeWrite: async () => {} },
  }),
}))

const t = (k: Parameters<typeof translate>[1], p?: Record<string, string | number>) => translate('en', k, p)
const def = (key: string) => INFERENCE_SERVICES.find((d) => d.key === key)!
const found = (key: string, model: string, replicas: number, extra?: Partial<InferenceServiceView>): InferenceServiceView => ({
  def: def(key),
  namespace: 'ns',
  deployment: model,
  model,
  state: { desired: replicas, ready: replicas, pod: replicas ? 'ready' : 'stopped', replicasHeldByApply: false, drift: [] },
  ...extra,
})
const gone = (key: string): InferenceServiceView => ({
  def: def(key),
  namespace: 'ns',
  unresolved: { key: 'inf.res.none', params: { ns: 'ns', selector: `app=${key}` } },
})

afterEach(() => {
  document.body.innerHTML = ''
})

async function render(views: InferenceServiceView[]) {
  fake.views = views
  const navigate = vi.fn()
  const host = document.body.appendChild(document.createElement('div'))
  await act(async () => {
    createRoot(host).render(
      <NavigationContext.Provider value={{ screen: 'inference', navigate }}>
        <InferenceServicesPanel />
      </NavigationContext.Provider>,
    )
  })
  return { host, navigate }
}

describe('InferenceServicesPanel', () => {
  it('names what it did not find, where it looked, and leads to Settings', async () => {
    const { host, navigate } = await render([gone('whisper'), gone('llamacppVision')])
    expect(host.textContent).toContain(t('inf.res.none', { ns: 'ns', selector: 'app=whisper' }))
    expect(host.textContent).toContain(t('inf.svc.vision'))
    const link = [...host.querySelectorAll('button')].find((b) => b.textContent === t('mgr.openSettings'))!
    expect(link.closest('details')).toBeNull()
    await act(async () => link.click())
    expect(navigate).toHaveBeenCalledWith('settings')
  })

  it('reports no missing vision server when a served model reads images, and says so on its card', async () => {
    const { host } = await render([found('llamacpp', 'seeing', 1, { vision: true }), gone('llamacppVision')])
    expect(host.textContent).not.toContain('app=llamacppVision')
    expect(host.querySelector('article')!.textContent).toContain(t('inf.svc.vision'))
  })

  it('folds a model stopped on purpose away from the serving ones, its actions kept', async () => {
    const { host } = await render([
      found('llamacpp', 'old-chat', 0, { vision: true }),
      { ...found('llamacpp', 'new-chat', 1), def: addedDef(true) },
      gone('llamacppVision'),
    ])
    const folded = host.querySelector('details > div article')!
    expect(folded.textContent).toContain('old-chat')
    expect(folded.textContent).not.toContain('new-chat')
    expect([...folded.querySelectorAll('button')].some((b) => b.textContent === t('inf.act.start'))).toBe(true)
    // A stopped model serves no images.
    expect(host.textContent).toContain('app=llamacppVision')
  })

  it('never folds a model whose rollout failed, even at no replica', async () => {
    const added = { metadata: { name: 'broken', namespace: 'ns' }, spec: { type: 'inference' }, status: { rollout: { failed: { settings: 'x', since: '' } } } }
    const { host } = await render([found('llamacpp', 'broken', 0, { added })])
    expect(host.querySelector('article')!.textContent).toContain('broken')
    expect(host.querySelector('details > div article')).toBeNull()
  })

  it('still reports the missing vision server when the model that reads images is not serving', async () => {
    const loading = found('llamacpp', 'seeing', 1, { vision: true })
    loading.state = { ...loading.state!, ready: 0, pod: 'loading' }
    const { host } = await render([loading, gone('llamacppVision')])
    expect(host.textContent).toContain('app=llamacppVision')
  })
})
