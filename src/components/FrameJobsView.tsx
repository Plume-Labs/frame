import { useState } from 'react'
import { toast } from 'sonner'
import { Job, retryJobSpec, coreListPath, createFrameClient, frameListPath } from '@/lib/frame-sdk'
import { retryJobName } from '@/lib/job-names'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { isStaleRead, useLiveResource } from '@/hooks/useLiveResource'
import { LiveStates, StaleNotice } from '@/components/LiveStates'
import { Queue, ArrowClockwise, CheckCircle, Spinner, XCircle, Clock, ArrowCounterClockwise, Prohibit } from '@phosphor-icons/react'
import { useI18n } from '@/i18n/context'
import { richText } from '@/i18n/rich'
import type { MessageKey } from '@/i18n'

const frame = createFrameClient()

const STATUS_LABEL: Record<Job['status'], MessageKey> = {
  running: 'jobs.status.running',
  completed: 'jobs.status.completed',
  failed: 'jobs.status.failed',
  queued: 'jobs.status.queued',
}

const STATUS: Record<Job['status'], { tone: string; icon: React.ReactNode }> = {
  running: { tone: 'text-primary', icon: <Spinner className="animate-spin" size={12} /> },
  completed: { tone: 'text-accent', icon: <CheckCircle size={12} /> },
  failed: { tone: 'text-destructive', icon: <XCircle size={12} /> },
  queued: { tone: 'text-muted-foreground', icon: <Clock size={12} /> },
}

