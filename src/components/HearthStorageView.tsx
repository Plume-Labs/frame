import { StorageEntry, createHearthrackClient } from '@/lib/hearthrack-sdk'
import { capacityLine, claimGapLine } from '@/lib/storage'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Badge } from '@/components/ui/badge'
import { useLiveResource } from '@/hooks/useLiveResource'
import { LiveStates } from '@/components/LiveStates'
import { TONE_TEXT, Tone } from '@/lib/thresholds'
import { useI18n } from '@/i18n/context'
import { PageHeader } from '@/components/Primitives'

const hearthrack = createHearthrackClient()

function phaseTone(phase: string): Tone {
  if (phase === 'Ready') return 'accent'
  if (phase === 'Degraded') return 'destructive'
  return 'muted'
}

/**
 * Every HearthStorage entry — the operator's Proxmox-VE-style declaration of
 * where volumes may live, cluster-scoped. One card per entry: type, class,
 * shared/phase, `capacityLine` (usable before raw, never raw alone) and
 * `claimGapLine` (PVC count vs. labelled count — a gap, not a fault).
 *
 * Also renders where the entry is available (the `Available` condition —
 * "all nodes" or the node list the controller wrote) and the reason behind
 * its phase (the `Healthy` condition's message). A `Degraded` entry with no
 * visible reason reproduces exactly the defect this lot's design calls out
 * in §6a: a state nobody can act on.
 */
export function HearthStorageView() {
  const { t, tm } = useI18n()
  const { state, reload } = useLiveResource<StorageEntry[]>(
    () => hearthrack.storage.list(),
    [],
    [hearthrack.storage.watchPath()],
  )
  const entries = state.phase === 'ready' ? state.data : []

  return (
    <div className="space-y-6">
      <PageHeader state={state} onReload={reload} summary={<p className="text-muted-foreground">{t('fst.intro')}</p>} />

      <LiveStates state={state} emptyLabel={t('fst.none')} technical="HearthStorage" />

      {entries.length > 0 && (
        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4">
          {entries.map((e) => (
            <Card key={e.name}>
              <CardHeader className="space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <CardTitle className="font-mono text-lg">{e.name}</CardTitle>
                  <Badge variant="outline" className={`text-xs border-current ${TONE_TEXT[phaseTone(e.phase)]}`}>
                    {e.phase}
                  </Badge>
                </div>
                <div className="flex items-center gap-2 flex-wrap">
                  <Badge variant="outline" className="text-xs">
                    {e.type}
                  </Badge>
                  <Badge variant="outline" className="text-xs">
                    {e.storageClassName}
                  </Badge>
                  <Badge variant="outline" className="text-xs">
                    {t(e.shared ? 'fst.shared' : 'fst.local')}
                  </Badge>
                  {e.adopted && (
                    <Badge variant="outline" className="text-xs text-muted-foreground">
                      {t('fst.adopted')}
                    </Badge>
                  )}
                </div>
              </CardHeader>
              <CardContent className="space-y-2 text-xs">
                <div className="text-foreground">{tm(capacityLine(e.capacity))}</div>
                <div className="text-muted-foreground">{tm(claimGapLine(e.storageClassName, e.claims))}</div>
                <div className="text-muted-foreground">
                  {t('fst.available', { value: e.available?.message || t('fst.unknown') })}
                </div>
                {e.healthy && (
                  <div className={e.healthy.status === 'True' ? 'text-muted-foreground' : TONE_TEXT[phaseTone(e.phase)]}>
                    {e.healthy.message || e.healthy.reason}
                  </div>
                )}
              </CardContent>
            </Card>
          ))}
        </div>
      )}
    </div>
  )
}
