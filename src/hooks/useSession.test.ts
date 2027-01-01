import { afterEach, describe, expect, it } from 'vitest'
import { useSession as session } from './useSession'

const g = globalThis as Record<string, unknown>
const token = (claims: object) => `h.${btoa(JSON.stringify(claims))}.s`

describe('useSession', () => {
  afterEach(() => {
    delete g.__HEARTHRACK_TOKEN__
  })

  it('is admin only for a token carrying the admins group', () => {
    g.__HEARTHRACK_TOKEN__ = token({ email: 'a@example.com', groups: ['admins'] })
    expect(session()).toMatchObject({ admin: true, identity: { email: 'a@example.com' } })
  })

  it('is not admin without a token, with a bad one, or without the group', () => {
    for (const t of [undefined, 'garbage', token({ groups: ['admins'] }), token({ email: 'a@example.com', groups: ['users'] })]) {
      g.__HEARTHRACK_TOKEN__ = t
      expect(session().admin).toBe(false)
    }
  })
})
