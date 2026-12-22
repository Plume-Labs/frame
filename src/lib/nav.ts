/**
 * The one registry of console screens and the tabs each one has. Everything
 * that names a destination (the side menu in App, `navigate()`, a Finding's
 * target, a URL fragment) uses these ids, so a rename is a type error rather
 * than a silently dead link. The first tab of a screen is its default.
 *
 * A screen is a leaf of the side menu; `MENU` below groups the leaves under the
 * seven top-level destinations. Tab ids are unique across screens: a panel has
 * exactly one home.
 */
import type { MessageKey } from '@/i18n'

export const SCREENS = {
  overview: ['overview'],
  // Machines
  nodes: ['nodes'],
  installs: ['installs'],
  // Stockage
  storage: ['storage', 'storage-health'],
  volumes: ['storage-load', 'storage-entries'],
  disks: ['disks', 'storage-osd-replacement'],
  backups: ['resilience'],
  maintenance: ['storage-ceph-actions'],
  // Services
  inference: ['inference', 'inference-models', 'kv-cache'],
  databases: ['databases'],
  caches: ['caches'],
  // Applications
  applications: ['applications'],
  workloads: ['workloads'],
  jobs: ['jobs'],
  // Activité
  alerts: ['alerts'],
  tasks: ['tasks'],
  events: ['events'],
  // Système
  updates: ['updates'],
  accounts: ['accounts', 'passkeys'],
  security: ['security'],
  settings: ['settings'],
  // Système › Avancé
  scheduling: ['scheduler', 'service-classes', 'elastic-pools'],
  'node-tuning': ['mps', 'ptp', 'ksm'],
  'burst-buffer': ['burst-buffer'],
  racks: ['racks'],
  'data-locality': ['data-locality'],
  lineage: ['lineage'],
  network: ['network', 'network-links', 'network-bottlenecks'],
  gpu: ['gpu'],
  'provisioned-nodes': ['provisioned-nodes'],
  capacity: ['capacity'],
} as const satisfies Record<string, readonly string[]>

export type ScreenId = keyof typeof SCREENS
/** Every tab id of every screen. Which tab belongs to which screen is checked by `isTarget`. */
export type TabId = (typeof SCREENS)[ScreenId][number]

export interface MenuGroup {
  id: 'start' | 'machines' | 'storage' | 'services' | 'applications' | 'activity' | 'system'
  items: readonly ScreenId[]
  /** Shown under a nested « Avancé » entry, and only when the cluster uses it (see `shownInMenu`). */
  advanced?: readonly ScreenId[]
}

/** The side menu: seven destinations, each opening onto its screens. */
export const MENU: readonly MenuGroup[] = [
  { id: 'start', items: ['overview'] },
  { id: 'machines', items: ['nodes', 'installs'] },
  { id: 'storage', items: ['storage', 'volumes', 'disks', 'backups', 'maintenance'] },
  { id: 'services', items: ['inference', 'databases', 'caches'] },
  { id: 'applications', items: ['applications', 'workloads', 'jobs'] },
  { id: 'activity', items: ['alerts', 'tasks', 'events'] },
  {
    id: 'system',
    items: ['updates', 'accounts', 'security', 'settings'],
    advanced: [
      'scheduling',
      'node-tuning',
      'burst-buffer',
      'racks',
      'data-locality',
      'lineage',
      'network',
      'gpu',
      'provisioned-nodes',
      'capacity',
    ],
  },
]

/** The menu group holding a screen, and whether it sits under « Avancé ». */
export function menuPlace(screen: ScreenId): { group: MenuGroup; advanced: boolean } {
  const group = MENU.find((g) => g.items.includes(screen) || g.advanced?.includes(screen)) ?? MENU[0]
  return { group, advanced: !group.items.includes(screen) }
}

/** A screen's title, outermost first: « Stockage · Santé », « Avancé · Lignée », « Accueil ». */
export function titleKeys(screen: ScreenId): MessageKey[] {
  const { group, advanced } = menuPlace(screen)
  if (advanced) return ['nav.group.advanced', `nav.${screen}.label`]
  return group.items.length === 1 ? [`nav.group.${group.id}`] : [`nav.group.${group.id}`, `nav.${screen}.label`]
}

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
 * applies it, and a screen alias also carries that screen's tab links.
 *
 * The step from twenty menu entries to seven moved these; every other old
 * screen kept its id and its first panel.
 */
export const LEGACY_ROUTES: Readonly<Record<string, string>> = {
  // Nodes and Hardware showed the same machine list: one entry now.
  hardware: 'nodes',
  'hardware/hardware': 'nodes',
  'hardware/installs': 'installs',
  'nodes/provisioned-nodes': 'provisioned-nodes',
  'nodes/racks': 'racks',
  'nodes/data-locality': 'data-locality',
  'jobs/lineage': 'lineage',
  'storage/storage-load': 'volumes',
  'storage/storage-entries': 'volumes/storage-entries',
  'storage/disks': 'disks',
  'storage/storage-osd-replacement': 'disks/storage-osd-replacement',
  'storage/storage-ceph-actions': 'maintenance',
  'storage/burst-buffer': 'burst-buffer',
  'capacity/resilience': 'backups',
  'security/alerts': 'alerts',
  'security/events': 'events',
}

/** Panels only an admin may open. A panel, not an entry: Comptes et accès also holds everyone's passkeys. */
export const ADMIN_ONLY_TABS: ReadonlySet<TabId> = new Set<TabId>(['accounts'])

/** The panels of a screen this user may open, in order. */
export function visibleTabs(screen: ScreenId, admin: boolean): TabId[] {
  return (SCREENS[screen] as readonly TabId[]).filter((tab) => admin || !ADMIN_ONLY_TABS.has(tab))
}

/**
 * Where a requested screen and tab land for this user: an unknown screen, or
 * one with nothing this user may open, lands on the overview; a tab the user
 * may not open (or that the screen lacks) lands on the screen's first visible
 * one. The nav gate is a courtesy: every write is authorised server-side.
 */
export function resolveRoute(screen: string, tab: string | undefined, admin: boolean): { screen: ScreenId; tab: TabId } {
  const target: ScreenId = isScreen(screen) && visibleTabs(screen, admin).length > 0 ? screen : 'overview'
  const tabs = visibleTabs(target, admin)
  return { screen: target, tab: tabs.find((t) => t === tab) ?? tabs[0] }
}

/** Whether the cluster uses what a screen shows. `unknown` covers loading, refused and failed reads. */
export type Usage = 'used' | 'unused' | 'unknown'

/**
 * Whether an « Avancé » screen gets a menu entry. Only a definite "not used"
 * hides it, and never while a finding points at it or it is the one showing.
 * Hidden is from the menu only: its URL still opens it.
 */
export function shownInMenu(
  screen: ScreenId,
  usage: Partial<Record<ScreenId, Usage>>,
  withFindings: ReadonlySet<string>,
  active: string,
): boolean {
  return usage[screen] !== 'unused' || withFindings.has(screen) || screen === active
}
