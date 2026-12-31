// @vitest-environment jsdom
import { act, createElement, type ReactElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { ClusterNodesView } from '@/components/ClusterNodesView'
import { ConfirmAction } from '@/components/ConfirmAction'
import { MachineActions } from '@/components/hardware/MachineActions'
import { OneClickUpdateCard } from '@/components/OneClickUpdateCard'
import { WorkloadActions } from '@/components/workloads/WorkloadActions'

const updates = vi.hoisted(() => ({ requestUpdate: vi.fn(async () => {}), requestRollback: vi.fn(async () => {}) }))
const machines = vi.hoisted(() => ({ power: vi.fn(async () => {}), watchPath: () => '' }))
const workloads = vi.hoisted(() => ({
  restart: vi.fn(async () => {}),
  scale: vi.fn(async () => {}),
  deletePod: vi.fn(async () => {}),
}))
const live = vi.hoisted(() => ({ staleError: undefined as string | undefined }))
vi.mock('@/lib/hearthrack-sdk', () => ({ createHearthrackClient: () => ({ updates, machines, workloads, installs: { watchPath: () => '' } }), coreListPath: () => 'nodes' }))
vi.mock('@/hooks/useLiveResource', async (original) => ({
  ...(await original<object>()),
  useLiveResource: (_fetch: unknown, _deps: unknown, watch: string[] = []) => ({
    state: {
      phase: 'ready',
      // Only the node list watches the (mocked, empty) core path and has rows.
      data: watch[0] === 'nodes' ? [{ name: 'node-a', roles: [], ready: true, cpuCores: 1, memGiB: 1 }] : [],
      staleError: live.staleError,
    },
    reload: () => {},
  }),
}))
vi.mock('@/lib/updates', () => ({
  canRollBackTo: () => true,
  activeRequest: () => undefined,
  availableRelease: () => ({ version: '2.0.0', notes: '' }),
  currentVersion: () => '1.0.0',
  rollbackTarget: () => '0.9.0',
}))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let root: Root
function render(el: ReactElement) {
  if (!root) root = createRoot(document.body.appendChild(document.createElement('div')))
  act(() => root.render(el))
}
afterEach(() => {
  act(() => root.unmount())
  root = undefined as unknown as Root
  document.body.innerHTML = ''
  vi.clearAllMocks()
  live.staleError = undefined
})

const button = (label: string, scope: ParentNode = document) =>
  [...scope.querySelectorAll('button')].find((b) => b.textContent?.trim() === label)!
const dialog = () => document.querySelector('[role="alertdialog"]')!
const click = (el: Element) => act(async () => (el as HTMLElement).click())
function type(value: string) {
  const input = dialog().querySelector<HTMLInputElement>('input')!
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

function confirm(props: Partial<Parameters<typeof ConfirmAction>[0]>) {
  const onConfirm = vi.fn()
  const onClose = vi.fn()
  const element = (extra: Partial<Parameters<typeof ConfirmAction>[0]> = {}) =>
    createElement(ConfirmAction, {
      open: true,
      level: 1,
      title: 'title',
      effect: 'effect',
      touched: 'touched',
      reversible: 'reversible',
      confirmLabel: 'Go',
      onConfirm,
      onClose,
      ...props,
      ...extra,
    })
  render(element())
  return { onConfirm, onClose, element }
}

describe('ConfirmAction', () => {
  it('stays disabled until the required facts are loaded', async () => {
    const { onConfirm, element } = confirm({ ready: false })
    await click(button('Go'))
    expect(button('Go').disabled).toBe(true)
    expect(onConfirm).not.toHaveBeenCalled()
    render(element({ ready: true }))
    expect(button('Go').disabled).toBe(false)
  })

  it('never enables level 3 without the typed proof', () => {
    const { element } = confirm({ level: 3 })
    expect(button('Go').disabled).toBe(true)
    render(element({ proof: { expected: '', label: 'serial' } }))
    expect(button('Go').disabled).toBe(true)
    render(element({ proof: { expected: 'SN-1', label: 'serial' } }))
    type('SN-')
    expect(button('Go').disabled).toBe(true)
    type('SN-1')
    expect(button('Go').disabled).toBe(false)
    render(element({ proof: { expected: 'SN-1', label: 'serial' }, ready: false }))
    expect(button('Go').disabled).toBe(true)
  })

  it('sets the value to type in monospace', () => {
    confirm({ level: 3, proof: { expected: 'SN-1', label: 'Type SN-1 to confirm' } })
    expect(dialog().querySelector('.font-mono:not(input)')!.textContent).toBe('SN-1')
    expect(dialog().querySelector('label')!.textContent).toBe('Type SN-1 to confirm')
  })

  it('asks level 2 for a tick when there is nothing to type', async () => {
    confirm({ level: 2 })
    expect(button('Go').disabled).toBe(true)
    await click(dialog().querySelector('input[type="checkbox"]')!)
    expect(button('Go').disabled).toBe(false)
  })

  it('closes on cancel without confirming', async () => {
    const { onConfirm, onClose } = confirm({})
    await click(button('Cancel'))
    expect(onClose).toHaveBeenCalled()
    expect(onConfirm).not.toHaveBeenCalled()
  })

  it('also closes after a confirm', async () => {
    const { onConfirm, onClose } = confirm({})
    await click(button('Go'))
    expect(onConfirm).toHaveBeenCalledTimes(1)
    expect(onClose).toHaveBeenCalled()
  })
})

describe('OneClickUpdateCard confirmations', () => {
  const card = (reasons: { key: 'runningJobs' | 'cephRefused'; count: number }[] = []) =>
    createElement(OneClickUpdateCard, {
      releases: [{ version: '2.0.0' } as never],
      requests: [],
      reasons,
      runningImages: [],
      error: '',
      onChanged: () => {},
    })

  it('says why a rollback is disabled, whenever it is', () => {
    render(card())
    expect(button('Roll back to 0.9.0').disabled).toBe(false)
    expect(document.body.textContent).not.toContain('Rollback unavailable')
    render(card([{ key: 'runningJobs', count: 1 }]))
    expect(button('Roll back to 0.9.0').disabled).toBe(true)
    expect(document.body.textContent).toContain('Rollback unavailable')
  })

  it('writes nothing on the trigger nor on cancel', async () => {
    render(card())
    for (const trigger of ['Update', 'Roll back to 0.9.0']) {
      await click(button(trigger))
      await click(button('Cancel', dialog()))
    }
    expect(updates.requestUpdate).not.toHaveBeenCalled()
    expect(updates.requestRollback).not.toHaveBeenCalled()
  })

  it('updates and rolls back only once confirmed', async () => {
    render(card())
    await click(button('Update'))
    await click(button('Update to 2.0.0', dialog()))
    expect(updates.requestUpdate).toHaveBeenCalledWith('2.0.0', false)
    await click(button('Roll back to 0.9.0'))
    await click(button('Roll back to 0.9.0', dialog()))
    expect(updates.requestRollback).toHaveBeenCalledTimes(1)
  })

  it('still asks for the version typed back when work is in flight', async () => {
    render(card([{ key: 'runningJobs', count: 1 }]))
    await click(button('Update anyway'))
    expect(button('Update to 2.0.0', dialog()).disabled).toBe(true)
    type('2.0.0')
    await click(button('Update to 2.0.0', dialog()))
    expect(updates.requestUpdate).toHaveBeenCalledWith('2.0.0', true)
  })

  it('forces past a Ceph-only reason, and never rolls back under it', async () => {
    render(card([{ key: 'cephRefused', count: 1 }]))
    expect(button('Roll back to 0.9.0').disabled).toBe(true)
    await click(button('Update anyway'))
    type('2.0.0')
    await click(button('Update to 2.0.0', dialog()))
    expect(updates.requestUpdate).toHaveBeenCalledWith('2.0.0', true)
  })
})

describe('caller gates', () => {
  it('clears a machine log only once its serial is typed', async () => {
    const machine = { name: 'machine-a', nodeRef: '', inventory: { serialNumber: 'SN-1' } } as never
    render(createElement(MachineActions, { machine, admin: true }))
    await click(button('Clear the log'))
    const go = () => button('Clear the event log', dialog())
    expect(go().disabled).toBe(true)
    type('SN-')
    expect(go().disabled).toBe(true)
    type('SN-1')
    await click(go())
    expect(machines.power).toHaveBeenCalledTimes(1)
    expect(machines.power).toHaveBeenCalledWith(machine, 'ClearSEL')
  })

  it('asks for a tick before deleting a pod with no owner', async () => {
    const selection = { pod: { name: 'pod-a', namespace: 'ns-a' } } as never
    render(createElement(WorkloadActions, { selection, onChanged: () => {} }))
    await click(button('Delete pod'))
    const go = () => button('Delete pod', dialog())
    expect(go().disabled).toBe(true)
    await click(dialog().querySelector('input[type="checkbox"]')!)
    expect(go().disabled).toBe(false)
  })

  it('does not drain on a stale node list', async () => {
    render(createElement(ClusterNodesView))
    await click(document.querySelector('button[aria-pressed]')!)
    await click(button('Drain'))
    live.staleError = 'watch lost'
    render(createElement(ClusterNodesView))
    expect(button('Drain').disabled).toBe(true)
    expect(button('Drain node', dialog()).disabled).toBe(true)
    live.staleError = undefined
    render(createElement(ClusterNodesView))
    expect(button('Drain node', dialog()).disabled).toBe(false)
  })
})

describe('an open confirmation whose data goes stale', () => {
  // Opens the dialog on fresh data, turns it stale underneath, then recovers.
  async function blockedWhileStale(
    element: (stale: boolean) => ReactElement,
    trigger: string,
    confirmLabel: string,
    write: () => unknown,
    prepare: () => unknown = () => {},
  ) {
    render(element(false))
    await click(button(trigger))
    await prepare()
    const go = () => button(confirmLabel, dialog())
    expect(go().disabled).toBe(false)
    render(element(true))
    expect(button(trigger).disabled).toBe(true)
    expect(go().disabled).toBe(true)
    await click(go())
    expect(write).not.toHaveBeenCalled()
    render(element(false))
    await click(go())
    expect(write).toHaveBeenCalledTimes(1)
  }

  it('blocks a machine action', async () => {
    const machine = { name: 'machine-a', nodeRef: '', inventory: { serialNumber: 'SN-1' } } as never
    await blockedWhileStale(
      (stale) => createElement(MachineActions, { machine, admin: true, stale }),
      'Clear the log',
      'Clear the event log',
      machines.power,
      () => type('SN-1'),
    )
  })

  const selection = {
    pod: { name: 'pod-a', namespace: 'default' },
    controller: { kind: 'Deployment', name: 'app-a', namespace: 'default', desiredReplicas: 2, scalable: true },
  } as never
  const actions = (stale: boolean) => createElement(WorkloadActions, { selection, onChanged: () => {}, stale })

  it.each([
    ['restart', 'Restart deployment', 'Restart', workloads.restart],
    ['scale', 'Scale', 'Scale', workloads.scale],
    ['pod deletion', 'Delete pod', 'Delete pod', workloads.deletePod],
  ])('blocks a workload %s', async (_name, trigger, confirmLabel, write) => {
    await blockedWhileStale(actions, trigger, confirmLabel, write)
  })

  it('blocks an update', async () => {
    const card = (stale: boolean) =>
      createElement(OneClickUpdateCard, {
        releases: [{ version: '2.0.0' } as never],
        requests: [],
        reasons: [],
        runningImages: [],
        error: '',
        onChanged: () => {},
        stale,
      })
    await blockedWhileStale(card, 'Update', 'Update to 2.0.0', updates.requestUpdate)
    await blockedWhileStale(card, 'Roll back to 0.9.0', 'Roll back to 0.9.0', updates.requestRollback)
  })
})
