import { WorkflowTrace, createFrameClient, crdListPath } from '@/lib/frame-sdk'
import { config } from '@/lib/frame-config'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Badge } from '@/components/ui/badge'
import { useLiveResource } from '@/hooks/useLiveResource'
import { LiveStates } from '@/components/LiveStates'
import { ArrowRight } from '@phosphor-icons/react'
import { useI18n } from '@/i18n/context'
import { PageHeader } from '@/components/Primitives'
import { fixed } from '@/i18n'

const frame = createFrameClient()

const phaseTone = (p: string) =>
  p === 'Succeeded' ? 'text-accent' : p === 'Running' ? 'text-primary' : p === 'Failed' || p === 'Error' ? 'text-destructive' : 'text-warning'

const dur = (ms: number) => (ms >= 1000 ? `${fixed(ms / 1000, 1)}s` : `${ms}ms`)

export function LineageView() {
  const { t, tn } = useI18n()
  const { state, reload } = useLiveResource<WorkflowTrace[]>(
    () => frame.cluster.workflows(),
    [],
    [crdListPath('argoproj.io', 'v1alpha1', 'workflows', config().namespaces.argo)],
  )
  const traces = state.phase === 'ready' ? state.data : []

  return (
    <div className="space-y-6">
      <PageHeader state={state} onReload={reload}>
        <CardContent>
          <p className="text-sm text-muted-foreground">
            {t('lineage.desc')}
          </p>
        </CardContent>
      </PageHeader>

      <LiveStates state={state} emptyLabel={t('lineage.empty')} />

      {state.phase === 'ready' &&
        traces.map((tr) => {
          const maxDur = Math.max(1, ...tr.spans.map((s) => s.durationMs))
          return (
            <Card key={tr.name}>
              <CardHeader>
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <div>
                    <CardTitle className="font-mono text-lg">{tr.name}</CardTitle>
                    <p className="text-xs text-muted-foreground font-mono">
                      {tn('lineage.steps', tr.spans.length)} · {t('lineage.total', { duration: dur(tr.totalDurationMs) })}
                    </p>
                  </div>
                  <Badge variant="outline" className={`font-mono ${phaseTone(tr.phase)} border-current`}>
                    {tr.phase}
                  </Badge>
                </div>
              </CardHeader>
              <CardContent className="space-y-3">
                {/* lineage chain */}
                <div className="flex flex-wrap items-center gap-1">
                  {tr.spans.map((s, i) => (
                    <span key={s.name} className="flex items-center gap-1">
                      <Badge variant="outline" className={`font-mono text-[10px] ${phaseTone(s.phase)} border-current`}>
                        {s.name}
                      </Badge>
                      {i < tr.spans.length - 1 && <ArrowRight size={11} className="text-muted-foreground" />}
                    </span>
                  ))}
                </div>
                {/* span Gantt — bars offset by real start time, so sequential
                    steps cascade instead of all starting at the left. */}
                <div className="space-y-1">
                  {tr.spans.map((s) => {
                    const span0 = tr.startedAt ? new Date(tr.startedAt).getTime() : 0
                    const total = tr.totalDurationMs || maxDur
                    const offset = s.startedAt && span0 ? ((new Date(s.startedAt).getTime() - span0) / total) * 100 : 0
                    const width = (s.durationMs / total) * 100
                    return (
                      <div key={s.name} className="flex items-center gap-2">
                        <span className="font-mono text-[10px] w-40 truncate text-muted-foreground">{s.name}</span>
                        <div className="flex-1 h-3 bg-secondary/40 rounded overflow-hidden relative">
                          <div
                            className={`h-full rounded absolute ${
                              s.phase === 'Succeeded' ? 'bg-accent' : s.phase === 'Running' ? 'bg-primary' : 'bg-destructive'
                            }`}
                            style={{ left: `${Math.min(98, Math.max(0, offset))}%`, width: `${Math.max(2, Math.min(100 - offset, width))}%` }}
                          />
                        </div>
                        <span className="font-mono text-[10px] w-14 text-right text-muted-foreground">{dur(s.durationMs)}</span>
                      </div>
                    )
                  })}
                </div>
              </CardContent>
            </Card>
          )
        })}
    </div>
  )
}
