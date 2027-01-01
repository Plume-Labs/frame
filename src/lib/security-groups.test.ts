import { describe, expect, it } from 'vitest'
import { DEFAULT_EXPECTED, type ExpectedActivity } from './hearthrack-config'
import {
  actorOf,
  eventFromLabels,
  expectedBy,
  FALCO_METRIC,
  groupDetections,
  parseFalcoMetrics,
  SEEN_WINDOW_HOURS,
  workloadOfPod,
} from './security-groups'

const DROP = 'Drop and execute new binary in container'
const EXEC = 'Attach/Exec Pod'
// What a site adds for its own bench: the shipped list folds no critical detection.
const site: ExpectedActivity[] = [{ rules: [DROP], namespaces: ['bench'], users: [], reason: 'our bench' }]

// The names and numbers Falcosidekick emits (types/priority.go): the number rises with severity.
const NUMBER: Record<string, string> = { informational: '2', notice: '3', warning: '4', error: '5', critical: '6' }
const labels = ({ priority_raw = 'warning', ...l }: Record<string, string>) => ({ priority: NUMBER[priority_raw], priority_raw, source: 'syscall', hostname: 'node-a', k8s_ns_name: '', k8s_pod_name: '', ...l })
const line = (l: Record<string, string>, n: number) =>
  `${FALCO_METRIC}{${Object.entries(labels(l)).map(([k, v]) => `${k}="${v}"`).join(',')}} ${n}`
const drop = (ns: string, pod: string) => ({ rule: DROP, priority_raw: 'critical', k8s_ns_name: ns, k8s_pod_name: pod })
const audit = (rule: string, user?: string, extra: Record<string, string> = {}) => ({
  rule, priority_raw: 'notice', source: 'k8s_audit', ...(user === undefined ? {} : { ka_user_name: user }), ...extra,
})

describe('parseFalcoMetrics', () => {
  it('reads labels holding quotes and braces, and when the counters began', () => {
    const s = parseFalcoMetrics(
      [line({ rule: 'R', ka_user_name: 'a}\\"b', source: 'k8s_audit' }, 3), 'process_start_time_seconds 1.7e+09', 'other_total{rule="R"} 9'].join('\n'),
    )
    expect(s.total).toBe(3)
    expect(s.events[0].user).toBe('a}"b')
    expect(s.since).toBe(1.7e12)
  })

  it('tells a source that never names the actor from one that does', () => {
    expect(parseFalcoMetrics(line(audit(EXEC), 1)).actorReported).toBe(false)
    expect(parseFalcoMetrics(line(audit(EXEC, 'alice'), 1)).actorReported).toBe(true)
    expect(parseFalcoMetrics(line({ rule: 'R' }, 1)).actorReported).toBe(true)
  })
})

