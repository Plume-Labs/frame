/**
 * The one registry of console screens and the tabs each one has. Everything
 * that names a destination (the sidebar in App, `navigate()`, a Finding's
 * target, a URL fragment) uses these ids, so a rename is a type error rather
 * than a silently dead link. The first tab of a screen is its default.
 */
export const SCREENS = {
  overview: ['overview'],
  workloads: ['workloads'],
  applications: ['applications'],
  jobs: ['jobs', 'lineage'],
  scheduling: ['scheduler', 'service-classes', 'elastic-pools'],
  inference: ['inference', 'inference-models', 'kv-cache'],
  databases: ['databases'],
  caches: ['caches'],
  nodes: ['nodes', 'provisioned-nodes', 'racks', 'data-locality'],
  hardware: ['hardware', 'installs'],
  'node-tuning': ['mps', 'ptp', 'ksm'],
  gpu: ['gpu'],
  storage: [
    'storage',
    'storage-entries',
    'storage-load',
    'storage-ceph-actions',
    'storage-osd-replacement',
    'disks',
    'burst-buffer',
    'storage-health',
  ],
  network: ['network', 'network-links', 'network-bottlenecks'],
  capacity: ['capacity', 'resilience'],
  security: ['security', 'alerts', 'events'],
  tasks: ['tasks'],
  accounts: ['accounts'],
  updates: ['updates'],
  settings: ['settings'],
} as const satisfies Record<string, readonly string[]>

export type ScreenId = keyof typeof SCREENS
/** Every tab id of every screen. Which tab belongs to which screen is checked by `isTarget`. */
export type TabId = (typeof SCREENS)[ScreenId][number]

export function isScreen(id: string): id is ScreenId {
  return Object.prototype.hasOwnProperty.call(SCREENS, id)
}

/** True when `tab` (or, if omitted, the screen alone) is a real destination. */
export function isTarget(screen: string, tab?: string): boolean {
  return isScreen(screen) && (tab === undefined || (SCREENS[screen] as readonly string[]).includes(tab))
}

/**
 * Old route -> current route, both as `screen` or `screen/tab`. Add an entry
 * when a screen or tab moves so bookmarked links keep working; `parseRoute`
 * applies it. Empty: nothing has been renamed yet.
 */
export const LEGACY_ROUTES: Readonly<Record<string, string>> = {}
