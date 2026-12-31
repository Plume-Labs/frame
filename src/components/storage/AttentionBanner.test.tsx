// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it } from 'vitest'

import { AttentionBanner } from './AttentionBanner'
import type { AttentionItem } from '@/lib/storage-attention'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const info: AttentionItem = { severity: 'info', code: 'disk-divergence', text: 'masked disk' }
const down: AttentionItem = { severity: 'critical', code: 'osd-down', text: 'osd.2 down' }

function render(items: AttentionItem[]) {
  const c = document.createElement('div')
  act(() => createRoot(c).render(<AttentionBanner items={items} />))
  return { title: c.querySelector('[data-slot="card-title"]')!.textContent, text: c.textContent }
}

describe('AttentionBanner', () => {
  it('shows information without counting it', () => {
    const { title, text } = render([info, info])
    expect(title).not.toMatch(/\d/)
    expect(text).toContain('masked disk')
  })

  it('counts only what asks for an action', () => {
    const { title, text } = render([down, info, info])
    expect(title).toContain('(1)')
    expect(text).toContain('osd.2 down')
    expect(text).toContain('masked disk')
  })
})
