import { describe, it, expect } from 'vitest'
import { SCREENS, LEGACY_ROUTES, isScreen, isTarget } from './nav'
import { formatRoute, parseRoute } from './route'
import { NAV } from '../App'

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
      expect(isTarget(screen, tab)).toBe(true)
    }
  })

  it('resolves a legacy route to its current one', () => {
    const route = parseRoute('#/old-screen/old-tab', isScreen, { 'old-screen/old-tab': 'nodes/racks' })
    expect(route).toEqual({ screen: 'nodes', tab: 'racks' })
    expect(parseRoute('#/old-screen', isScreen, { 'old-screen': 'storage' })).toEqual({ screen: 'storage' })
    expect(parseRoute('#/old-screen', isScreen, {})).toBeUndefined()
  })

  it('agrees with the sidebar table on every screen and tab', () => {
    const items = NAV.flatMap((group) => group.items)
    expect(items.map((i) => i.id).sort()).toEqual(Object.keys(SCREENS).sort())
    for (const item of items) {
      expect(item.tabs.map((t) => t.id)).toEqual([...SCREENS[item.id]])
    }
  })

  it('never aliases a route that still exists', () => {
    for (const from of Object.keys(LEGACY_ROUTES)) {
      const [screen, tab] = from.split('/')
      expect(isTarget(screen, tab)).toBe(false)
    }
  })

  it('does not read inherited properties as aliases', () => {
    expect(parseRoute('#/constructor', () => true)).toEqual({ screen: 'constructor' })
  })
})
