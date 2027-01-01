// @vitest-environment jsdom
import { act, createElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ClusterNodesView } from './ClusterNodesView'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const api = vi.hoisted(() => ({ machinesDown: false, machines: [] as object[] }))
const bare = (name: string, nodeRef = '') => ({ name, nodeRef, lastProbeAt: null, reachable: true })
vi.mock('@/lib/k8s-watch', () => ({ watchPaths: () => () => {}, pollInterval: () => () => {} }))
vi.mock('@/lib/hearthrack-sdk', async (original) => ({
  ...(await original<object>()),
  createHearthrackClient: () => ({
    cluster: {
      nodes: async () => [
        { name: 'node-only', ready: true, roles: [], cpuCores: 4, memGiB: 8, kubeletVersion: 'v1', os: 'linux' },
      ],
    },
    machines: {
      watchPath: () => '/machines',
      list: async () => {
        if (api.machinesDown) throw new Error('403')
        return api.machines
      },
    },
    installs: { watchPath: () => '/installs', list: async () => [] },
  }),
}))

let root: Root
beforeEach(() => {
  api.machines = [bare('machine-only')]
})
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

  it('does not jump to another machine of the node when the selected one disappears', async () => {
    api.machines = [bare('m-a', 'node-only'), bare('m-b', 'node-only')]
    await mount()
    await open('m-a')
    api.machines = [bare('m-b', 'node-only')]
    await act(async () => [...document.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Refresh')!.click())
    expect(text()).not.toContain('m-a')
    expect(document.querySelectorAll('button[aria-pressed="true"]')).toHaveLength(0)
    expect(has('Drain')).toBe(false)
  })

  it('tells apart the rows of a shared node, and shows the hardware model', async () => {
    api.machines = [{ ...bare('m-a', 'node-only'), inventory: { model: 'model-x' } }, bare('m-b', 'node-only')]
    await mount()
    const rows = [...document.querySelectorAll('button[aria-pressed]')].map((b) => b.textContent)
    expect(rows.find((r) => r?.includes('m-a'))).toContain('model-x')
    expect(rows.some((r) => r?.includes('m-b'))).toBe(true)
  })

  it('moves focus to the sheet on selection and back to the row on close', async () => {
    await mount()
    await open('node-only')
    const row = document.querySelector('button[aria-pressed="true"]')
    expect(document.activeElement?.getAttribute('tabindex')).toBe('-1')
    await act(async () => document.querySelector<HTMLElement>('button[aria-label="Close"]')!.click())
    expect(document.activeElement).toBe(row)
  })

  it('claims nothing about hardware when the machines could not be read', async () => {
    api.machinesDown = true
    await mount()
    await open('node-only')
    expect(text()).not.toContain('No hardware access declared')
  })

  it('does not turn a node selection into one of several machines', async () => {
    api.machinesDown = true
    await mount()
    await open('node-only')
    api.machinesDown = false
    api.machines = [bare('m-a', 'node-only'), bare('m-b', 'node-only')]
    await act(async () => [...document.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Refresh')!.click())
    expect(document.querySelectorAll('button[aria-pressed="true"]')).toHaveLength(0)
  })
})
