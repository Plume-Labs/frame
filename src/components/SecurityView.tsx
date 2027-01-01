import { useMemo } from 'react'
import { PostureStatus, TetragonActivity, createHearthrackClient, crdListPath } from '@/lib/hearthrack-sdk'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Badge } from '@/components/ui/badge'
import { useLiveResource } from '@/hooks/useLiveResource'
import { LiveStates } from '@/components/LiveStates'
import { Warning, Package, Wrench, Network } from '@phosphor-icons/react'
import { useI18n } from '@/i18n/context'
import type { MessageKey } from '@/i18n'
import { PageHeader } from '@/components/Primitives'
import { useListWindow } from '@/components/ListWindow'
import { expectedActivity } from '@/lib/hearthrack-config'
import {
  actorOf,
  groupDetections,
  SEEN_WINDOW_HOURS,
  type SecurityGroup,
  type SecurityStatus,
  type SecurityTimes,
  type SeenAt,
} from '@/lib/security-groups'

const hearthrack = createHearthrackClient()

const SEV_TONE: Record<string, string> = {
  critical: 'text-destructive',
  high: 'text-warning',
  medium: 'text-accent',
  low: 'text-muted-foreground',
}

// Falco priority → tailwind text colour. Lower rank = more severe.
const TONE: Record<string, string> = {
  emergency: 'text-destructive',
  alert: 'text-destructive',
  critical: 'text-destructive',
  error: 'text-warning',
  warning: 'text-warning',
  notice: 'text-accent',
  informational: 'text-muted-foreground',
  debug: 'text-muted-foreground',
}

const SEV_LABEL: Record<'critical' | 'high' | 'medium' | 'low', MessageKey> = {
  critical: 'sec.sev.critical',
  high: 'sec.sev.high',
  medium: 'sec.sev.medium',
  low: 'sec.sev.low',
}

