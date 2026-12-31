import { identityFromToken, isAdminToken, type Identity } from '@/lib/auth'

/**
 * Who is signed in, read from the token `auth.ts` publishes. It decides what the
 * screens show, nothing else: the apiserver is what refuses a non-admin write.
 * No token, or one that does not decode, is not an admin.
 */
export function useSession(): { identity: Identity | undefined; admin: boolean } {
  const token = (globalThis as Record<string, unknown>).__HEARTHRACK_TOKEN__
  if (typeof token !== 'string') return { identity: undefined, admin: false }
  return { identity: identityFromToken(token), admin: isAdminToken(token) }
}
