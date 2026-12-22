/** What the top bar says, decided apart from the markup so it can be tested. */
import type { Finding, unreadSources } from '@/lib/findings'
import { installOperation, osdOperation, updateOperation, type Operation } from '@/lib/operations'
import type { Install } from '@/lib/installs'
import type { OSDReplacement } from '@/lib/osd-replacement'
import type { UpdateRequestView } from '@/lib/frame-sdk'
import type { ScreenId, TabId } from '@/lib/nav'
import type { MessageKey } from '@/i18n'

export type PillStatus = 'ok' | 'partial' | 'unknown' | 'warning' | 'destructive'

/**
 * `ok` only when nothing was found AND every source was read, by its last
 * refresh, AND answered with something: `partial` is a source with nothing to read.
 */
export function pillStatus(findings: Pick<Finding, 'tone'>[], unread: ReturnType<typeof unreadSources>): PillStatus {
  if (findings.length > 0) return findings.some((f) => f.tone === 'destructive') ? 'destructive' : 'warning'
  if (unread.loading.length + unread.failed.length + unread.stale.length > 0) return 'unknown'
  return unread.unavailable.length > 0 ? 'partial' : 'ok'
}

export interface TrayEntry {
  key: string
  title: { key: MessageKey; params?: Record<string, string | number> }
  operation: Operation
  screen: ScreenId
  tab?: TabId
}

const ACTIVE = ['running', 'waiting', 'paused']

/** The operations not over yet. A finished or failed one stays on its own screen. */
export function activeOperations({
  installs = [],
  replacements = [],
  updates = [],
}: {
  installs?: Install[]
  replacements?: OSDReplacement[]
  updates?: UpdateRequestView[]
}): TrayEntry[] {
  return [
    ...installs.map((i): TrayEntry => ({
      key: `install-${i.namespace}/${i.name}`,
      title: { key: 'shell.op.install', params: { machine: i.machineRef } },
      operation: installOperation(i),
      screen: 'hardware',
      tab: 'installs',
    })),
    ...replacements.map((r): TrayEntry => ({
      key: `osd-${r.namespace}/${r.name}`,
      title: { key: 'shell.op.osd', params: { osd: r.osdID } },
      operation: osdOperation(r),
      screen: 'storage',
      tab: 'storage-osd-replacement',
    })),
    ...updates.map((u): TrayEntry => ({
      key: `update-${u.name}`,
      title: u.rollback ? { key: 'shell.op.rollback' } : { key: 'shell.op.update', params: { version: u.targetVersion } },
      operation: updateOperation(u),
      screen: 'updates',
    })),
  ].filter((e) => ACTIVE.includes(e.operation.status))
}