export function FrameJobsView() {
  const { t, locale } = useI18n()
  const { state, reload } = useLiveResource<{ items: Job[] }>(
    () => frame.jobs.list(),
    [],
    [frameListPath('framejobs')],
  )
  const jobs = state.phase === 'ready' ? state.data.items : []
  const stale = isStaleRead(state)
  // sandboxJobs() lists real Pods (sandbox pods, cluster-wide by
  // selector) through k8sFetch — the same kind of read jobs.list() above
  // watches, and it predates this mechanism only because it predates the
  // branch that added one.
  const { state: nsState } = useLiveResource(
    () => frame.cluster.sandboxJobs(),
    [],
    [coreListPath('pods')],
  )
  const ns = nsState.phase === 'ready' ? nsState.data : null
  const [cancelTarget, setCancelTarget] = useState<Job | null>(null)
  const [busy, setBusy] = useState<string | null>(null)

  async function doCancel(job: Job) {
    setBusy(job.id)
    try {
      await frame.jobs.cancel(job.id)
      toast.success(t('jobs.cancelled', { name: job.name }))
      reload()
    } catch (e) {
      toast.error(t('jobs.cancelFailed', { name: job.name }), { description: e instanceof Error ? e.message : String(e) })
    } finally {
      setBusy(null)
      setCancelTarget(null)
    }
  }

  async function doRetry(job: Job) {
    setBusy(job.id)
    try {
      const retryName = retryJobName(job.name)
      const spec = retryJobSpec(job, retryName)
      if (!spec) {
        toast.error(t('jobs.cannotRetry', { name: job.name }), { description: t('jobs.cannotRetryWhy') })
        return
      }
      await frame.jobs.submit(spec)
      toast.success(t('jobs.resubmitted', { name: retryName }))
      reload()
    } catch (e) {
      toast.error(t('jobs.retryFailed', { name: job.name }), { description: e instanceof Error ? e.message : String(e) })
    } finally {
      setBusy(null)
    }
  }

  return (
    <div className="space-y-6">
      {ns && (ns.recent.length > 0 || Object.keys(ns.byPhase).length > 0) && (
        <Card>
          <CardHeader>
            <CardTitle className="font-mono text-base flex items-center gap-2">
              <Queue className="text-primary" size={18} /> {t('jobs.sandbox')}
            </CardTitle>
          </CardHeader>
          <CardContent className="space-y-2">
            <div className="flex flex-wrap gap-2 text-[11px] font-mono">
              {Object.entries(ns.byPhase).map(([p, n]) => (
                <Badge key={p} variant="outline" className={`border-current ${p === 'Running' ? 'text-primary' : p === 'Failed' ? 'text-destructive' : p === 'Succeeded' ? 'text-accent' : 'text-muted-foreground'}`}>{n} {p}</Badge>
              ))}
              {ns.recent.length === 0 && <span className="text-muted-foreground">{t('jobs.noSandbox')}</span>}
            </div>
            {ns.recent.map((r) => (
              <div key={r.name} className="flex items-center gap-2 text-[11px] font-mono">
                <span className="flex-1 truncate">{r.name}</span>
                <span className="text-muted-foreground">{r.node}</span>
                <Badge variant="secondary" className="text-[10px]">{r.phase}</Badge>
              </div>
            ))}
          </CardContent>
        </Card>
      )}
      <Card>
        <CardHeader>
          <CardTitle className="font-mono text-xl flex items-center gap-2">
            <Queue className="text-primary" />
            {t('jobs.title')}
            <Button
              variant="outline"
              size="sm"
              className="ml-auto font-mono gap-1.5"
              onClick={reload}
              disabled={state.phase === 'loading'}
            >
              <ArrowClockwise className={state.phase === 'loading' ? 'animate-spin' : ''} />
              {t('common.refresh')}
            </Button>
          </CardTitle>
        </CardHeader>
        <CardContent>
          <p className="text-sm text-muted-foreground">
            {richText(t('jobs.desc'), { kind: <span className="font-mono">FrameJob</span> })}
          </p>
        </CardContent>
      </Card>

      <LiveStates state={state} emptyLabel={t('jobs.empty')} />
      <StaleNotice state={nsState} />

      {state.phase === 'ready' &&
        jobs.map((j) => {
          const s = STATUS[j.status]
          return (
            <Card key={j.id}>
              <CardHeader>
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <div className="min-w-0">
                    <CardTitle className="font-mono text-lg truncate">{j.name}</CardTitle>
                    <p className="text-xs text-muted-foreground font-mono">
                      {j.pipeline || (j.container ? t('jobs.container', { image: j.container.image }) : t('jobs.unknownWorkload'))} · {j.namespace}
                    </p>
                  </div>
                  <Badge variant="outline" className={`font-mono ${s.tone} border-current gap-1`}>
                    {s.icon}
                    {t(STATUS_LABEL[j.status])}
                  </Badge>
                </div>
              </CardHeader>
              <CardContent className="flex flex-wrap items-center gap-2 text-[10px] font-mono">
                <Badge variant="outline">{t('jobs.class', { name: j.serviceClass })}</Badge>
                <Badge variant="outline">{t('jobs.priority', { n: j.priority })}</Badge>
                <Badge variant="outline">{t('jobs.gpu', { n: j.gpuCount })}</Badge>
                <Badge variant="outline">
                  {t('jobs.created', { when: new Date(j.createdAt).toLocaleString(locale) })}
                </Badge>
                <div className="ml-auto flex gap-2">
                  {j.status === 'failed' && (
                    <Button
                      variant="outline"
                      size="sm"
                      className="font-mono gap-1.5"
                      disabled={busy === j.id || stale}
                      onClick={() => doRetry(j)}
                    >
                      <ArrowCounterClockwise className={busy === j.id ? 'animate-spin' : ''} />
                      {t('jobs.retry')}
                    </Button>
                  )}
                  {(j.status === 'queued' || j.status === 'running') && (
                    <Button
                      variant="outline"
                      size="sm"
                      className="font-mono gap-1.5 text-destructive border-destructive/40 hover:bg-destructive/10"
                      disabled={busy === j.id || stale}
                      onClick={() => setCancelTarget(j)}
                    >
                      <Prohibit />
                      {t('common.cancel')}
                    </Button>
                  )}
                </div>
              </CardContent>
            </Card>
          )
        })}

      <AlertDialog open={!!cancelTarget} onOpenChange={(open) => !open && setCancelTarget(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t('jobs.confirmTitle', { name: cancelTarget?.name ?? '' })}</AlertDialogTitle>
            <AlertDialogDescription>
              {t('jobs.confirmDesc')}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t('jobs.keep')}</AlertDialogCancel>
            <AlertDialogAction
              className="bg-destructive text-destructive-foreground hover:bg-destructive/90"
              disabled={stale}
              onClick={() => cancelTarget && doCancel(cancelTarget)}
            >
              {t('jobs.cancelJob')}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  )
}
