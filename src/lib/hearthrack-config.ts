/**
 * Runtime configuration for every cluster component the UI reaches into.
 *
 * Hearthrack talks to a dozen third-party tools (Ceph, Prometheus, DCGM, Falco…) by
 * finding their pods and proxying to a port. Where those pods live, how they
 * are labelled, and which port they answer on differ per cluster, and used to
 * be compiled in — so running Hearthrack anywhere but the cluster it was built for
 * meant editing the SDK and rebuilding the image.
 *
 * This moves all of it into a ConfigMap the UI reads at boot and writes from
 * the Settings screen. Compiled values remain as defaults, so a fresh install
 * works with no ConfigMap at all, and a stored config that predates a new
 * integration still boots — the stored object is merged *over* the defaults
 * rather than replacing them.
 */

/** One component addressed by locating its pod and proxying to a port. */
export interface Integration {
  namespace: string
  /** Label selector in plain form (`app=foo`), URL-encoded at the call site. */
  selector: string
  /** Port to proxy to. Omitted for components read via their own API. */
  port?: number
  /**
   * The Deployment the Inference panel restarts, stops and starts, for the
   * model-server integrations only (`llamacpp`, `llamacppVision`, `tei`, `whisper`,
   * `piper`).
   *
   * Restart and scale address a Deployment by name, while everything above
   * finds pods by selector. Left empty, the panel uses the one Deployment in
   * `namespace` whose `matchLabels` equal `selector`, and offers no button
   * when there is none or more than one (src/lib/inference-services.ts).
   */
  deployment?: string
}

/** One extra application shown on the Updates screen. */
export interface UpdateApp {
  /** Label shown on the screen. */
  name: string
  /** Namespace its workloads run in. */
  namespace: string
  /** Same placeholders as `updates.prepareCommands`; `{sha}` is the target version or commit. */
  prepareCommands: string
  /** https link to its GitOps repository; optional. */
  gitopsUrl: string
}

export const UPDATE_APPS_MAX = 8

export function isAppName(v: string): boolean {
  return /^[\p{L}\p{N} ._-]{1,40}$/u.test(v.trim())
}

export function isAppNamespace(v: string): boolean {
  return v !== 'hearthrack-system' && /^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$/.test(v)
}

/** An app the loader keeps: usable name, namespace and steps; a bad link is dropped, not fatal. */
export function sanitizeUpdateApps(v: unknown): UpdateApp[] {
  if (!Array.isArray(v)) return []
  const seen = new Set<string>()
  const out: UpdateApp[] = []
  for (const a of v) {
    if (out.length >= UPDATE_APPS_MAX || typeof a !== 'object' || a === null) continue
    const r = a as Record<string, unknown>
    const name = typeof r.name === 'string' ? r.name.trim() : ''
    const namespace = typeof r.namespace === 'string' ? r.namespace : ''
    const prepareCommands = typeof r.prepareCommands === 'string' ? r.prepareCommands : ''
    const gitopsUrl = typeof r.gitopsUrl === 'string' && isGitopsUrl(r.gitopsUrl) ? r.gitopsUrl.trim() : ''
    if (!isAppName(name) || !isAppNamespace(namespace) || !isPrepareCommands(prepareCommands) || seen.has(namespace)) continue
    seen.add(namespace)
    out.push({ name, namespace, prepareCommands, gitopsUrl })
  }
  return out
}

/**
 * Activity the site expects, folded on the Security screen with its reason shown.
 * Every non-empty list must match. `*` is a wildcard in namespaces and users; a rule
 * is an exact Falco rule name, or `*`. Wildcards never apply to critical detections.
 */
export interface ExpectedActivity {
  rules: string[]
  namespaces: string[]
  /** Kubernetes identities (`system:serviceaccount:ns:name`), for audit detections. */
  users: string[]
  /** Shown beside what it folds; the shipped ones are message keys. */
  reason: string
}

