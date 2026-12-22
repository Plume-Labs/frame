import { useState } from 'react'
import { ArrowsClockwise } from '@phosphor-icons/react'
import { OperationStepper } from '@/components/OperationStepper'
import { StaleNotice } from '@/components/LiveStates'
import { Button } from '@/components/ui/button'
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle, SheetTrigger } from '@/components/ui/sheet'
import { ifInstalled } from '@/hooks/useFindingSources'
import { useLiveResource } from '@/hooks/useLiveResource'
import { useNavigation } from '@/hooks/useNavigation'
import { useI18n } from '@/i18n/context'
import { collectOperations, held, unreadSources } from '@/lib/findings'
import { createFrameClient } from '@/lib/frame-sdk'

const frame = createFrameClient()

// On every screen, so a slow poll and no watch (see StatusPill).
const POLL_MS = 60_000

const SOURCE_LABEL = {
  installs: 'shell.src.installs',
  replacements: 'shell.src.replacements',
  models: 'shell.src.models',
  updates: 'shell.src.updates',
} as const

/** The long operations in progress, whichever screen started them. */
export function OperationsTray() {
  const { t, tm, tn } = useI18n()
  const { navigate } = useNavigation()
  const [open, setOpen] = useState(false)
  const installs = useLiveResource(() => ifInstalled(frame.installs.list()), [], [], POLL_MS, true).state
  const replacements = useLiveResource(() => ifInstalled(frame.osdReplacements.list()), [], [], POLL_MS, true).state
  const models = useLiveResource(() => ifInstalled(frame.inference.instances()), [], [], POLL_MS, true).state
  const updates = useLiveResource(() => ifInstalled(frame.updates.requests()), [], [], POLL_MS, true).state
  const sources = { installs, replacements, models, updates }

  const requests = held(updates)
  const entries = collectOperations({
    installs: held(installs),
    replacements: held(replacements),
    models: held(models),
    updates: requests && { requests },
  })
  const unread = unreadSources(sources)
  // A count over sources nobody has read is not "nothing running".
  const complete = unread.loading.length + unread.failed.length + unread.stale.length === 0
  const label = complete
    ? tn('shell.ops.running', entries.length)
    : t('shell.ops.partial', { count: entries.length })
  const failed = [...unread.loading, ...unread.failed] as (keyof typeof SOURCE_LABEL)[]

  return (
    <Sheet open={open} onOpenChange={setOpen}>
      <SheetTrigger asChild>
        <Button variant="ghost" size="sm" className="gap-1.5 font-mono text-xs" aria-label={label} title={label}>
          <ArrowsClockwise size={16} aria-hidden="true" />
          <span aria-hidden="true">
            {entries.length}
            {!complete && '?'}
          </span>
        </Button>
      </SheetTrigger>
      <SheetContent className="overflow-y-auto">
        <SheetHeader>
          <SheetTitle>{t('shell.ops.title')}</SheetTitle>
          <SheetDescription>{label}</SheetDescription>
        </SheetHeader>
        <div className="space-y-4 px-4 pb-4">
          {Object.entries(sources).map(([name, state]) => (
            <StaleNotice key={name} state={state} label={t(SOURCE_LABEL[name as keyof typeof SOURCE_LABEL])} />
          ))}
          {failed.length > 0 && (
            <p className="text-xs text-muted-foreground">
              {t('shell.ops.unread', { list: failed.map((n) => t(SOURCE_LABEL[n])).join(', ') })}
            </p>
          )}
          {complete && entries.length === 0 && <p className="text-sm text-muted-foreground">{t('shell.ops.none')}</p>}
          {entries.map((e) => (
            <section key={e.key} className="space-y-2 rounded-lg border border-border p-3">
              <h3 className="text-sm font-bold">{tm(e.title)}</h3>
              <OperationStepper operation={e.operation} className="flex-col" />
              <Button
                variant="outline"
                size="sm"
                onClick={() => {
                  setOpen(false)
                  navigate(e.screen, e.tab)
                }}
              >
                {t('ov.open')}
              </Button>
            </section>
          ))}
        </div>
      </SheetContent>
    </Sheet>
  )
}
