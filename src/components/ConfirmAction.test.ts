// @vitest-environment jsdom
import { act, createElement, type ReactElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { ConfirmAction } from '@/components/ConfirmAction'
import { OneClickUpdateCard } from '@/components/OneClickUpdateCard'

const updates = vi.hoisted(() => ({ requestUpdate: vi.fn(async () => {}), requestRollback: vi.fn(async () => {}) }))
vi.mock('@/lib/frame-sdk', () => ({ createFrameClient: () => ({ updates }) }))
vi.mock('@/lib/updates', () => ({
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
  const onCancel = vi.fn()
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
      onCancel,
      ...props,
      ...extra,
    })
  render(element())
  return { onConfirm, onCancel, element }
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

  it('asks level 2 for a tick when there is nothing to type', async () => {
    confirm({ level: 2 })
    expect(button('Go').disabled).toBe(true)
    await click(dialog().querySelector('input[type="checkbox"]')!)
    expect(button('Go').disabled).toBe(false)
  })

  it('calls nothing on cancel', async () => {
    const { onConfirm, onCancel } = confirm({})
    await click(button('Cancel'))
    expect(onCancel).toHaveBeenCalled()
    expect(onConfirm).not.toHaveBeenCalled()
  })
})

describe('OneClickUpdateCard confirmations', () => {
  const card = (reasons: { key: 'runningJobs'; count: number }[] = []) =>
    createElement(OneClickUpdateCard, {
      releases: [{ version: '2.0.0' } as never],
      requests: [],
      reasons,
      runningImages: [],
      error: '',
      onChanged: () => {},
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
})