export const EXPECTED_MAX = 50

/**
 * The entries the loader keeps, trimmed. One bad value drops its whole entry: dropping
 * only the value would widen what the rest of the entry folds.
 */
export function sanitizeExpected(v: unknown): ExpectedActivity[] {
  if (!Array.isArray(v)) return []
  const list = (x: unknown, ok: (s: string) => boolean): string[] | null => {
    if (x === undefined) return []
    if (!Array.isArray(x) || !x.every((s) => typeof s === 'string')) return null
    const values = x.map((s: string) => s.trim()).filter(Boolean)
    return values.every((s) => s.length <= 253 && ok(s)) ? values : null
  }
  const out: ExpectedActivity[] = []
  for (const e of v) {
    if (out.length >= EXPECTED_MAX || typeof e !== 'object' || e === null) continue
    const r = e as Record<string, unknown>
    const rules = list(r.rules, (s) => s === '*' || !s.includes('*'))
    // Never a bare wildcard: an entry must say where, or who.
    const namespaces = list(r.namespaces, (s) => /^[-a-z0-9*]{1,63}$/.test(s) && /[a-z0-9]/.test(s))
    const users = list(r.users, (s) => /[^*:]/.test(s))
    const reason = typeof r.reason === 'string' ? r.reason.trim() : ''
    if (!rules?.length || !namespaces || !users || namespaces.length + users.length === 0) continue
    if (reason === '' || reason.length > 200) continue
    out.push({ rules, namespaces, users, reason })
  }
  return out
}

export interface HearthrackConfig {
  /** Namespace holding the Hearthrack CRs (HearthJob, HearthNode, SchedulingPolicy…). */
  hearthrackNamespace: string
  /**
   * Namespace `hearthrack-uiproxy` records HearthTasks into — its `TASK_NAMESPACE`
   * environment variable, defaulted to `hearthrack-system` in
   * `cmd/uiproxy/main.go` and set explicitly in
   * `deploy/kubernetes/base/deployment.yaml`.
   *
   * Separate from `hearthrackNamespace` because it is a different decision made by
   * a different component: the Hearthrack CRs live wherever an operator puts them,
   * while the task trail lives wherever the proxy was told to write it. They
   * were the same value here, and were not on the cluster, so the Tasks screen
   * listed an empty collection with no error from the day it shipped.
   */
  taskNamespace: string
  integrations: {
    cephOsd: Integration
    cephMon: Integration
    alluxio: Integration
    nodeExporter: Integration
    dcgm: Integration
    llamacpp: Integration
    /** The llama.cpp server behind image understanding, separate from chat. */
    llamacppVision: Integration
    tei: Integration
    whisper: Integration
    piper: Integration
    tetragon: Integration
    prometheus: Integration
    alertmanager: Integration
    /**
     * Ephemeral sandbox pods an integrated application launches (coding
     * agents, notebooks…), summarised on the Jobs screen. Cluster-wide when the
     * namespace is empty. Set the selector to the label your application puts
     * on its sandbox pods.
     */
    sandboxPods: Integration
  }
  /** Components addressed through their own API group, so only a namespace applies. */
  namespaces: {
    ceph: string
    velero: string
    argo: string
    /** Where Volcano queue open/close Commands are created. */
    volcanoCommands: string
    /** Where models are added: set aside for them, and nobody else's. */
    models: string
  }
  network: {
    /**
     * Cluster network interfaces (overlay, pod bridge…) the Network screen
     * lists; empty lists every one found. Bonds and physical ports are found
     * on each node and always listed.
     */
    devices: string[]
  }
  burstBuffer: {
    /** Filesystem mountpoint reported as the scratch tier. */
    mount: string
  }
  workloads: {
    /**
     * Namespaces, beyond the ones Hearthrack's own manifests grant, where the
     * Workloads screen offers restart, scale and the manifest editor. List a
     * namespace here only once your site has given it the same
     * `cluster-control-workload-operator`/`-admin` RoleBindings and baseline
     * Pod Security that `deploy/kubernetes/base/rbac-workload-operator.yaml`
     * gives `default` and `inference` — otherwise every button returns 403.
     */
    extraOperableNamespaces: string[]
  }
  updates: {
    /**
     * https link to where this site's GitOps repository keeps the Hearthrack
     * manifests. Shown on the Updates screen; empty hides the "prepare an
     * update" card. Never a token: the console only links, it does not push.
     */
    gitopsUrl: string
    /**
     * The shell steps this site runs to prepare an update, as text the Updates
     * screen fills in and offers to copy. `{sha}` is the target commit,
     * `{current}` the version running now. Empty hides the card.
     */
    prepareCommands: string
    /**
     * Other applications on this cluster whose versions the Updates screen
     * lists and prepares an update for (for instance the platform's own
     * workloads), each read from its own namespace. Hearthrack itself is always
     * `hearthrack-system` and is configured by the two fields above.
     */
    apps: UpdateApp[]
  }
  storage: {
    /**
     * Minutes an OSD must run without a restart before its restarts are
     * forgotten; until then it is shown "settling" (Storage screen).
     */
    osdStableAfterMinutes: number
  }
}