describe('groupDetections', () => {
  const text = [
    line(drop('bench', 'load-7x2kd'), 300),
    line(drop('bench', 'load-4bzqp'), 225),
    line(drop('shop', 'web-6d4cf56db6-x7k2p'), 1),
    line({ rule: 'Read sensitive file untrusted', k8s_ns_name: 'bench', k8s_pod_name: 'load-7x2kd' }, 2),
    line(audit(EXEC, 'system:admin', { ka_target_namespace: 'shop', ka_target_name: 'web-1' }), 40),
    line(audit(EXEC, 'system:admin', { ka_target_namespace: 'shop', ka_target_name: 'web-2' }), 2),
    line(audit(EXEC, 'system:serviceaccount:shop:deployer', { ka_target_namespace: 'shop', ka_target_name: 'web-1' }), 5),
    line({ ...audit('K8s ConfigMap Created', 'alice'), priority_raw: 'informational' }, 7),
  ].join('\n')
  const { events, total } = parseFalcoMetrics(text)
  const groups = groupDetections(events, site)

  it('loses no event, whatever is folded', () => {
    for (const entries of [site, []]) {
      expect(groupDetections(events, entries).reduce((n, g) => n + g.count, 0)).toBe(total)
    }
  })

  it('folds the pods of one workload together, with the entry that explains them', () => {
    const [g, ...rest] = groups.filter((x) => x.bucket === 'expected')
    expect(rest).toEqual([])
    expect(g).toMatchObject({ rule: DROP, namespace: 'bench', workload: 'load', count: 525, targets: ['load-4bzqp', 'load-7x2kd'] })
    expect(g.expected?.reason).toBeTruthy()
  })

  it('keeps the same critical rule elsewhere, and theft in an expected namespace, to look at', () => {
    const rules = groups.filter((g) => g.bucket === 'attention').map((g) => `${g.rule} ${g.namespace}`)
    expect(rules).toContain(`${DROP} shop`)
    expect(rules).toContain('Read sensitive file untrusted bench')
  })

  it('puts the worst first, and only what Falco rates informational out of the way', () => {
    expect(groups[0].priority).toBe('critical')
    expect(groups.filter((g) => g.bucket === 'info').map((g) => g.priority)).toEqual(['informational'])
  })

  it('separates audit events by who acted, not by target', () => {
    const execs = groups.filter((g) => g.rule === EXEC)
    expect(execs.map((g) => [g.user, g.count, g.targets.length])).toEqual([
      ['system:admin', 42, 2],
      ['system:serviceaccount:shop:deployer', 5, 1],
    ])
  })

  it('dates a group from its earliest and latest series, and says when that is older than the window', () => {
    const at = 1_800_000_000_000
    const now = at / 1000
    const old = now - SEEN_WINDOW_HOURS * 3600 + 60
    const sample = (pod: string, value: number) => ({ labels: labels(drop('bench', pod)), value })
    const one = (first: number[], last: number[]) =>
      groupDetections(events, site, {
        at,
        first: first.map((v, i) => sample(['load-7x2kd', 'load-4bzqp'][i], v)),
        last: last.map((v, i) => sample(['load-7x2kd', 'load-4bzqp'][i], v)),
      }).find((g) => g.namespace === 'bench' && g.rule === DROP)!
    expect(one([now - 7200, now - 3600], [now - 60, now - 600])).toMatchObject({ firstSeen: at - 7_200_000, lastSeen: at - 60_000 })
    expect(one([old, now - 3600], [old, now - 600])).toMatchObject({ firstSeen: 'before', lastSeen: at - 600_000 })
    expect(one([], []).firstSeen).toBeUndefined()
  })
})

