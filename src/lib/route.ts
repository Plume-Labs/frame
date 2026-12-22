/**
 * The console's location, kept in the URL fragment: `#/<screen>` or
 * `#/<screen>/<tab>`.
 *
 * Navigation is component state, not a router (see `useNavigation`), so a
 * reload, a pasted link or the back button used to land on Overview. This
 * module is only the (de)serialisation of that state, kept pure so it is
 * testable under node. A fragment is never sent to a server, and the
 * `/invite` page's `#token=…` cannot be mistaken for a route: a route always
 * starts with `#/`.
 */
import { LEGACY_ROUTES } from './nav'

export interface Route {
  screen: string
  tab?: string
}

const ROUTE = /^#\/([a-z0-9-]+)(?:\/([a-z0-9-]+))?$/

/**
 * The route in a location hash, or undefined when the hash is not a route or
 * names a screen the console does not have. Unknown input falls back to the
 * caller's default rather than blanking the page.
 */
export function parseRoute(
  hash: string,
  isScreen: (id: string) => boolean,
  aliases: Readonly<Record<string, string>> = LEGACY_ROUTES,
): Route | undefined {
  const parse = (h: string) => ROUTE.exec(h)
  let match = parse(hash)
  if (!match) return undefined
  const alias = (key: string) => (Object.prototype.hasOwnProperty.call(aliases, key) ? aliases[key] : undefined)
  const from = match[2] ? `${match[1]}/${match[2]}` : match[1]
  // An exact alias first; else a retired screen's alias carries its tab along.
  let target = alias(from)
  const screenTarget = match[2] ? alias(match[1]) : undefined
  if (!target && screenTarget) target = screenTarget.includes('/') ? screenTarget : `${screenTarget}/${match[2]}`
  if (target) match = parse(`#/${target}`)
  if (!match || !isScreen(match[1])) return undefined
  return match[2] ? { screen: match[1], tab: match[2] } : { screen: match[1] }
}

/** The hash for a screen and, optionally, one of its tabs. */
export function formatRoute(screen: string, tab?: string): string {
  return tab ? `#/${screen}/${tab}` : `#/${screen}`
}