/** An https link without credentials. Also what the Settings form checks before saving. */
export function isGitopsUrl(v: string): boolean {
  return /^https:\/\/[^\s@]+$/.test(v.trim())
}

export const PREPARE_COMMANDS_MAX = 4000

/** Non-blank command text within the size bound. Also what the Settings form checks. */
export function isPrepareCommands(v: string): boolean {
  return v.trim() !== '' && v.length <= PREPARE_COMMANDS_MAX
}

export const DEFAULT_CONFIG: HearthrackConfig = {
  hearthrackNamespace: 'default',
  taskNamespace: 'hearthrack-system',
  integrations: {
    cephOsd: { namespace: 'rook-ceph', selector: 'app=rook-ceph-osd' },
    cephMon: { namespace: 'rook-ceph', selector: 'app=rook-ceph-mon' },
    alluxio: { namespace: 'alluxio', selector: 'app=alluxio', port: 19999 },
    nodeExporter: { namespace: 'monitoring', selector: 'app=node-exporter', port: 9100 },
    dcgm: { namespace: 'gpu-operator', selector: 'app=nvidia-dcgm-exporter', port: 9400 },
    llamacpp: { namespace: 'inference', selector: 'app=llamacpp', port: 8080 },
    llamacppVision: { namespace: 'inference', selector: 'app=llamacpp-vision', port: 8080 },
    tei: { namespace: 'inference', selector: 'app=tei', port: 80 },
    whisper: { namespace: 'inference', selector: 'app=whisper' },
    piper: { namespace: 'inference', selector: 'app=piper' },
    tetragon: { namespace: 'tetragon', selector: 'app.kubernetes.io/name=tetragon', port: 2112 },
    prometheus: { namespace: 'monitoring', selector: 'app.kubernetes.io/name=prometheus', port: 9090 },
    alertmanager: {
      namespace: 'monitoring',
      selector: 'app.kubernetes.io/name=alertmanager',
      port: 9093,
    },
    sandboxPods: { namespace: '', selector: 'app=sandbox' },
  },
  namespaces: {
    ceph: 'rook-ceph',
    velero: 'velero',
    argo: 'argo',
    volcanoCommands: 'default',
    models: 'models',
  },
  network: { devices: [] },
  burstBuffer: { mount: '/burst-buffer' },
  workloads: { extraOperableNamespaces: [] },
  updates: { gitopsUrl: '', prepareCommands: '', apps: [] },
  storage: { osdStableAfterMinutes: 60 },
}

/**
 * Shipped entries name no critical rule: folding one is for the site to decide, since a
 * namespace called `bench` proves nothing about what runs in it.
 */
