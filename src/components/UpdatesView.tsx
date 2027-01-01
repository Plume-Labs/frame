import { useState } from 'react'
import { CheckCircle, Copy, Warning } from '@phosphor-icons/react'
import { toast } from 'sonner'
import { config, type UpdateApp } from '@/lib/hearthrack-config'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { LiveStates } from '@/components/LiveStates'
import { isStaleRead, useLiveResource } from '@/hooks/useLiveResource'
import { useI18n } from '@/i18n/context'
import {
  HEARTHRACK_SYSTEM_NAMESPACE,
  UPDATE_WATCH_PATHS,
  createHearthrackClient,
  HearthrackAPIError,
  type ReleaseView,
  type RunningComponent,
  type UpdateRequestView,
} from '@/lib/hearthrack-sdk'
import { OneClickUpdateCard } from '@/components/OneClickUpdateCard'
import { NodeUpdatesCard } from '@/components/NodeUpdatesCard'
import type { NodeUpdateRow } from '@/lib/node-updates'
import { isTerminal as installTerminal } from '@/lib/installs'
import { isTerminal as replacementTerminal } from '@/lib/osd-replacement'
import {
  buildPreparation,
  cephDisturbance,
  cephRefusal,
  countUnready,
  disturbances,
  isCommitId,
  isVersionRef,
  parseImage,
  summarizeVersions,
  type ActivityCounts,
} from '@/lib/updates'
import { PageHeader } from '@/components/Primitives'

const hearthrack = createHearthrackClient()

/** One extra application: its workloads, or why they could not be read. */
interface AppReading {
  app: UpdateApp
  components: RunningComponent[]
  error?: string
}

interface UpdatesData {
  components: RunningComponent[]
  apps: AppReading[]
  activity: ActivityCounts
  /** Every CephCluster's health; [] without Ceph, null when unreadable. */
  cephHealths: string[] | null
  releases: ReleaseView[]
  requests: UpdateRequestView[]
  /** Why the update CRs could not be read, other than "not installed". */
  updateError: string
  /** Pending package updates per node; absent until read. */
  nodeUpdates?: { rows: NodeUpdateRow[]; prometheus: boolean }
}

async function readApp(app: UpdateApp): Promise<AppReading> {
  try {
    return { app, components: await hearthrack.updates.running(app.namespace) }
  } catch (e) {
    // One namespace the console may not read must not blank the whole screen.
    return { app, components: [], error: e instanceof Error ? e.message : String(e) }
  }
}

/** An install that predates the update CRDs answers 404: no releases, no error. Anything else is shown. */
async function readUpdateCRs(): Promise<{ releases: ReleaseView[]; requests: UpdateRequestView[]; error: string }> {
  try {
    const [releases, requests] = await Promise.all([hearthrack.updates.releases(), hearthrack.updates.requests()])
    return { releases, requests, error: '' }
  } catch (e) {
    if (e instanceof HearthrackAPIError && e.statusCode === 404) return { releases: [], requests: [], error: '' }
    return { releases: [], requests: [], error: e instanceof Error ? e.message : String(e) }
  }
}

async function load(): Promise<UpdatesData> {
  const [components, jobs, installs, replacements, apps, cr, cephHealths, nodeUpdates] = await Promise.all([
    hearthrack.updates.running(),
    hearthrack.jobs.list(),
    hearthrack.installs.list(),
    hearthrack.osdReplacements.list(),
    Promise.all(config().updates.apps.map(readApp)),
    readUpdateCRs(),
    hearthrack.updates.cephHealths(),
    hearthrack.cluster.nodeUpdates(),
  ])
  return {
    components,
    apps,
    releases: cr.releases,
    requests: cr.requests,
    updateError: cr.error,
    cephHealths,
    nodeUpdates,
    activity: {
      runningJobs: jobs.items.filter((j) => j.status === 'running').length,
      installsInProgress: installs.filter((i) => !installTerminal(i.phase)).length,
      osdReplacementsActive: replacements.filter((r) => !replacementTerminal(r.phase)).length,
      unreadyComponents: countUnready(components),
    },
  }
}

// Component changes arrive by watch; jobs, installs and replacements by a slow
// poll, since the screen only needs a recent answer to "is now a good moment".

