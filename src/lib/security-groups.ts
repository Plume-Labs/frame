/**
 * Falco's counters, made readable: identical detections in one group, expected
 * platform activity set apart with its reason, and who acted when the source says.
 */
import type { ExpectedActivity } from './hearthrack-config'

export const FALCO_METRIC = 'falcosecurity_falcosidekick_falco_events_total'

/** One Falcosidekick counter: a rule on one workload (syscalls) or by one actor (audit). */
export interface SecurityEvent {
  rule: string
  priority: string // warning | error | critical | notice | …
  priorityRank: number // index in PRIORITIES; lower = worse
  node: string
  namespace: string
  /** The pod, or for an audit event the object acted on. */
  target: string
  source: string // syscall | k8s_audit | …
  /** The authenticated identity of an audit event; undefined when Falcosidekick does not export it. */
  user?: string
  /** The person `user` acted for, when it impersonated one (the console does). */
  impersonated: string
  count: number
}

export interface SecurityStatus {
  events: SecurityEvent[]
  total: number
  /** When Falcosidekick started, in ms: its counters begin there. */
  since?: number
  /** False when there are audit detections and none says who acted. */
  actorReported: boolean
}

const AUDIT = 'k8s_audit'
/**
 * Worst first. Ranked by name: the numeric `priority` label is Falcosidekick's own
 * scale, which runs the other way (1 = debug … 8 = emergency).
 */
const PRIORITIES = ['emergency', 'alert', 'critical', 'error', 'warning', 'notice', 'informational', 'debug']
const CRITICAL = PRIORITIES.indexOf('critical')
const INFORMATIONAL = PRIORITIES.indexOf('informational')
/** Falco prints a field it could not fill as <NA>. */
const known = (v: string | undefined) => (v === undefined || v === '<NA>' ? '' : v)

export function eventFromLabels(l: Record<string, string>, count: number): SecurityEvent {
  const rank = PRIORITIES.indexOf((l.priority_raw ?? '').toLowerCase())
  return {
    rule: l.rule ?? '',
    priority: l.priority_raw || l.priority || '',
    // An unreadable priority ranks as critical: never quieter than it may be.
    priorityRank: rank === -1 ? CRITICAL : rank,
    node: known(l.hostname),
    namespace: known(l.k8s_ns_name) || known(l.ka_target_namespace),
    target: known(l.k8s_pod_name) || known(l.ka_target_name),
    source: l.source ?? '',
    user: l.ka_user_name === undefined ? undefined : known(l.ka_user_name),
    impersonated: known(l.ka_impuser_name),
    count,
  }
}

/** Falcosidekick's `/metrics` page. */
export function parseFalcoMetrics(text: string): SecurityStatus {
  const events: SecurityEvent[] = []
  let total = 0
  for (const [, body, value] of text.matchAll(new RegExp(`^${FALCO_METRIC}\\{(.*)\\}\\s+([0-9.e+-]+)`, 'gm'))) {
    const labels: Record<string, string> = {}
    for (const [, k, v] of body.matchAll(/(\w+)="((?:[^"\\]|\\.)*)"/g)) labels[k] = v.replace(/\\(["\\])/g, '$1')
    const e = eventFromLabels(labels, Number(value))
    events.push(e)
    total += e.count
  }
  const start = Number(text.match(/^process_start_time_seconds\s+([0-9.e+-]+)/m)?.[1])
  const audit = events.filter((e) => e.source === AUDIT)
  return {
    events,
    total,
    since: start > 0 ? start * 1000 : undefined,
    actorReported: audit.length === 0 || audit.some((e) => e.user !== undefined),
  }
}

/** Credential theft, container escape and takeover: no classification folds these. */
const NEVER_FOLDED =
  /escape|credential|private key|password|sensitive|directory traversal|secret get|ptrace attached|kernel module|fileless|debugfs|cluster-admin|wildcard|anonymous|netcat|clear log/i

/**
 * Ways to take a node or the cluster that a platform also uses: foldable, like a
 * critical detection, only by an entry with no wildcard.
 */
const EXACT_ONLY = /privileged|host(pid|ipc|network)|system clusterrole|administrative access|disallowed|untrusted node|pod exec|all k8s audit/i

