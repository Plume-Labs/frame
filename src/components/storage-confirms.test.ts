// @vitest-environment jsdom
import { act, createElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { REPLACEMENT_STEPS } from '@/lib/osd-replacement'
import { OSDReplacementView } from './OSDReplacementView'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const api = vi.hoisted(() => ({
  phase: '',
  approvePurge: vi.fn(async () => {}),
  approveWipe: vi.fn(async () => {}),
}))

vi.mock('@/hooks/useSession', () => ({ useSession: () => ({ admin: true }) }))
vi.mock('@/lib/hearthrack-sdk', () => ({ createHearthrackClient: () => ({ osdReplacements: { ...api, watchPath: () => '' } }) }))
vi.mock('@/hooks/useLiveResource', async (original) => ({
  ...(await original<object>()),
  useLiveResource: () => ({
    state: {
      phase: 'ready',
      data: [
        {
          name: 'r', namespace: 'ns', osdID: 8, phase: api.phase, pausedPhase: '', approvalArmed: true,
          cancel: false, purgeRequested: false, resume: 0, observedResume: 0, events: [],
          oldDisk: { byIdPath: '/dev/disk/by-id/wwn-0x1', serial: 'OLD-1' },
          newDisk: { byIdPath: '/dev/disk/by-id/wwn-0x2', serial: 'NEW-2', sizeGB: 1, smartPassed: true },
        },
      ],
    },
    reload: () => {},
  }),
}))

let root: Root
beforeEach(() => {
  root = createRoot(document.body.appendChild(document.createElement('div')))
})
afterEach(() => {
  act(() => root.unmount())
  document.body.innerHTML = ''
  vi.clearAllMocks()
})

const show = (phase: string) => {
  api.phase = phase
  act(() => root.render(createElement(OSDReplacementView)))
}

describe('the disk replacement', () => {
  it.each(REPLACEMENT_STEPS.map((s) => s.phase))('puts %s on exactly one step a person follows', (phase) => {
    show(phase)
    expect(document.querySelector('ol')!.querySelectorAll('[aria-current="step"]')).toHaveLength(1)
  })

  it.each([
    ['AwaitingPurgeApproval', 'Purge osd.8', 'OLD-1', 'NEW-2', api.approvePurge],
    ['AwaitingWipeApproval', 'Wipe the new disk', 'NEW-2', 'OLD-1', api.approveWipe],
  ])('%s needs the serial of the right disk typed', async (phase, label, serial, other, write) => {
    show(phase)
    const button = (scope: ParentNode) => [...scope.querySelectorAll('button')].find((b) => b.textContent === label)!
    act(() => button(document).click())
    const dialog = document.querySelector('[role="alertdialog"]')!
    const type = (value: string) =>
      act(() => {
        const input = dialog.querySelector('input')!
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, value)
        input.dispatchEvent(new Event('input', { bubbles: true }))
      })
    for (const wrong of ['', other]) {
      type(wrong)
      expect(button(dialog).disabled).toBe(true)
    }
    type(` ${serial} `)
    await act(async () => button(dialog).click())
    expect(write).toHaveBeenCalledWith(expect.anything(), serial)
  })
})