export function UpdatesView() {
  const { t } = useI18n()
  const appNamespaces = config().updates.apps.map((a) => a.namespace).join(',')
  const { state, reload } = useLiveResource<UpdatesData>(load, [appNamespaces], [...UPDATE_WATCH_PATHS], 30000)
  const ns = HEARTHRACK_SYSTEM_NAMESPACE

  return (
    <div className="space-y-6">
      <PageHeader
        state={state}
        onReload={() => reload()}
        summary={state.phase === 'ready' && state.data.components.length > 0 && <VersionLine components={state.data.components} />}
      >
        <CardContent>
          <p className="text-sm text-muted-foreground">{t('updates.intro', { ns })}</p>
        </CardContent>
      </PageHeader>

      <LiveStates state={state} emptyLabel={t('updates.empty', { ns })} />

      {state.phase === 'ready' && state.data.components.length === 0 && (
        <Card>
          <CardContent className="py-10 text-center text-sm text-muted-foreground">
            {t('updates.empty', { ns })}
          </CardContent>
        </Card>
      )}

      {state.phase === 'ready' && state.data.components.length > 0 && <Body data={state.data} onChanged={() => reload()} stale={isStaleRead(state)} />}

      {state.phase === 'ready' && state.data.nodeUpdates && <NodeUpdatesCard {...state.data.nodeUpdates} />}

      {state.phase === 'ready' && <Manual data={state.data} />}
    </div>
  )
}

function VersionLine({ components }: { components: RunningComponent[] }) {
  const { t } = useI18n()
  const summary = summarizeVersions(components)
  return (
    <p className="flex items-center gap-2">
      {summary.mixed ? <Warning className="text-warning" /> : <CheckCircle className="text-primary" />}
      {summary.mixed
        ? t('updates.version.mixed', { versions: summary.versions.join(', ') })
        : t('updates.version.single', { version: summary.dominant })}
    </p>
  )
}

/** The decision first; what runs is folded under it. */
function Body({ data, onChanged, stale }: { data: UpdatesData; onChanged: () => void; stale: boolean }) {
  const { t } = useI18n()
  return (
    <>
      <OneClickUpdateCard
        releases={data.releases}
        requests={data.requests}
        reasons={disturbances(data.activity).concat(cephDisturbance(data.cephHealths) ?? cephRefusal(data.requests) ?? [])}
        runningImages={data.components.map((c) => c.image)}
        error={data.updateError}
        onChanged={onChanged}
        stale={stale}
      />
      <details>
        <summary className="cursor-pointer text-sm">
          {t('updates.components.title')} ({data.components.length})
        </summary>
        <Card className="mt-2">
          <CardContent className="overflow-x-auto">
            <ComponentsTable components={data.components} />
          </CardContent>
        </Card>
      </details>
    </>
  )
}

/** Other applications and the by-hand preparation, folded unless a read failed or versions are mixed. */
function Manual({ data }: { data: UpdatesData }) {
  const { t } = useI18n()
  const { gitopsUrl, prepareCommands } = config().updates
  const own = data.components.length > 0 && Boolean(gitopsUrl || prepareCommands)
  if (!own && data.apps.length === 0) return null
  return (
    <details open={data.apps.some((r) => r.error || summarizeVersions(r.components).mixed) || undefined}>
      <summary className="cursor-pointer text-sm">{t('updates.manual.title')}</summary>
      <div className="mt-2 space-y-6">
        {own && (
          <PrepareCard
            components={data.components}
            activity={data.activity}
            gitopsUrl={gitopsUrl}
            template={prepareCommands}
          />
        )}
        {data.apps.map((r) => (
          <AppSection key={r.app.namespace} reading={r} activity={data.activity} />
        ))}
      </div>
    </details>
  )
}

function ComponentsTable({ components }: { components: RunningComponent[] }) {
  const { t } = useI18n()
  return (
    <table className="w-full text-sm">
      <thead>
        <tr className="text-left text-muted-foreground">
          <th className="py-1 pr-4">{t('updates.col.name')}</th>
          <th className="py-1 pr-4">{t('updates.col.image')}</th>
          <th className="py-1 pr-4">{t('updates.col.version')}</th>
          <th className="py-1">{t('updates.col.ready')}</th>
        </tr>
      </thead>
      <tbody>
        {components.map((c) => {
          const img = parseImage(c.image)
          return (
            <tr key={`${c.kind}/${c.name}`} className="border-t border-border">
              <td className="font-mono py-1 pr-4">{c.name}</td>
              <td className="font-mono py-1 pr-4 break-all">{img.repository}</td>
              <td className="py-1 pr-4">
                <Badge variant="outline">{img.version || t('updates.untagged')}</Badge>
              </td>
              <td className="py-1">
                {c.readyReplicas}/{c.desiredReplicas}
              </td>
            </tr>
          )
        })}
      </tbody>
    </table>
  )
}