/** `*` stands for any run of characters; everything else is literal. */
function globMatch(pattern: string, value: string): boolean {
  return new RegExp(`^${pattern.replace(/[.+?^${}()|[\]\\]/g, '\\$&').replace(/\*+/g, '.*')}$`).test(value)
}

/** The first entry that explains this detection, if folding it is allowed at all. */
export function expectedBy(e: SecurityEvent, entries: readonly ExpectedActivity[]): ExpectedActivity | undefined {
  // An impersonated request is never expected: `user` is then not who asked, and the
  // name asked for is whatever the caller wrote.
  if (NEVER_FOLDED.test(e.rule) || e.impersonated) return undefined
  // These fold only on names written out in full, rule and place alike: a wildcard
  // would fold them in namespaces nobody has thought about.
  const exact = e.priorityRank <= CRITICAL || EXACT_ONLY.test(e.rule)
  const matches = (p: string, value: string) => (exact ? p === value : globMatch(p, value))
  return entries.find(
    (x) =>
      (x.rules.includes(e.rule) || (x.rules.includes('*') && !exact)) &&
      (x.namespaces.length > 0 || x.users.length > 0) &&
      (x.namespaces.length === 0 || x.namespaces.some((p) => matches(p, e.namespace))) &&
      (x.users.length === 0 || x.users.some((p) => matches(p, e.user ?? ''))),
  )
}

/**
 * The workload behind a generated pod name: hashes and numbers become `*`, and
 * trailing ones go. `runner-7x2kd-job-4bzqp` and its siblings read `runner-*-job`.
 * shortcut: read from the name, since Falco's counters carry no owner; switch to the
 * owner if Falcosidekick exports one.
 */
export function workloadOfPod(pod: string): string {
  const parts = pod
    .split('-')
    .map((p, i) => (i > 0 && /^(\d+|[bcdfghjklmnpqrstvwxz2456789]{5}|(?=.*\d)[a-z0-9]{8,10})$/.test(p) ? '*' : p))
  while (parts.length > 1 && parts[parts.length - 1] === '*') parts.pop()
  return parts.join('-')
}

export type SecurityBucket = 'attention' | 'info' | 'expected'
/** A time in ms, or `before` when it is older than the window Prometheus was asked about. */
export type SeenAt = number | 'before'

export interface SecurityGroup {
  key: string
  bucket: SecurityBucket
  /** The entry that folded it, for `expected` only. */
  expected?: ExpectedActivity
  rule: string
  priority: string
  priorityRank: number
  source: string
  namespace: string
  /** Empty for an audit event, which is grouped by who acted. */
  workload: string
  user: string
  impersonated: string
  count: number
  targets: string[]
  nodes: string[]
  firstSeen?: SeenAt
  lastSeen?: SeenAt
}

function groupKey(e: SecurityEvent, entry: ExpectedActivity | undefined, entries: readonly ExpectedActivity[]): string {
  return JSON.stringify([
    e.rule,
    e.priorityRank,
    e.source,
    e.namespace,
    e.source === AUDIT ? '' : workloadOfPod(e.target),
    e.user ?? '',
    e.impersonated,
    // Classified before grouping: a group is never half folded.
    entry ? entries.indexOf(entry) : -1,
  ])
}

export const SEEN_WINDOW_HOURS = 24
const SEEN_STEP_MINUTES = 5

const SEEN_LABELS =
  'rule,priority,priority_raw,source,k8s_ns_name,k8s_pod_name,ka_user_name,ka_impuser_name,ka_target_namespace,ka_target_name'
const RANGE = `[${SEEN_WINDOW_HOURS}h:${SEEN_STEP_MINUTES}m]`
const APPEARED = `min_over_time(timestamp(${FALCO_METRIC})${RANGE})`

/**
 * The counters carry no time, so Prometheus' history of them gives it, to within a
 * step or two. A series appearing is itself an event: `changes()` alone would miss it.
 * `changes()` looks back two steps: over one, an increase between the last sample of a
 * step and the first of the next is in neither window.
 */