export const DEFAULT_EXPECTED: ExpectedActivity[] = [
  {
    rules: ['ClusterRole With Write Privileges Created'],
    namespaces: [],
    users: ['system:serviceaccount:gpu-operator:*'],
    reason: 'sec.why.gpuRoles',
  },
  {
    rules: ['Contact K8S API Server From Container', 'Run shell untrusted'],
    namespaces: ['actions-runner-system', 'arc-runners', 'gitlab-runner', '*-runner', '*-runners'],
    users: [],
    reason: 'sec.why.ci',
  },
  {
    rules: ['Contact K8S API Server From Container'],
    namespaces: ['argocd', 'rook-ceph', 'cluster-control', 'hearthrack-system', '*-operator'],
    users: [],
    reason: 'sec.why.controllers',
  },
]

/** Where the stored config lives. Shipped by the kustomize base, so it always exists. */
export const CONFIG_NAMESPACE = 'cluster-control'
export const CONFIG_NAME = 'cluster-control-config'
const CONFIG_KEY = 'config.json'
const CONFIG_URL = `/api/v1/namespaces/${CONFIG_NAMESPACE}/configmaps/${CONFIG_NAME}`

/** How the active config was obtained — surfaced on the Settings screen. */
export type ConfigSource = 'configmap' | 'defaults'

/** Where the Security screen reads detections. */
export type DetectionSource = Required<Pick<Integration, 'namespace' | 'selector' | 'port'>>

export const DEFAULT_DETECTION_SOURCE: DetectionSource = {
  namespace: 'falco',
  selector: 'app.kubernetes.io/name=falcosidekick',
  port: 2801,
}

export function isDetectionSource(v: unknown): v is DetectionSource {
  const s = (v ?? {}) as Record<string, unknown>
  return (
    typeof s.namespace === 'string' && /^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$/.test(s.namespace) &&
    typeof s.selector === 'string' && s.selector.trim() !== '' &&
    Number.isInteger(s.port) && (s.port as number) > 0 && (s.port as number) < 65536
  )
}

/**
 * The expected activity and the source of the detections have their own ConfigMap
 * because only admins may write it (deploy/kubernetes/base/rbac.yaml): whoever edits
 * either decides what stops showing as an alert, and operators write the one above.
 */
const SECURITY_URL = `/api/v1/namespaces/${CONFIG_NAMESPACE}/configmaps/cluster-control-security`
const EXPECTED_KEY = 'expected.json'
const SOURCE_KEY = 'falcosidekick.json'

let expected: ExpectedActivity[] = DEFAULT_EXPECTED
let detections: DetectionSource = DEFAULT_DETECTION_SOURCE
let securityError: string | undefined

/** The expected activity in force: the stored list, even empty, or the shipped one. */
export function expectedActivity(): ExpectedActivity[] {
  return expected
}

export function detectionSource(): DetectionSource {
  return detections
}

/** Why a stored value could not be read; the shipped one is then in force. */
export function securityConfigError(): string | undefined {
  return securityError
}

async function loadSecurity(): Promise<void> {
  expected = DEFAULT_EXPECTED
  detections = DEFAULT_DETECTION_SOURCE
  securityError = undefined
  try {
    const res = await fetch(SECURITY_URL, { headers: authHeaders() })
    // Not there on an install older than this ConfigMap: nothing was ever saved.
    if (res.status === 404) return
    if (!res.ok) throw new Error(`${res.status} ${res.statusText}`)
    const data = ((await res.json()) as { data?: Record<string, string> }).data
    const source = data?.[SOURCE_KEY]?.trim()
    if (source) {
      const stored: unknown = JSON.parse(source)
      if (!isDetectionSource(stored)) throw new Error(`${SOURCE_KEY} needs a namespace, a selector and a port`)
      detections = { namespace: stored.namespace, selector: stored.selector.trim(), port: stored.port }
    }
    const raw = data?.[EXPECTED_KEY]?.trim()
    if (!raw) return
    const stored: unknown = JSON.parse(raw)
    if (!Array.isArray(stored)) throw new Error(`${EXPECTED_KEY} is not a list`)
    expected = sanitizeExpected(stored)
  } catch (e) {
    securityError = e instanceof Error ? e.message : String(e)
  }
}