describe('expectedBy', () => {
  const wide: ExpectedActivity[] = [{ rules: ['*'], namespaces: ['ci'], users: [], reason: 'x' }]
  const event = (rule: string, priority_raw: string) => eventFromLabels(labels({ rule, priority_raw, k8s_ns_name: 'ci' }), 1)

  it('never folds a critical detection through a rule wildcard', () => {
    expect(expectedBy(event('Some rule', 'error'), wide)).toBe(wide[0])
    expect(expectedBy(event('Some rule', 'critical'), wide)).toBeUndefined()
  })

  it('folds a critical detection on an exact namespace only', () => {
    const on = (ns: string): ExpectedActivity[] => [{ rules: ['Some rule'], namespaces: [ns], users: [], reason: 'x' }]
    expect(expectedBy(event('Some rule', 'critical'), on('ci'))).toBeDefined()
    expect(expectedBy(event('Some rule', 'critical'), on('c*'))).toBeUndefined()
    expect(expectedBy(event('Some rule', 'error'), on('c*'))).toBeDefined()
    // A priority it cannot read is treated as critical.
    expect(expectedBy(event('Some rule', 'unheard-of'), on('c*'))).toBeUndefined()
  })

  it('never folds theft, escape or takeover, even when an entry names the rule', () => {
    for (const rule of [
      'Read sensitive file untrusted', 'Search Private Keys or Passwords', 'Find AWS Credentials',
      'Detect release_agent File Container Escapes', 'Linux Kernel Module Injection Detected',
      'Fileless execution via memfd_create', 'Attach to cluster-admin Role', 'K8s Secret Get Successfully',
    ]) {
      expect(expectedBy(event(rule, 'informational'), [{ rules: [rule], namespaces: ['ci'], users: [], reason: 'x' }]), rule).toBeUndefined()
    }
  })

  it('needs every list of an entry to match, and the whole name', () => {
    const both: ExpectedActivity[] = [{ rules: [EXEC], namespaces: ['ci'], users: ['system:serviceaccount:ci:*'], reason: 'x' }]
    const e = (ns: string, user?: string) => eventFromLabels(labels(audit(EXEC, user, { ka_target_namespace: ns })), 1)
    expect(expectedBy(e('ci', 'system:serviceaccount:ci:bot'), both)).toBeDefined()
    expect(expectedBy(e('shop', 'system:serviceaccount:ci:bot'), both)).toBeUndefined()
    expect(expectedBy(e('ci', 'alice'), both)).toBeUndefined()
    expect(expectedBy(e('ci'), both)).toBeUndefined()
    expect(expectedBy(e('ci-other', 'system:serviceaccount:ci:bot'), both)).toBeUndefined()
  })

  it('never folds an impersonated request, whichever name an entry holds', () => {
    const entries: ExpectedActivity[] = ['system:serviceaccount:ui:proxy', 'system:serviceaccount:ci:bot'].map((u) => ({
      rules: [EXEC], namespaces: [], users: [u], reason: 'x',
    }))
    const e = (impersonated: string, priority_raw = 'notice') =>
      eventFromLabels(labels({ ...audit(EXEC, 'system:serviceaccount:ui:proxy', { ka_impuser_name: impersonated }), priority_raw }), 1)
    expect(expectedBy(e(''), entries)).toBeDefined()
    expect(expectedBy(e('system:serviceaccount:ci:bot'), entries)).toBeUndefined()
    expect(groupDetections([e('system:serviceaccount:ci:bot', 'informational')], entries)[0].bucket).toBe('attention')
  })

  it('folds takeover paths a platform also uses on exact names only', () => {
    for (const rule of ['Create Privileged Pod', 'Create HostPid Pod', 'System ClusterRole Modified/Deleted', 'Full K8s Administrative Access']) {
      const e = eventFromLabels(labels(audit(rule, 'system:serviceaccount:ci:bot', { ka_target_namespace: 'ci' })), 1)
      const on = (rules: string[], namespaces: string[], users: string[]) => expectedBy(e, [{ rules, namespaces, users, reason: 'x' }])
      expect(on(['*'], ['ci'], []), rule).toBeUndefined()
      expect(on([rule], ['c*'], []), rule).toBeUndefined()
      expect(on([rule], [], ['system:serviceaccount:ci:*']), rule).toBeUndefined()
      expect(on([rule], ['ci'], ['system:serviceaccount:ci:bot']), rule).toBeDefined()
    }
  })

  it('ships no entry that folds a critical upstream rule, in any namespace it names', () => {
    const upstream = [DROP, 'Detect release_agent File Container Escapes', 'Fileless execution via memfd_create']
    for (const ns of [...DEFAULT_EXPECTED.flatMap((x) => x.namespaces), 'bench', 'gpu-operator']) {
      for (const rule of upstream) {
        const e = eventFromLabels(labels({ rule, priority_raw: 'critical', k8s_ns_name: ns }), 1)
        expect(expectedBy(e, DEFAULT_EXPECTED), `${rule} in ${ns}`).toBeUndefined()
      }
    }
  })
})

describe('workloadOfPod', () => {
  it('drops what a controller generated and keeps the name', () => {
    for (const [pod, want] of [
      ['web-6d4cf56db6-x7k2p', 'web'],
      ['db-0', 'db'],
      ['nightly-29034560-abcde', 'nightly-*-abcde'], // vowels: not a generated suffix
      ['set-7x2kd-runner-4bzqp', 'set-*-runner'],
      ['12-34', '12'],
      ['', ''],
    ]) expect(workloadOfPod(pod)).toBe(want)
  })
})

describe('actorOf', () => {
  it('does not pass a shared certificate off as a person', () => {
    expect(actorOf('system:admin').kind).toBe('sharedAdmin')
    expect(actorOf('system:serviceaccount:ci:bot')).toEqual({ kind: 'serviceAccount', name: 'ci/bot' })
    expect(actorOf('alice')).toEqual({ kind: 'user', name: 'alice' })
    expect(actorOf('').kind).toBe('unknown')
  })
})