export const SEEN_QUERIES = {
  first: `min by (${SEEN_LABELS}) (${APPEARED})`,
  last:
    `max by (${SEEN_LABELS}) (max_over_time((timestamp(${FALCO_METRIC}) and ` +
    `changes(${FALCO_METRIC}[${2 * SEEN_STEP_MINUTES}m]) > 0)${RANGE}) or ${APPEARED})`,
}

type Sample = { labels: Record<string, string>; value: number }
export interface SecurityTimes {
  first?: Sample[]
  last?: Sample[]
  /** When Prometheus was asked, in ms. */
  at: number
}

export function groupDetections(
  events: readonly SecurityEvent[],
  entries: readonly ExpectedActivity[],
  times?: SecurityTimes | null,
): SecurityGroup[] {
  const seen = (samples: Sample[] | undefined, pick: (a: number, b: number) => number) => {
    const out = new Map<string, number>()
    for (const s of samples ?? []) {
      if (!Number.isFinite(s.value)) continue
      const e = eventFromLabels(s.labels, 0)
      const key = groupKey(e, expectedBy(e, entries), entries)
      const had = out.get(key)
      out.set(key, had === undefined ? s.value : pick(had, s.value))
    }
    return out
  }
  const first = seen(times?.first, Math.min)
  const last = seen(times?.last, Math.max)
  // Two steps of margin: a series older than the window is first read just inside it.
  const edge = (times?.at ?? 0) / 1000 - SEEN_WINDOW_HOURS * 3600 + 2 * SEEN_STEP_MINUTES * 60
  const seenAt = (s: number | undefined): SeenAt | undefined => (s === undefined ? undefined : s <= edge ? 'before' : s * 1000)

  const groups = new Map<string, SecurityGroup & { targetSet: Set<string>; nodeSet: Set<string> }>()
  for (const e of events) {
    const entry = expectedBy(e, entries)
    const key = groupKey(e, entry, entries)
    let g = groups.get(key)
    if (!g) {
      g = {
        key,
        bucket: entry ? 'expected' : e.priorityRank >= INFORMATIONAL && !NEVER_FOLDED.test(e.rule) && !e.impersonated ? 'info' : 'attention',
        expected: entry,
        rule: e.rule,
        priority: e.priority,
        priorityRank: e.priorityRank,
        source: e.source,
        namespace: e.namespace,
        workload: e.source === AUDIT ? '' : workloadOfPod(e.target),
        user: e.user ?? '',
        impersonated: e.impersonated,
        count: 0,
        targets: [],
        nodes: [],
        firstSeen: seenAt(first.get(key)),
        lastSeen: seenAt(last.get(key)),
        targetSet: new Set(),
        nodeSet: new Set(),
      }
      groups.set(key, g)
    }
    g.count += e.count
    if (e.target) g.targetSet.add(e.target)
    // An audit event's host is the receiver's, not where anything happened.
    if (e.node && e.source !== AUDIT) g.nodeSet.add(e.node)
  }
  return [...groups.values()]
    .map(({ targetSet, nodeSet, ...g }) => ({ ...g, targets: [...targetSet].sort(), nodes: [...nodeSet].sort() }))
    .sort((a, b) => a.priorityRank - b.priorityRank || b.count - a.count)
}

export type Actor =
  | { kind: 'unknown' }
  /** The cluster's own admin certificate: the audit log cannot tell who held it. */
  | { kind: 'sharedAdmin'; name: string }
  | { kind: 'serviceAccount'; name: string }
  | { kind: 'user'; name: string }

/** Certificate names k3s, kubeadm and RKE give the admin kubeconfig they generate. */
const SHARED_ADMINS = ['system:admin', 'kubernetes-admin', 'kubernetes-super-admin', 'kube-admin']

export function actorOf(user: string): Actor {
  if (!user) return { kind: 'unknown' }
  if (SHARED_ADMINS.includes(user)) return { kind: 'sharedAdmin', name: user }
  const sa = user.match(/^system:serviceaccount:([^:]+):(.+)$/)
  return sa ? { kind: 'serviceAccount', name: `${sa[1]}/${sa[2]}` } : { kind: 'user', name: user }
}