export async function saveSecurity(next: ExpectedActivity[], from: DetectionSource): Promise<void> {
  const list = sanitizeExpected(next)
  await patchConfigMap(SECURITY_URL, {
    [EXPECTED_KEY]: JSON.stringify(list, null, 2),
    [SOURCE_KEY]: JSON.stringify(from, null, 2),
  })
  expected = list
  detections = from
  securityError = undefined
}

let active: HearthrackConfig = DEFAULT_CONFIG
let source: ConfigSource = 'defaults'
let loadError: string | undefined

/** The config in force. Safe to call before `loadConfig()` — returns the defaults. */
export function config(): HearthrackConfig {
  return active
}

export function configStatus(): { source: ConfigSource; error?: string } {
  return { source, error: loadError }
}

/** A Kubernetes object name (DNS-1123 subdomain): nothing that could leave its path segment. */
function isObjectName(s: string): boolean {
  return s.length > 0 && s.length <= 253 && /^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$/.test(s)
}

/**
 * Merge a stored (possibly partial, possibly stale) config over the defaults.
 *
 * Only keys the defaults define are taken, so a ConfigMap someone hand-edited
 * cannot inject unknown fields, and an integration added in a later release
 * still gets its default rather than coming back undefined.
 */
/**
 * The list the console used to ship as its default, saved back by every
 * Settings save since. Nobody chose it: read as "every device", so a node
 * with no eth0 does not show a permanent "absent".
 */
const OLD_DEFAULT_DEVICES = ['eth0', 'flannel.1', 'cni0']
const withoutOldDefault = (d: string[]) =>
  d.length === OLD_DEFAULT_DEVICES.length && d.every((x, i) => x === OLD_DEFAULT_DEVICES[i]) ? [] : d

function merge(stored: unknown): HearthrackConfig {
  const s = (stored ?? {}) as Partial<HearthrackConfig>
  const integrations = { ...DEFAULT_CONFIG.integrations }
  for (const key of Object.keys(DEFAULT_CONFIG.integrations) as Array<
    keyof HearthrackConfig['integrations']
  >) {
    const from = s.integrations?.[key]
    if (from) {
      const merged: Integration = { ...DEFAULT_CONFIG.integrations[key], ...from }
      // A Deployment name is written into a request path by the Inference
      // panel; anything but a valid object name is dropped back to "resolve
      // from the selector" rather than sent.
      const d = typeof merged.deployment === 'string' ? merged.deployment.trim() : ''
      if (isObjectName(d)) merged.deployment = d
      else delete merged.deployment
      integrations[key] = merged
    }
  }
  return {
    hearthrackNamespace: s.hearthrackNamespace || DEFAULT_CONFIG.hearthrackNamespace,
    taskNamespace: s.taskNamespace || DEFAULT_CONFIG.taskNamespace,
    integrations,
    namespaces: { ...DEFAULT_CONFIG.namespaces, ...(s.namespaces ?? {}) },
    network: {
      devices: Array.isArray(s.network?.devices)
        ? withoutOldDefault(s.network.devices.filter((d): d is string => typeof d === 'string' && d.trim() !== '').map((d) => d.trim()))
        : DEFAULT_CONFIG.network.devices,
    },
    burstBuffer: { mount: s.burstBuffer?.mount || DEFAULT_CONFIG.burstBuffer.mount },
    workloads: {
      // Namespace names only (DNS-1123 labels): anything else is dropped
      // rather than compared against, so a typo cannot widen the list.
      extraOperableNamespaces: Array.isArray(s.workloads?.extraOperableNamespaces)
        ? s.workloads!.extraOperableNamespaces.filter(
            (n): n is string => typeof n === 'string' && /^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$/.test(n),
          )
        : DEFAULT_CONFIG.workloads.extraOperableNamespaces,
    },
    updates: {
      // A link must be https (nothing that runs script when clicked); the
      // command text is bounded so a bad ConfigMap cannot fill the screen.
      gitopsUrl:
        typeof s.updates?.gitopsUrl === 'string' && isGitopsUrl(s.updates.gitopsUrl)
          ? s.updates.gitopsUrl.trim()
          : DEFAULT_CONFIG.updates.gitopsUrl,
      prepareCommands:
        typeof s.updates?.prepareCommands === 'string' && isPrepareCommands(s.updates.prepareCommands)
          ? s.updates.prepareCommands
          : DEFAULT_CONFIG.updates.prepareCommands,
      apps: sanitizeUpdateApps(s.updates?.apps),
    },
    storage: {
      // A positive number of minutes, or the default: 0 would forget every
      // restart at once, a negative or non-numeric value is a typo.
      osdStableAfterMinutes:
        Number.isFinite(s.storage?.osdStableAfterMinutes) && (s.storage?.osdStableAfterMinutes ?? 0) > 0
          ? (s.storage!.osdStableAfterMinutes as number)
          : DEFAULT_CONFIG.storage.osdStableAfterMinutes,
    },
  }
}

