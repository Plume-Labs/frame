import { describe, it, expect } from 'vitest'
import {
  ADMIN_ONLY_TABS,
  LEGACY_ROUTES,
  MENU,
  SCREENS,
  isScreen,
  isTarget,
  menuPlace,
  resolveRoute,
  shownInMenu,
  visibleTabs,
  type ScreenId,
} from './nav'
import { formatRoute, parseRoute } from './route'

/**
 * The registry before the menu went from twenty entries to seven, frozen:
 * every link written against it (bookmarks, history, docs) must still open
 * the same panel. Never edit it; it is the contract, not the current state.
 */
const BEFORE_SEVEN: Record<string, readonly string[]> = {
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
}
/** Panels merged rather than moved: Hardware showed the Nodes list; Goulots went into the Network overview. */
const MERGED: Record<string, string> = { hardware: 'nodes', 'network-bottlenecks': 'network' }

/** The panel a parsed route opens for an admin. */
function panelOf(hash: string): string | undefined {
  const route = parseRoute(hash, isScreen)
  return route && resolveRoute(route.screen, route.tab, true).tab
}

const leaves = MENU.flatMap((g) => [...g.items])

describe('navigation registry', () => {
  it('has a first (default) tab for every screen and no tab repeated within one', () => {
    for (const tabs of Object.values(SCREENS)) {
      expect(tabs.length).toBeGreaterThan(0)
      expect(new Set(tabs).size).toBe(tabs.length)
    }
  })

  it('round-trips every screen and tab through format and parse', () => {
    for (const [screen, tabs] of Object.entries(SCREENS)) {
      expect(parseRoute(formatRoute(screen), isScreen)).toEqual({ screen })
      for (const tab of tabs) {
        const route = parseRoute(formatRoute(screen, tab), isScreen)
        expect(route).toEqual({ screen, tab })
        expect(formatRoute(route!.screen, route!.tab)).toBe(formatRoute(screen, tab))
      }
    }
  })

  it('points every legacy route at an existing target', () => {
    for (const to of Object.values(LEGACY_ROUTES)) {
      const [screen, tab] = to.split('/')
      expect(isTarget(screen, tab), to).toBe(true)
    }
  })

  it('never aliases a route that still exists', () => {
    for (const from of Object.keys(LEGACY_ROUTES)) {
      const [screen, tab] = from.split('/')
      expect(isTarget(screen, tab), from).toBe(false)
    }
  })

  it('does not read inherited properties as aliases', () => {
    expect(parseRoute('#/constructor', () => true)).toEqual({ screen: 'constructor' })
  })
})

describe('legacy routes', () => {
  it('opens the same panel for every route of the old menu', () => {
    for (const [screen, tabs] of Object.entries(BEFORE_SEVEN)) {
      const want = (tab: string) => MERGED[tab] ?? tab
      expect(panelOf(formatRoute(screen)), screen).toBe(want(tabs[0]))
      for (const tab of tabs) expect(panelOf(formatRoute(screen, tab)), `${screen}/${tab}`).toBe(want(tab))
    }
  })

  it('carries a retired screen alias over to its tab links', () => {
    expect(parseRoute('#/hardware/installs', isScreen)).toEqual({ screen: 'installs' })
    // An unknown tab under a retired screen still lands on that screen's new home.
    expect(parseRoute('#/hardware/bogus', isScreen)).toEqual({ screen: 'nodes', tab: 'bogus' })
    expect(resolveRoute('nodes', 'bogus', true)).toEqual({ screen: 'nodes', tab: 'nodes' })
  })
})

describe('menu', () => {
  it('reaches every panel from exactly one entry', () => {
    expect([...leaves].sort()).toEqual(Object.keys(SCREENS).sort())
    const panels = leaves.flatMap((s) => [...SCREENS[s]])
    expect(new Set(panels).size).toBe(panels.length)
  })

  it('gives Réseau its own destination, whose tabs keep their old links', () => {
    expect(menuPlace('network').items).toEqual(['network'])
    for (const tab of SCREENS.network) expect(panelOf(formatRoute('network', tab))).toBe(tab)
  })

  it('places every screen in the group that lists it', () => {
    for (const screen of leaves) {
      expect(menuPlace(screen).items, screen).toContain(screen)
    }
  })
})

describe('admin-only panels', () => {
  const everyRoute = [
    ...Object.entries(SCREENS).flatMap(([s, tabs]) => [formatRoute(s), ...tabs.map((t) => formatRoute(s, t))]),
    ...Object.keys(LEGACY_ROUTES).map((from) => `#/${from}`),
  ]

  it('never resolves a non-admin to one, by any route', () => {
    for (const hash of everyRoute) {
      const route = parseRoute(hash, isScreen)!
      const { screen, tab } = resolveRoute(route.screen, route.tab, false)
      expect(ADMIN_ONLY_TABS.has(tab), hash).toBe(false)
      expect(visibleTabs(screen, false), hash).toContain(tab)
    }
  })

  it('still lets an admin open them, and a non-admin the rest of their screen', () => {
    for (const tab of ADMIN_ONLY_TABS) {
      const screen = (Object.keys(SCREENS) as ScreenId[]).find((s) => (SCREENS[s] as readonly string[]).includes(tab))!
      expect(resolveRoute(screen, tab, true).tab).toBe(tab)
    }
    // Passkeys belong to every user: Comptes et accès stays reachable.
    expect(resolveRoute('accounts', undefined, false)).toEqual({ screen: 'accounts', tab: 'passkeys' })
  })
})

describe('« Avancé » detection', () => {
  const none = new Set<string>()

  it('hides only what is definitely unused', () => {
    expect(shownInMenu('lineage', { lineage: 'unused' }, none, 'overview')).toBe(false)
    expect(shownInMenu('lineage', { lineage: 'unknown' }, none, 'overview')).toBe(true)
    expect(shownInMenu('lineage', {}, none, 'overview')).toBe(true)
    expect(shownInMenu('lineage', { lineage: 'used' }, none, 'overview')).toBe(true)
  })

  it('never hides a screen a finding points at, or the one showing', () => {
    expect(shownInMenu('network', { network: 'unused' }, new Set(['network']), 'overview')).toBe(true)
    expect(shownInMenu('gpu', { gpu: 'unused' }, none, 'gpu')).toBe(true)
  })
})