export function SecurityView() {
  const { t, tn, locale } = useI18n()
  // Falco's Prometheus metrics, not a Kubernetes object — nothing to watch.
  // The page is one line per pod and rule, so large on a large cluster: once a minute, on a visible tab.
  const { state, reload } = useLiveResource<SecurityStatus | null>(() => hearthrack.cluster.security(), [], [], 60_000, true)
  const sec = state.phase === 'ready' ? state.data : null
  // A day of history per counter: heavier still, and precise to five minutes anyway.
  const { state: timesState, reload: reloadTimes } = useLiveResource<SecurityTimes | null>(
    () => hearthrack.cluster.securityTimes(),
    [],
    [],
    300_000,
    true,
  )
  const times = timesState.phase === 'ready' ? timesState.data : null
  const groups = useMemo(() => groupDetections(sec?.events ?? [], expectedActivity(), times), [sec, times])
  const attention = groups.filter((g) => g.bucket === 'attention')
  const info = groups.filter((g) => g.bucket === 'info')
  const expected = groups.filter((g) => g.bucket === 'expected')
  const byPriority = new Map<string, number>()
  for (const g of attention) byPriority.set(g.priority, (byPriority.get(g.priority) ?? 0) + 1)
  const events = (gs: SecurityGroup[]) => gs.reduce((n, g) => n + g.count, 0).toLocaleString(locale)
  // trivy-operator's VulnerabilityReport/ConfigAuditReport are real CRs.
  const { state: postureState, reload: reloadPosture } = useLiveResource<PostureStatus | null>(
    () => hearthrack.cluster.posture(),
    [],
    [
      crdListPath('aquasecurity.github.io', 'v1alpha1', 'vulnerabilityreports'),
      crdListPath('aquasecurity.github.io', 'v1alpha1', 'configauditreports'),
    ],
  )
  const posture = postureState.phase === 'ready' ? postureState.data : null
  // Tetragon's own Prometheus metrics — nothing to watch, same cadence as Falco.
  const { state: tetraState, reload: reloadTetra } = useLiveResource<TetragonActivity | null>(
    () => hearthrack.cluster.tetragon(),
    [],
    [],
    20_000,
  )
  const tetra = tetraState.phase === 'ready' ? tetraState.data : null

  return (
    <div className="space-y-6">
      <PageHeader
        state={state}
        summary={sec && t('sec.source')}
        onReload={() => {
                reload()
                reloadTimes()
                reloadPosture()
                reloadTetra()
              }}
      >
        {sec && (
          <CardContent className="space-y-2">
            <div className="flex flex-wrap items-center gap-3">
              <div className="mr-4">
                <div className="text-xs text-muted-foreground uppercase tracking-wide">{t('sec.attention')}</div>
                <div className="font-bold text-2xl text-foreground" data-testid="sec-attention">{attention.length}</div>
              </div>
              {[...byPriority].map(([p, n]) => (
                <Badge key={p} variant="outline" className={`text-xs border-current ${TONE[p.toLowerCase()] ?? 'text-foreground'}`}>
                  {n} {p}
                </Badge>
              ))}
            </div>
            <p className="text-xs text-muted-foreground">
              {sec.since
                ? t('sec.eventsSince', { n: sec.total.toLocaleString(locale), date: new Date(sec.since).toLocaleString(locale) })
                : t('sec.events', { n: sec.total.toLocaleString(locale) })}{' '}
              {t('sec.split', { attention: events(attention), expected: events(expected), info: events(info) })}
            </p>
            {!sec.actorReported && <p className="text-xs text-warning">{t('sec.actorMissing')}</p>}
            {sec.events.length > 0 && timesState.phase !== 'loading' && !times?.first?.length && (
              <p className="text-xs text-muted-foreground">{t('sec.timesMissing')}</p>
            )}
          </CardContent>
        )}
      </PageHeader>

      <LiveStates state={state} emptyLabel={t('sec.empty')} />

      {sec && (
        <Card>
          <CardHeader><CardTitle className="text-base">{t('sec.attentionTitle')}</CardTitle></CardHeader>
          <CardContent className="space-y-2">
            {attention.length === 0 ? (
              <p className="text-xs text-muted-foreground">{t('sec.attentionNone')}</p>
            ) : (
              <GroupList groups={attention} />
            )}
          </CardContent>
        </Card>
      )}

      {expected.length > 0 && (
        <Card>
          <CardContent>
            <details>
              <summary className="cursor-pointer text-sm">
                {tn('sec.expectedTitle', expected.length)} · {t('sec.events', { n: events(expected) })}
              </summary>
              <p className="my-2 text-xs text-muted-foreground">{t('sec.expectedHint')}</p>
              <GroupList groups={expected} />
            </details>
          </CardContent>
        </Card>
      )}

      {info.length > 0 && (
        <Card>
          <CardContent>
            <details>
              <summary className="cursor-pointer text-sm">
                {tn('sec.infoTitle', info.length)} · {t('sec.events', { n: events(info) })}
              </summary>
              <p className="my-2 text-xs text-muted-foreground">{t('sec.infoHint')}</p>
              <GroupList groups={info} />
            </details>
          </CardContent>
        </Card>
      )}

      {/* ── Posture (trivy-operator): image CVEs + workload misconfigs ── */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-6">
        <Card>
          <CardHeader>
            <CardTitle className="text-base flex items-center gap-2">
              <Package size={16} className="text-primary" /> {t('sec.imageVulns')}
            </CardTitle>
          </CardHeader>
          <CardContent className="space-y-3">
            <LiveStates state={postureState} emptyLabel={t('sec.trivyEmpty')} />
            {posture && (
              <>
                <SevRow s={posture.vulns} suffix={tn('sec.acrossImages', posture.vulns.images)} />
                {posture.topImages.length === 0 ? (
                  <p className="text-xs text-muted-foreground">
                    {t('sec.noCves')}
                  </p>
                ) : (
                  posture.topImages.map((img) => (
                    <div key={img.image} className="flex items-center gap-2 text-xs font-mono">
                      <span className="flex-1 truncate">{img.image}</span>
                      {img.critical > 0 && <Badge variant="outline" className="border-current text-destructive text-xs">{t('sec.crit', { n: img.critical })}</Badge>}
                      {img.high > 0 && <Badge variant="outline" className="border-current text-warning text-xs">{tn('sec.highN', img.high)}</Badge>}
                    </div>
                  ))
                )}
              </>
            )}
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle className="text-base flex items-center gap-2">
              <Wrench size={16} className="text-primary" /> {t('sec.misconfigs')}
            </CardTitle>
          </CardHeader>
          <CardContent className="space-y-3">
            <LiveStates state={postureState} emptyLabel={t('sec.trivyEmpty')} />
            {posture && (
              <>
                <SevRow s={posture.misconfigs} suffix={tn('sec.acrossResources', posture.misconfigs.resources)} />
                {posture.topChecks.map((c) => (
                  <div key={c.id} className="flex items-center gap-2 text-xs">
                    <span className="flex-1 truncate" title={c.id}>{c.title}</span>
                    <Badge variant="outline" className={`border-current text-xs ${SEV_TONE[c.severity.toLowerCase()] ?? 'text-foreground'}`}>{c.severity.toLowerCase()}</Badge>
                    <Badge variant="secondary" className="text-xs">×{c.count}</Badge>
                  </div>
                ))}
              </>
            )}
          </CardContent>
        </Card>
      </div>

      {/* ── Network & process activity (Tetragon eBPF) ── */}
      <Card>
        <CardHeader>
          <CardTitle className="text-base flex items-center gap-2">
            <Network size={16} className="text-primary" /> {t('sec.tetragon')}
          </CardTitle>
        </CardHeader>
        <CardContent className="space-y-4">
          <LiveStates state={tetraState} emptyLabel={t('sec.tetraEmpty')} />
          {tetra && (
            <>
              <div className="flex flex-wrap gap-2 text-xs">
                <Badge variant="outline" className="border-current text-accent">{t('sec.netConnects', { n: tetra.network.toLocaleString(locale) })}</Badge>
                <Badge variant="outline" className="border-current text-foreground">{t('sec.procExec', { n: tetra.exec.toLocaleString(locale) })}</Badge>
                <Badge variant="outline" className="border-current text-muted-foreground">{t('sec.procExit', { n: tetra.exit.toLocaleString(locale) })}</Badge>
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                <div className="space-y-1">
                  <div className="text-xs text-muted-foreground uppercase tracking-wide">{t('sec.topNet')}</div>
                  {tetra.topNetwork.length === 0 ? (
                    <p className="text-xs text-muted-foreground">{t('sec.noNet')}</p>
                  ) : (
                    tetra.topNetwork.map((n) => (
                      <div key={`${n.workload}-${n.namespace}`} className="flex items-center gap-2 text-xs">
                        <span className="flex-1 truncate">{n.namespace}/{n.workload}</span>
                        <Badge variant="secondary" className="text-xs">{n.count}</Badge>
                      </div>
                    ))
                  )}
                </div>
                <div className="space-y-1">
                  <div className="text-xs text-muted-foreground uppercase tracking-wide">{t('sec.topExec')}</div>
                  {tetra.topExec.map((e) => (
                    <div key={`${e.binary}-${e.workload}`} className="flex items-center gap-2 text-xs font-mono">
                      <span className="flex-1 truncate">{e.binary}</span>
                      <span className="text-muted-foreground truncate max-w-[8rem]">{e.workload}</span>
                      <Badge variant="secondary" className="text-xs">{e.count}</Badge>
                    </div>
                  ))}
                </div>
              </div>
            </>
          )}
        </CardContent>
      </Card>
    </div>
  )
}

/** Targets rendered per group: the filter reaches the others by name. */
const TARGETS_SHOWN = 50

function GroupList({ groups }: { groups: SecurityGroup[] }) {
  const { t } = useI18n()
  const { rows, filter, more } = useListWindow(groups, {
    label: 'sec.filter',
    text: (g) => [g.rule, g.namespace, g.user, g.impersonated, ...g.targets, ...g.nodes],
  })
  return (
    <div className="space-y-2">
      {filter}
      {rows.map((g) => (
        <GroupRow key={g.key} g={g} />
      ))}
      {rows.length === 0 && <p className="text-xs text-muted-foreground">{t('sec.filterNone')}</p>}
      {more}
    </div>
  )
}

function GroupRow({ g }: { g: SecurityGroup }) {
  const { t, tn, locale } = useI18n()
  const tone = TONE[g.priority.toLowerCase()] ?? 'text-foreground'
  const when = (at: SeenAt) =>
    at === 'before' ? t('sec.before', { h: SEEN_WINDOW_HOURS }) : new Date(at).toLocaleString(locale, { dateStyle: 'short', timeStyle: 'short' })
  const actor = (user: string) => {
    const a = actorOf(user)
    if (a.kind === 'unknown') return t('sec.actor.unknown')
    return a.kind === 'user' ? a.name : t(`sec.actor.${a.kind}`, { name: a.name })
  }
  const where = g.source === 'k8s_audit'
    ? g.namespace
    : g.namespace || g.workload ? `${g.namespace || '?'}/${g.workload || '?'}` : t('sec.noWorkload')
  const list = (names: string[]) =>
    names.slice(0, TARGETS_SHOWN).join(', ') + (names.length > TARGETS_SHOWN ? ` ${t('sec.andMore', { n: names.length - TARGETS_SHOWN })}` : '')
  return (
    <div className="space-y-1 rounded border border-border bg-secondary/30 px-3 py-2 text-xs">
      <div className="flex flex-wrap items-center gap-2">
        <Warning size={14} className={tone} />
        <span className="font-mono font-bold flex-1 min-w-[12rem]">{g.rule}</span>
        <Badge variant="outline" className={`text-xs border-current ${tone}`}>{g.priority}</Badge>
        <span className="text-muted-foreground">{g.source}</span>
        <span className="font-mono text-muted-foreground break-all">{where}</span>
        <Badge variant="secondary" className="text-xs">×{g.count.toLocaleString(locale)}</Badge>
      </div>
      {g.source === 'k8s_audit' && (
        <p className="break-all">
          {t('sec.by')}{' '}
          {g.impersonated ? t('sec.actor.through', { person: actor(g.impersonated), via: actor(g.user) }) : actor(g.user)}
        </p>
      )}
      {g.firstSeen !== undefined && g.lastSeen !== undefined && (
        <p className="text-muted-foreground">{t('sec.seen', { first: when(g.firstSeen), last: when(g.lastSeen) })}</p>
      )}
      {g.expected && (
        <p className="text-muted-foreground">
          {t('sec.foldedBecause', {
            // A shipped reason is a message key; a site's own text comes back as it is.
            reason: t(g.expected.reason as MessageKey),
            match: [...g.expected.namespaces, ...g.expected.users].join(', '),
          })}
        </p>
      )}
      {(g.targets.length > 0 || g.nodes.length > 0) && (
        <details className="text-muted-foreground">
          <summary className="cursor-pointer">
            {[g.targets.length > 0 && tn('sec.targets', g.targets.length), g.nodes.length > 0 && tn('sec.nodes', g.nodes.length)]
              .filter(Boolean)
              .join(' · ')}
          </summary>
          {g.targets.length > 0 && <p className="font-mono break-all">{list(g.targets)}</p>}
          {g.nodes.length > 0 && <p className="font-mono break-all">{list(g.nodes)}</p>}
        </details>
      )}
    </div>
  )
}

function SevRow({ s, suffix }: { s: { critical: number; high: number; medium: number; low: number }; suffix: string }) {
  const { t } = useI18n()
  return (
    <div className="flex flex-wrap items-center gap-2">
      {(['critical', 'high', 'medium', 'low'] as const).map((k) => (
        <Badge key={k} variant="outline" className={`text-xs border-current ${SEV_TONE[k]}`}>
          {s[k]} {t(SEV_LABEL[k])}
        </Badge>
      ))}
      <span className="text-xs text-muted-foreground">{suffix}</span>
    </div>
  )
}
