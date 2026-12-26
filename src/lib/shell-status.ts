/** What the top bar says, decided apart from the markup so it can be tested. */
import type { Finding, unreadSources } from '@/lib/findings'

export type PillStatus = 'ok' | 'partial' | 'unknown' | 'warning' | 'destructive'

/**
 * `ok` only when nothing was found AND every source was read, by its last
 * refresh, AND answered with something: `partial` is a source with nothing to read.
 */
export function pillStatus(findings: Pick<Finding, 'tone'>[], unread: ReturnType<typeof unreadSources>): PillStatus {
  // 'primary' is information (an update is there), not something wrong.
  const wrong = findings.filter((f) => f.tone !== 'primary')
  if (wrong.length > 0) return wrong.some((f) => f.tone === 'destructive') ? 'destructive' : 'warning'
  if (unread.loading.length + unread.failed.length + unread.stale.length > 0) return 'unknown'
  return unread.unavailable.length > 0 ? 'partial' : 'ok'
}
