// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import { SecurityView } from './SecurityView'
import { NavigationContext } from '@/hooks/useNavigation'
import { translate } from '@/i18n'
import { FALCO_METRIC, parseFalcoMetrics } from '@/lib/security-groups'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

vi.mock('@/lib/k8s-watch', () => ({ watchPaths: () => () => {}, pollInterval: () => () => {} }))
const fake = vi.hoisted(() => ({ metrics: '' }))
vi.mock('@/lib/hearthrack-sdk', () => ({
  crdListPath: () => '/x',
  createHearthrackClient: () => ({
    cluster: {
      security: async () => parseFalcoMetrics(fake.metrics),
      securityTimes: async () => null,
      posture: async () => null,
      tetragon: async () => null,
    },
  }),
}))

async function render(metrics: string) {
  fake.metrics = metrics
  const container = document.createElement('div')
  const root = createRoot(container)
  await act(async () => {
    root.render(
      <NavigationContext.Provider value={{ screen: 'security', navigate: () => {} }}>
        <SecurityView />
      </NavigationContext.Provider>,
    )
    await new Promise((resolve) => setTimeout(resolve, 20))
  })
  return container
}

const drop = (ns: string, n: number) =>
  `${FALCO_METRIC}{hostname="node-a",rule="Drop and execute new binary in container",priority="6",priority_raw="critical",source="syscall",k8s_ns_name="${ns}",k8s_pod_name="p"} ${n}`
const exec = (labels: string) =>
  `${FALCO_METRIC}{hostname="h",rule="Attach/Exec Pod",priority="3",priority_raw="notice",source="k8s_audit",k8s_ns_name="",k8s_pod_name=""${labels}} 9`

it('counts groups to look at, and still shows what was folded and why', async () => {
  const shell = (ns: string, n: number) => drop(ns, n).replace(/rule="[^"]*"/, 'rule="Run shell untrusted"').replace('"6"', '"3"').replace('critical', 'notice')
  const c = await render([shell('arc-runners', 500), drop('arc-runners', 3)].join('\n'))
  expect(c.querySelector('[data-testid="sec-attention"]')?.textContent).toBe('1')
  const folded = [...c.querySelectorAll('details')].find((d) => d.textContent?.includes('arc-runners/p'))
  expect(folded?.textContent).toContain(translate('en', 'sec.why.ci'))
  expect(folded?.textContent).toContain('500')
})

it('says who acted, and says so when the source does not', async () => {
  const named = await render(exec(',ka_user_name="system:admin"'))
  expect(named.textContent).toContain(translate('en', 'sec.actor.sharedAdmin', { name: 'system:admin' }))
  expect(named.textContent).not.toContain(translate('en', 'sec.actorMissing'))
  const unnamed = await render(exec(''))
  expect(unnamed.textContent).toContain(translate('en', 'sec.actorMissing'))
  expect(unnamed.textContent).toContain(translate('en', 'sec.actor.unknown'))
})
