import { useState } from 'react'
import { ClusterEvent, createHearthrackClient, coreListPath } from '@/lib/hearthrack-sdk'
import { CardContent } from '@/components/ui/card'
import { Badge } from '@/components/ui/badge'
import { ScrollArea } from '@/components/ui/scroll-area'
import { useLiveResource } from '@/hooks/useLiveResource'
import { useI18n } from '@/i18n/context'
import { LiveStates } from '@/components/LiveStates'
import { PageHeader } from '@/components/Primitives'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { bmcEvent, filterEvents, type EventFilter } from '@/lib/bmc-events'

const hearthrack = createHearthrackClient()

// Rows rendered after filtering; the filters, not scrolling, find a machine.
const EVENTS_SHOWN = 200
const FILTERS: EventFilter[] = ['all', 'warning', 'hardware', 'hardware-critical']

export function ClusterEventsView() {
  const { t, locale } = useI18n()
  const { state, reload } = useLiveResource<ClusterEvent[]>(
    () => hearthrack.cluster.events(Infinity),
    [],
    [coreListPath('events')],
  )
  const [filter, setFilter] = useState<EventFilter>('all')
  const [query, setQuery] = useState('')
  const all = state.phase === 'ready' ? state.data : []
  const events = filterEvents(all, filter, query, EVENTS_SHOWN)

  return (
    <div className="space-y-6">
      <PageHeader state={state} onReload={reload}>
        {state.phase === 'ready' && (
          <CardContent className="space-y-3">
            <div className="flex flex-wrap items-end gap-3">
              <div className="space-y-1">
                <Label htmlFor="events-filter">{t('events.filter.label')}</Label>
                <select
                  id="events-filter"
                  className="bg-transparent border border-border rounded px-2 py-1.5 text-sm"
                  value={filter}
                  onChange={(e) => setFilter(e.target.value as EventFilter)}
                >
                  {FILTERS.map((f) => (
                    <option key={f} value={f}>{t(`events.filter.${f}`)}</option>
                  ))}
                </select>
              </div>
              <div className="space-y-1">
                <Label htmlFor="events-search">{t('events.search.label')}</Label>
                <Input
                  id="events-search"
                  value={query}
                  placeholder={t('events.search.placeholder')}
                  onChange={(e) => setQuery(e.target.value)}
                />
              </div>
            </div>
            {all.length > 0 && events.length === 0 && (
              <p className="text-xs text-muted-foreground">{t('events.noMatch')}</p>
            )}
            <ScrollArea className="h-[520px]">
              <div className="space-y-1">
                {events.map((e, i) => {
                  const bmc = bmcEvent(e)
                  return (
                    <div
                      key={`${e.involvedObject}-${e.reason}-${i}`}
                      className="flex items-start gap-3 p-2 rounded border border-border/50 bg-secondary/20"
                      title={bmc ? t('events.bmc.title', { machine: bmc.machine }) : undefined}
                    >
                      <Badge
                        variant="outline"
                        className={`shrink-0 text-xs ${
                          bmc?.severity === 'critical'
                            ? 'text-destructive border-destructive/40'
                            : e.type === 'Warning' ? 'text-warning border-warning/40' : 'text-muted-foreground'
                        }`}
                      >
                        {bmc ? t(`events.bmc.${bmc.severity}`) : e.reason}
                      </Badge>
                      <div className="min-w-0 flex-1">
                        <div className="text-xs text-foreground break-words">
                          {bmc && <span className="font-semibold">{bmc.machine} · </span>}
                          {e.message}
                        </div>
                        <div className="text-xs text-muted-foreground font-mono mt-0.5">
                          {e.namespace ? `${e.namespace}/` : ''}
                          {e.involvedObject}
                          {e.count > 1 ? ` ·×${e.count}` : ''}
                          {e.lastTimestamp ? ` · ${new Date(e.lastTimestamp).toLocaleTimeString(locale)}` : ''}
                        </div>
                      </div>
                    </div>
                  )
                })}
              </div>
            </ScrollArea>
          </CardContent>
        )}
      </PageHeader>

      <LiveStates state={state} emptyLabel={t('events.empty')} />
    </div>
  )
}
