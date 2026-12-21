// @vitest-environment jsdom
import { act, createElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { ClusterNodesView } from './ClusterNodesView'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const api = vi.hoisted(() => ({ machinesDown: false }))
vi.mock('@/lib/k8s-watch', () => ({ watchPaths: () => () => {}, pollInterval: () => () => {} }))
vi.mock('@/lib/frame-sdk', async (original) => ({
  ...(await original<object>()),
  createFrameClient: () => ({
    cluster: {
      nodes: async () => [
        { name: 'node-only', ready: true, roles: [], cpuCores: 4, memGiB: 8, kubeletVersion: 'v1', os: 'linux' },
      ],
    },
    machines: {
      watchPath: () => '/machines',
      list: async () => {
        if (api.machinesDown) throw new Error('403')
        return [{ name: 'machine-only', nodeRef: '', lastProbeAt: null, reachable: true }]
      },
    },
    installs: { watchPath: () => '/installs', list: async () => [] },
  }),
}))

let root: Root
afterEach(() => {
  act(() => root.unmount())
  document.body.innerHTML = ''
  api.machinesDown = false
})

const mount = () =>
  act(async () => {
    root = createRoot(document.body.appendChild(document.createElement('div')))
    root.render(createElement(ClusterNodesView))
  })
const open = (name: string) =>
  act(async () => [...document.querySelectorAll<HTMLElement>('button[aria-pressed]')]
    .find((b) => b.textContent?.includes(name))!
    .click())
const text = () => document.body.textContent ?? ''
const has = (label: string) => [...document.querySelectorAll('button')].some((b) => b.textContent?.trim() === label)

describe('Machines screen', () => {
  it('shows a node without a machine, with node actions and no power actions', async () => {
    await mount()
    await open('node-only')
    expect(text()).toContain('No hardware access declared')
    expect(has('Drain')).toBe(true)
    expect(has('Clear the log')).toBe(false)
  })

  it('shows a machine without a node, with no node actions', async () => {
    await mount()
    await open('machine-only')
    expect(text()).toContain('No cluster node is linked')
    expect(has('Drain')).toBe(false)
    expect(has('Clear the log')).toBe(true)
  })

  it('claims nothing about hardware when the machines could not be read', async () => {
    api.machinesDown = true
    await mount()
    await open('node-only')
    expect(text()).not.toContain('No hardware access declared')
  })
})