/** Another application on the cluster: what runs in its namespace, and its own preparation card. */
function AppSection({ reading, activity }: { reading: AppReading; activity: ActivityCounts }) {
  const { t } = useI18n()
  const { app, components, error } = reading
  const summary = summarizeVersions(components)
  return (
    <>
      <Card>
        <CardHeader>
          <CardTitle className="font-mono text-base">{app.name}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-2 overflow-x-auto text-sm">
          {error ? (
            <p role="alert" className="flex items-center gap-2 text-destructive">
              <Warning />
              {t('updates.app.unreadable', { ns: app.namespace })}
            </p>
          ) : components.length === 0 ? (
            <p className="text-muted-foreground">{t('updates.app.empty', { ns: app.namespace })}</p>
          ) : (
            <>
              <p className="flex items-center gap-2">
                {summary.mixed ? <Warning className="text-warning" /> : <CheckCircle className="text-primary" />}
                {summary.mixed
                  ? t('updates.version.mixed', { versions: summary.versions.join(', ') })
                  : t('updates.version.single', { version: summary.dominant })}
              </p>
              <ComponentsTable components={components} />
            </>
          )}
        </CardContent>
      </Card>
      <PrepareCard
        name={app.name}
        components={components}
        activity={activity}
        gitopsUrl={app.gitopsUrl}
        template={app.prepareCommands}
        allowVersionRef
      />
    </>
  )
}

/**
 * Prepares an update, never performs one. The output is text to copy: the
 * cluster changes only through the site's GitOps pipeline, after review.
 * Hidden until the site configures it, since the steps are the site's.
 */
function PrepareCard({
  name,
  components,
  activity,
  gitopsUrl,
  template: prepareCommands,
  allowVersionRef,
}: {
  name?: string
  components: RunningComponent[]
  activity: ActivityCounts
  gitopsUrl: string
  template: string
  allowVersionRef?: boolean
}) {
  const { t } = useI18n()
  const [target, setTarget] = useState('')
  const [text, setText] = useState('')
  if (!gitopsUrl && !prepareCommands) return null

  const id = target.trim().toLowerCase()
  const valid = allowVersionRef ? isVersionRef(target.trim()) : isCommitId(id)

  function prepare() {
    setText(
      buildPreparation({
        name,
        allowVersionRef,
        target: allowVersionRef ? target.trim() : id,
        components,
        reasons: disturbances(activity),
        template: prepareCommands,
        gitopsUrl,
        now: new Date(),
      }),
    )
  }

  async function copy() {
    try {
      await navigator.clipboard.writeText(text)
      toast.success(t('updates.prepare.copied'))
    } catch {
      toast.error(t('updates.prepare.copyFailed'))
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">
          {name ? t('updates.prepare.titleFor', { name }) : t('updates.prepare.title')}
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-3 text-sm">
        <p className="text-muted-foreground">{allowVersionRef ? t('updates.prepare.introRef') : t('updates.prepare.intro')}</p>
        <div className="flex flex-wrap items-center gap-2">
          <input
            className="h-9 rounded-md border border-border bg-background px-3 font-mono text-sm"
            value={target}
            onChange={(e) => setTarget(e.target.value)}
            placeholder={allowVersionRef ? t('updates.prepare.targetRef') : t('updates.prepare.target')}
            aria-label={allowVersionRef ? t('updates.prepare.targetRef') : t('updates.prepare.target')}
            spellCheck={false}
          />
          <Button size="sm" onClick={prepare} disabled={!valid || !prepareCommands}>
            {t('updates.prepare.button')}
          </Button>
          {gitopsUrl && (
            <a className="text-primary underline" href={gitopsUrl} target="_blank" rel="noreferrer noopener">
              {t('updates.prepare.repo')}
            </a>
          )}
        </div>
        {target !== '' && !valid && (
          <p className="text-destructive">
            {allowVersionRef ? t('updates.prepare.invalidRef') : t('updates.prepare.invalid')}
          </p>
        )}
        {text && (
          <div className="space-y-2">
            <pre className="overflow-x-auto rounded-md border border-border bg-muted p-3 text-xs">{text}</pre>
            <Button variant="outline" size="sm" className="gap-1.5" onClick={copy}>
              <Copy />
              {t('updates.prepare.copy')}
            </Button>
          </div>
        )}
      </CardContent>
    </Card>
  )
}
