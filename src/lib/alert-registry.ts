/**
 * Console projection of the alert registry (HearthAlert) and of subscription
 * health (HearthAlertSubscription). Pure, so the screen's reading of the
 * objects is testable without an apiserver.
 */

import type { AlertsStatus } from './hearthrack-sdk'

/** Alertmanager's own plumbing: always firing, never a problem. Hidden from both sources. */
export const META_ALERTS = ['Watchdog', 'InfoInhibitor']

export type AlertDeliveryView = { subscription: string; delivered: boolean; lastError: string; permanent: boolean }

export type RegistryAlert = {
  name: string
  fingerprint: string
  alertName: string
  severity: string
  namespace: string
  state: 'Firing' | 'Resolved'
  startsAt: string
  endsAt: string
  /** Last time the manager heard of it; empty when it never recorded one. */
  lastReceivedAt: string
  deliveries: AlertDeliveryView[]
  labels: Record<string, string>
}

export type AlertSubscriptionHealth = {
  name: string
  url: string
  paused: boolean
  pending: number
  lastSuccessAt: string
  lastError: string
}

type RawAlert = {
  metadata?: { name?: string }
  spec?: { fingerprint?: string; alertName?: string; severity?: string; namespace?: string; startsAt?: string; endsAt?: string; labels?: Record<string, string> }
  status?: {
    state?: string
    lastReceivedAt?: string
    deliveries?: { subscription?: string; deliveredState?: string; lastError?: string; permanentFailure?: boolean; excluded?: boolean }[]
  }
}

export function projectAlerts(items: unknown[]): RegistryAlert[] {
  return (items as RawAlert[])
    .filter((i) => i.status?.state === 'Firing' || i.status?.state === 'Resolved')
    .filter((i) => !META_ALERTS.includes(i.spec?.alertName ?? ''))
    .map((i) => {
      const state = i.status!.state as 'Firing' | 'Resolved'
      return {
        name: i.metadata?.name ?? '',
        fingerprint: i.spec?.fingerprint ?? '',
        alertName: i.spec?.alertName || i.spec?.labels?.rule || 'Unknown',
        severity: i.spec?.severity || 'none',
        namespace: i.spec?.namespace ?? '',
        state,
        startsAt: i.spec?.startsAt ?? '',
        endsAt: i.spec?.endsAt ?? '',
        lastReceivedAt: i.status?.lastReceivedAt ?? '',
        labels: i.spec?.labels ?? {},
        // Excluded deliveries were recorded without ever being sent (the
        // subscription's filter did not match when the alert resolved) —
        // spec §5.3: they must not appear as a badge the tenant never saw.
        deliveries: (i.status?.deliveries ?? [])
          .filter((d) => !d.excluded)
          .map((d) => ({
            subscription: d.subscription ?? '',
            delivered: d.deliveredState === state,
            lastError: d.lastError ?? '',
            permanent: d.permanentFailure ?? false,
          })),
      }
    })
    .sort((a, b) => (a.state === b.state ? b.startsAt.localeCompare(a.startsAt) : a.state === 'Firing' ? -1 : 1))
}

/** Alertmanager resends an open alert every few hours: unheard for a day, it says nothing about now. */
const UNHEARD_MS = 24 * 3600_000

/** Raised by the manager itself (disks): 32 digits where Alertmanager's have 16. Alertmanager never lists those. */
const raisedHere = (a: RegistryAlert) => a.fingerprint.length === 32

/**
 * The alerts under way, wherever they are known. The Overview and the Alerts
 * screen both count from here. Alertmanager says what is active; the registry
 * adds what the manager raised itself. The registry can miss a resolution, so an
 * entry Alertmanager does not back is `unconfirmed`, never counted. When
 * Alertmanager gave no current answer (none read, or `answered` false for a list
 * kept from before a failed refresh), what it reported within the last day still counts. The fingerprint is Alertmanager's hash of the labels,
 * so two pods failing the same rule stay two alerts.
 */
export function ongoingAlerts(
  status: AlertsStatus | null | undefined,
  registry: RegistryAlert[] | undefined,
  now: number = Date.now(),
  answered: boolean = !!status,
) {
  const live = status?.alerts ?? []
  const seen = new Set(live.map((a) => a.fingerprint))
  const rest = (registry ?? []).filter((a) => a.state === 'Firing' && !seen.has(a.fingerprint))
  const counts = (a: RegistryAlert) => raisedHere(a) || (!answered && now - Date.parse(a.lastReceivedAt) < UNHEARD_MS)
  const registryOnly = rest.filter(counts)
  const unconfirmed = rest.filter((a) => !counts(a))
  const bySeverity: Record<string, number> = {}
  for (const a of [...live, ...registryOnly]) bySeverity[a.severity] = (bySeverity[a.severity] ?? 0) + 1
  return { live, registryOnly, unconfirmed, total: live.length + registryOnly.length, bySeverity }
}

type RawSubscription = {
  metadata?: { name?: string }
  spec?: { url?: string; paused?: boolean }
  status?: { pendingDeliveries?: number; lastSuccessAt?: string; lastError?: string }
}

export function projectSubscriptions(items: unknown[]): AlertSubscriptionHealth[] {
  return (items as RawSubscription[]).map((s) => ({
    name: s.metadata?.name ?? '',
    url: s.spec?.url ?? '',
    paused: s.spec?.paused ?? false,
    pending: s.status?.pendingDeliveries ?? 0,
    lastSuccessAt: s.status?.lastSuccessAt ?? '',
    lastError: s.status?.lastError ?? '',
  }))
}
