// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { InviteAcceptView } from '@/components/InviteAcceptView'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

afterEach(() => {
  vi.unstubAllGlobals()
})

// A link someone else made enrols a key into *their* account. The page must
// name that account, and must do so before any WebAuthn ceremony starts.
describe('InviteAcceptView, enrolment link', () => {
  it('names the account the key will join before starting the ceremony', async () => {
    const urls: string[] = []
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        urls.push(input)
        return new Response(JSON.stringify({ email: 'mallory@example.com' }), {
          status: 200,
          headers: { 'content-type': 'application/json' },
        })
      }),
    )
    const container = document.createElement('div')
    act(() =>
      createRoot(container).render(
        <InviteAcceptView token="sealed" kind="enrol-link" onEnrolled={() => {}} onFinished={() => {}} />,
      ),
    )
    // Before accepting: no key form, nothing fetched.
    expect(container.querySelector('input')).toBeNull()
    expect(urls).toEqual([])

    const open = [...container.querySelectorAll('button')].find((b) => b.textContent === 'Continue')!
    await act(async () => open.click())

    expect(urls).toEqual(['/auth/enrol-link/accept'])
    expect(container.querySelector('[data-testid="enrol-link-account"]')?.textContent).toContain('mallory@example.com')
    // The ceremony is a separate, later gesture.
    expect(urls).not.toContain('/auth/register/begin')
    expect(container.querySelector('input')).not.toBeNull()
  })
})