/**
 * Read the ConfigMap and make it the active config.
 *
 * Deliberately fail-open: a missing ConfigMap, an RBAC denial, or malformed
 * JSON leaves the compiled defaults in force and records why, rather than
 * blocking boot. The UI is read-mostly, and a config problem should degrade
 * to "wrong namespaces" — visible and fixable on the Settings screen — not to
 * a blank page.
 */
export async function loadConfig(): Promise<void> {
  await Promise.all([loadMain(), loadSecurity()])
}

async function loadMain(): Promise<void> {
  active = DEFAULT_CONFIG
  source = 'defaults'
  loadError = undefined
  try {
    const res = await fetch(CONFIG_URL, { headers: authHeaders() })
    if (!res.ok) throw new Error(`${res.status} ${res.statusText}`)
    const cm = (await res.json()) as { data?: Record<string, string> }
    const raw = cm.data?.[CONFIG_KEY]?.trim()
    // No key yet is the state of a fresh install, not a failure: the ConfigMap
    // ships empty and only gains content once someone saves. Reporting it as
    // an error would put a warning on every new deployment.
    if (!raw) return
    active = merge(JSON.parse(raw))
    source = 'configmap'
  } catch (e) {
    loadError = e instanceof Error ? e.message : String(e)
  }
}

/**
 * Write the config back and apply it in this tab.
 *
 * A merge-patch on `data` rather than a full replace, so unrelated keys anyone
 * else stores in the same ConfigMap survive. Other tabs and the other UI pods
 * pick the change up on their next load — this is cluster configuration, not
 * a live-broadcast setting.
 */
export async function saveConfig(next: HearthrackConfig): Promise<void> {
  await patchConfigMap(CONFIG_URL, { [CONFIG_KEY]: JSON.stringify(next, null, 2) })
  active = merge(next)
  source = 'configmap'
  loadError = undefined
}

async function patchConfigMap(url: string, data: Record<string, string>): Promise<void> {
  const res = await fetch(url, {
    method: 'PATCH',
    headers: { ...authHeaders(), 'Content-Type': 'application/merge-patch+json' },
    body: JSON.stringify({ data }),
  })
  if (!res.ok) {
    const body = await res.text()
    throw new Error(`cannot save config: ${res.status} ${body}`)
  }
}

function authHeaders(): Record<string, string> {
  const token = (window as unknown as Record<string, string>).__HEARTHRACK_TOKEN__
  return token ? { Authorization: `Bearer ${token}` } : {}
}
