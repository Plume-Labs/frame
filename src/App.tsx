import { lazy, ReactNode, Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { NavigationContext } from '@/hooks/useNavigation'
import { HearthrackMark, HearthrackWordmark } from '@/components/HearthrackMark'
import { currentSession, ensureToken, identityFromToken, isAdminToken, logout, onSessionLost, type Session } from '@/lib/auth'
import { enrolLinkTokenFromLocation, inviteTokenFromLocation } from '@/lib/accounts'
import { isScreen, resolveRoute, titleKeys, visibleTabs, type ScreenId, type TabId } from '@/lib/nav'
import { formatRoute, parseRoute } from '@/lib/route'
import { loadConfig } from '@/lib/hearthrack-config'

import { TopBar } from '@/components/TopBar'
import { LoginView } from '@/components/LoginView'
import { useI18n } from '@/i18n/context'
import { InviteAcceptView } from '@/components/InviteAcceptView'

// Lazy: only the active screen is ever mounted (see renderScreen below), so
// eagerly importing all 20+ of them bundled every one into the initial
// chunk for nothing — dynamic import() gives each its own chunk, fetched
// only when its nav item is actually clicked.
const OverviewView = lazy(() => import('@/components/OverviewView').then((m) => ({ default: m.OverviewView })))
const ClusterNodesView = lazy(() => import('@/components/ClusterNodesView').then((m) => ({ default: m.ClusterNodesView })))
const HearthNodesView = lazy(() => import('@/components/HearthNodesView').then((m) => ({ default: m.HearthNodesView })))
const RacksView = lazy(() => import('@/components/RacksView').then((m) => ({ default: m.RacksView })))
const InstallsTab = lazy(() => import('@/components/hardware/InstallsTab').then((m) => ({ default: m.InstallsTab })))
const WorkloadsView = lazy(() => import('@/components/workloads/WorkloadsView').then((m) => ({ default: m.WorkloadsView })))
const ApplicationsView = lazy(() => import('@/components/ApplicationsView').then((m) => ({ default: m.ApplicationsView })))
const HearthJobsView = lazy(() => import('@/components/HearthJobsView').then((m) => ({ default: m.HearthJobsView })))
const HearthrackSchedulerView = lazy(() => import('@/components/HearthrackSchedulerView').then((m) => ({ default: m.HearthrackSchedulerView })))
const ServiceClassesView = lazy(() => import('@/components/ServiceClassesView').then((m) => ({ default: m.ServiceClassesView })))
const LineageView = lazy(() => import('@/components/LineageView').then((m) => ({ default: m.LineageView })))
const GpuView = lazy(() => import('@/components/GpuView').then((m) => ({ default: m.GpuView })))
const ClusterStorageView = lazy(() => import('@/components/ClusterStorageView').then((m) => ({ default: m.ClusterStorageView })))
const HearthStorageView = lazy(() => import('@/components/HearthStorageView').then((m) => ({ default: m.HearthStorageView })))
const DatabasesView = lazy(() => import('@/components/DatabasesView').then((m) => ({ default: m.DatabasesView })))
const CachesView = lazy(() => import('@/components/CachesView').then((m) => ({ default: m.CachesView })))

const StorageLoadView = lazy(() => import('@/components/StorageLoadView').then((m) => ({ default: m.StorageLoadView })))
const CephActionsView = lazy(() => import('@/components/CephActionsView').then((m) => ({ default: m.CephActionsView })))
const OSDReplacementView = lazy(() => import('@/components/OSDReplacementView').then((m) => ({ default: m.OSDReplacementView })))
const StorageHealthView = lazy(() => import('@/components/StorageHealthView').then((m) => ({ default: m.StorageHealthView })))
const MachineDisksPanel = lazy(() => import('@/components/MachineDisksPanel').then((m) => ({ default: m.MachineDisksPanel })))
const NetworkLinksView = lazy(() => import('@/components/NetworkLinksView').then((m) => ({ default: m.NetworkLinksView })))
const NetworkView = lazy(() => import('@/components/NetworkView').then((m) => ({ default: m.NetworkView })))
const NetworkInterfacesView = lazy(() => import('@/components/NetworkView').then((m) => ({ default: m.NetworkInterfacesView })))
const WorkloadPlacementView = lazy(() => import('@/components/WorkloadPlacementView').then((m) => ({ default: m.WorkloadPlacementView })))
const InferenceOverviewView = lazy(() => import('@/components/InferenceOverviewView').then((m) => ({ default: m.InferenceOverviewView })))
const InferenceModelsView = lazy(() => import('@/components/InferenceModelsView').then((m) => ({ default: m.InferenceModelsView })))
const InferenceView = lazy(() => import('@/components/InferenceView').then((m) => ({ default: m.InferenceView })))
const VolcanoPoolsView = lazy(() => import('@/components/VolcanoPoolsView').then((m) => ({ default: m.VolcanoPoolsView })))
const MpsView = lazy(() => import('@/components/MpsView').then((m) => ({ default: m.MpsView })))
const PtpView = lazy(() => import('@/components/PtpView').then((m) => ({ default: m.PtpView })))
const BurstBufferView = lazy(() => import('@/components/BurstBufferView').then((m) => ({ default: m.BurstBufferView })))
const KsmView = lazy(() => import('@/components/KsmView').then((m) => ({ default: m.KsmView })))
const CapacityView = lazy(() => import('@/components/CapacityView').then((m) => ({ default: m.CapacityView })))
const ResilienceView = lazy(() => import('@/components/ResilienceView').then((m) => ({ default: m.ResilienceView })))
const SecurityView = lazy(() => import('@/components/SecurityView').then((m) => ({ default: m.SecurityView })))
const AlertsView = lazy(() => import('@/components/AlertsView').then((m) => ({ default: m.AlertsView })))
const ClusterEventsView = lazy(() => import('@/components/ClusterEventsView').then((m) => ({ default: m.ClusterEventsView })))
const TasksView = lazy(() => import('@/components/TasksView').then((m) => ({ default: m.TasksView })))
const PasskeysPanel = lazy(() => import('@/components/PasskeysPanel').then((m) => ({ default: m.PasskeysPanel })))
const AccountsView = lazy(() => import('@/components/AccountsView').then((m) => ({ default: m.AccountsView })))
const UpdatesView = lazy(() => import('@/components/UpdatesView').then((m) => ({ default: m.UpdatesView })))
const SettingsView = lazy(() => import('@/components/SettingsView').then((m) => ({ default: m.SettingsView })))

import { Toaster } from '@/components/ui/sonner'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Sidebar, SidebarContent, SidebarHeader, SidebarInset, SidebarProvider, SidebarRail } from '@/components/ui/sidebar'
import { SideNav } from '@/components/SideNav'
import { findingsInput, useFindingSources } from '@/hooks/useFindingSources'
import { useMenuUsage } from '@/hooks/useMenuUsage'
import { useNow } from '@/hooks/useNow'
import { collectFindings, held } from '@/lib/findings'

/**
 * Navigation model: the side menu (`MENU` in lib/nav.ts, drawn by SideNav)
 * opens eight destinations — Accueil, Machines, Stockage, Services,
 * Applications, Activité, Avancé, Système — onto their screens; within a screen,
 * panels that answer the same question sit on tabs. Fleet-wide tooling lives
 * under Avancé and only gets a menu entry when the cluster uses it.
 * Every pre-existing `#/screen/tab` keeps working through `LEGACY_ROUTES`.
 */

/** URL for a screen/tab as this user sees it: unknown → overview, first visible tab → no tab segment. */
function canonicalRoute(screen: string, tab: string | undefined, admin: boolean): string {
  const r = resolveRoute(screen, tab, admin)
  return formatRoute(r.screen, r.tab === visibleTabs(r.screen, admin)[0] ? undefined : r.tab)
}

/**
 * The signed-in frame: side menu, top bar, content. Its own component so the
 * finding sources are read only once a session exists, and only once for the
 * top bar and the menu together.
 */
function Shell({
  active,
  title,
  description,
  onSignOut,
  children,
}: {
  active: ScreenId
  title: string
  description: string
  onSignOut: () => void
  children: ReactNode
}) {
  const { t } = useI18n()
  const sources = useFindingSources(true)
  const now = useNow(60_000)
  const withFindings = new Set<string>(collectFindings(findingsInput(sources, held), now).map((f) => f.screen))
  const usage = useMenuUsage()
  return (
    // An icon rail below 1024 px, the full menu above; a sheet on a phone.
    <SidebarProvider defaultOpen={globalThis.innerWidth >= 1024}>
      <Sidebar collapsible="icon">
        <SidebarHeader className="border-b border-sidebar-border">
          <div className="flex items-center gap-2 px-2 py-1.5 group-data-[collapsible=icon]:px-0 group-data-[collapsible=icon]:justify-center">
            <HearthrackMark size={28} className="shrink-0" />
            <div className="group-data-[collapsible=icon]:hidden min-w-0">
              <HearthrackWordmark className="block text-lg leading-tight" />
              <div className="text-xs text-muted-foreground leading-tight truncate">
                {t('app.tagline')}
              </div>
            </div>
          </div>
        </SidebarHeader>
        <SidebarContent>
          <SideNav active={active} withFindings={withFindings} usage={usage} />
        </SidebarContent>
        <SidebarRail />
      </Sidebar>

      <SidebarInset className="min-w-0 bg-background">
        <TopBar title={title} description={description} sources={sources} onSignOut={onSignOut} />
        <div className="p-4 sm:p-6 min-w-0">
          <Suspense
            fallback={<div className="py-10 text-center text-sm text-muted-foreground">{t('app.loading')}</div>}
          >
            {children}
          </Suspense>
        </div>
      </SidebarInset>
      <Toaster position="bottom-right" />
    </SidebarProvider>
  )
}

/** `checking` while the initial `currentSession()` call is in flight. */
type SessionState =
  | { phase: 'checking' }
  | { phase: 'signed-out' }
  | { phase: 'signed-in'; session: Session }

function App() {
  const { t } = useI18n()
  // Session gate: the console must not mount — and so must not fire a single
  // /api/ request — until authd has confirmed a signed-in session. Checked
  // once on mount; the early returns below keep the rest of the component
  // (Sidebar, TopBar, the screens) from ever being part of the render
  // tree while this is 'checking' or 'signed-out'.
  const [sessionState, setSessionState] = useState<SessionState>({ phase: 'checking' })

  useEffect(() => {
    let cancelled = false
    currentSession()
      .then((session) => {
        if (cancelled) return
        setSessionState(session ? { phase: 'signed-in', session } : { phase: 'signed-out' })
      })
      .catch(() => {
        // authd unreachable, or some other non-401 failure: there is no way
        // to confirm a session, so fall back to the login screen rather than
        // rendering the app on an unproven guess.
        if (!cancelled) setSessionState({ phase: 'signed-out' })
      })
    return () => {
      cancelled = true
    }
  }, [])

  // Keeps the bearer token from going stale for the life of a signed-in tab.
  // Gated on `signed-in` rather than running unconditionally: at
  // 'checking'/'signed-out' there is no session to refresh, and firing this
  // anyway would just draw a pointless 401 from /auth/token every five
  // minutes at the login screen. The dependency is the phase string, not the
  // whole sessionState object, so this effect only re-runs on an actual
  // phase transition — never on a re-render — which is what keeps a second
  // interval from ever stacking on top of this one; the cleanup is what
  // stops it on unmount or on sign-out.
  useEffect(() => {
    if (sessionState.phase !== 'signed-in') return
    const id = setInterval(() => {
      void ensureToken()
    }, 5 * 60_000)
    return () => clearInterval(id)
  }, [sessionState.phase])

  // Runtime config, loaded once the session exists and before any screen
  // mounts. It used to run in `main.tsx`, before `<App/>` and so outside this
  // gate — an apiserver read with no bearer token, which 401s on every page
  // load including the one that renders the login screen, leaving the console
  // silently on DEFAULT_CONFIG (whole-branch review, "Also fix").
  //
  // The property the old placement protected still holds: no screen renders,
  // and so no SDK call fires, until this has landed. `loadConfig` never
  // rejects — a missing ConfigMap or an RBAC denial leaves the compiled
  // defaults in force and records why for the Settings screen — so there is
  // no failure branch to handle here, only a wait.
  const [configLoaded, setConfigLoaded] = useState(false)
  useEffect(() => {
    if (sessionState.phase !== 'signed-in') return
    let cancelled = false
    void loadConfig().then(() => {
      if (!cancelled) setConfigLoaded(true)
    })
    return () => {
      cancelled = true
    }
  }, [sessionState.phase])

  // Back to the gate when the session goes, rather than leaving every screen
  // to accumulate 401s. `auth.ts` fires this when a session that existed
  // stops existing — the 12h cookie lapsing is the ordinary case, and it
  // happens on the refresh above or on the SDK's own retry after a 401,
  // whichever notices first (whole-branch review, I1).
  useEffect(() => onSessionLost(() => setSessionState({ phase: 'signed-out' })), [])

  // The location is kept in the URL fragment (`#/nodes/fleet`), so a reload, a
  // pasted link and the back button land where the user was. Read once here,
  // before sign-in, so a deep link survives the login screen.
  const [initialRoute] = useState(() => parseRoute(globalThis.location.hash, isScreen))
  const [screen, setScreen] = useState<string>(initialRoute?.screen ?? 'overview')
  // The selected tab of the active screen. Set by a navigation that targets a
  // tab ("3 nodes not ready" lands on Nodes › Fleet) and by the strip itself.
  const [pendingTab, setPendingTab] = useState<string | undefined>(initialRoute?.tab)

  const navigate = useCallback((next: ScreenId, tab?: TabId) => {
    setScreen(next)
    setPendingTab(tab)
  }, [])

  // The nav gate is a courtesy, not a control: the token is decoded, not
  // verified (see identityFromToken), and every write the screen makes is
  // refused server-side for a non-admin regardless. It also does not
  // re-evaluate mid-session — the five-minute refresh replaces the token
  // without touching sessionState — so a demotion shows up at the next sign
  // in, while its effect is immediate at the apiserver.
  const admin = useMemo(
    () => (sessionState.phase === 'signed-in' ? isAdminToken(sessionState.session.token) : false),
    [sessionState],
  )
  // State → URL. Only once signed in, and never on the invitation page, whose
  // fragment is a one-shot credential. The first write replaces the entry (no
  // phantom "back" to an empty hash); later ones push, so back works.
  const signedIn = sessionState.phase === 'signed-in'
  const wroteRoute = useRef(false)
  useEffect(() => {
    if (!signedIn || ['/invite', '/enrol'].includes(globalThis.location.pathname)) return
    const next = canonicalRoute(screen, pendingTab, admin)
    if (globalThis.location.hash === next) {
      wroteRoute.current = true
      return
    }
    if (wroteRoute.current) globalThis.history.pushState(null, '', next)
    else globalThis.history.replaceState(null, '', next)
    wroteRoute.current = true
  }, [signedIn, screen, pendingTab, admin])

  // URL → state: back, forward, or an edited fragment.
  useEffect(() => {
    const onHashChange = () => {
      const route = parseRoute(globalThis.location.hash, isScreen)
      if (!route) return
      // Canonicalise a hand-edited fragment (`#/nodes/bogus`, `#/nodes/nodes`)
      // in place, so back never lands on an entry that rewrites itself.
      const canonical = canonicalRoute(route.screen, route.tab, admin)
      if (globalThis.location.hash !== canonical) globalThis.history.replaceState(null, '', canonical)
      const fixed = parseRoute(canonical, isScreen)
      setScreen(fixed?.screen ?? 'overview')
      setPendingTab(fixed?.tab)
    }
    globalThis.addEventListener('hashchange', onHashChange)
    globalThis.addEventListener('popstate', onHashChange)
    return () => {
      globalThis.removeEventListener('hashchange', onHashChange)
      globalThis.removeEventListener('popstate', onHashChange)
    }
  }, [admin])

  // Who AccountsView is allowed to say "you" about, so it can decline to
  // offer a demotion or a disable that would strand the signed-in admin
  // (see isOnlyEnabledAdmin in @/lib/accounts). Same decode, same trust level
  // as `admin` above — a courtesy, not a security boundary.
  const selfEmail = useMemo(
    () => (sessionState.phase === 'signed-in' ? identityFromToken(sessionState.session.token)?.email : undefined),
    [sessionState],
  )
  // State, not a memo: InviteAcceptView's designed ending has no session to
  // transition on (see its module doc), so nothing else naturally lifts this
  // gate. `onFinished` below clears it explicitly once the invitee is done
  // reading that screen — a memoized `[]` value never would have.
  const [inviteToken, setInviteToken] = useState(() =>
    inviteTokenFromLocation(globalThis.location.pathname, globalThis.location.hash),
  )
  const [enrolLinkToken, setEnrolLinkToken] = useState(() =>
    enrolLinkTokenFromLocation(globalThis.location.pathname, globalThis.location.hash),
  )

  if (sessionState.phase === 'checking') {
    return (
      <div className="min-h-screen flex items-center justify-center bg-background">
        <div className="text-sm text-muted-foreground">{t('app.loading')}</div>
      </div>
    )
  }

  if (inviteToken && sessionState.phase !== 'signed-in') {
    return (
      <InviteAcceptView
        token={inviteToken}
        onEnrolled={(session) => setSessionState({ phase: 'signed-in', session })}
        onFinished={() => setInviteToken(undefined)}
      />
    )
  }

  // Same gate as an invitation: accepting writes hearthrack_session, so in a
  // browser already signed in on this host it would replace that session —
  // the lifeline tab's, if the link is opened before the address moves.
  if (enrolLinkToken && sessionState.phase !== 'signed-in') {
    return (
      <InviteAcceptView
        token={enrolLinkToken}
        kind="enrol-link"
        onEnrolled={(session) => setSessionState({ phase: 'signed-in', session })}
        onFinished={() => setEnrolLinkToken(undefined)}
      />
    )
  }

  if (sessionState.phase === 'signed-out') {
    return (
      <LoginView onSignedIn={(session) => setSessionState({ phase: 'signed-in', session })} />
    )
  }

  if (!configLoaded) {
    return (
      <div className="min-h-screen flex items-center justify-center bg-background">
        <div className="text-sm text-muted-foreground">{t('app.loading')}</div>
      </div>
    )
  }

  // What is shown: a panel this user may not open (an admin-only one, a deep
  // link) falls back to the screen's first visible one, or to the overview.
  const route = resolveRoute(screen, pendingTab, admin)
  const tabs = visibleTabs(route.screen, admin)

  // Only the active tab of the active screen is mounted. Radix keeps inactive
  // TabsContent unmounted, so this holds at both levels.
  function renderTab(tab: TabId): ReactNode {
    switch (tab) {
      case 'overview':
        return <OverviewView />

      // ── Workloads ───────────────────────────────────────────────────────
      case 'workloads':
        return <WorkloadsView />
      case 'applications':
        return <ApplicationsView />
      case 'jobs':
        return <HearthJobsView />
      case 'scheduler':
        return <HearthrackSchedulerView />
      case 'service-classes':
        return <ServiceClassesView />
      case 'lineage':
        return <LineageView />

      // ── Compute ─────────────────────────────────────────────────────────
      case 'nodes':
        return <ClusterNodesView />
      case 'provisioned-nodes':
        return <HearthNodesView />
      case 'racks':
        return <RacksView />
      case 'installs':
        return <InstallsTab />
      // ── Resources ───────────────────────────────────────────────────────
      case 'gpu':
        return <GpuView />
      case 'storage':
        return <ClusterStorageView />
      case 'storage-entries':
        return <HearthStorageView />
      case 'storage-load':
        return <StorageLoadView />
      case 'storage-osd-replacement':
        return <OSDReplacementView />
      case 'storage-ceph-actions':
        return <CephActionsView />
      case 'disks':
        return <MachineDisksPanel />
      case 'databases':
        return <DatabasesView />
      case 'caches':
        return <CachesView />

      case 'storage-health':
        return <StorageHealthView />
      case 'network':
        return <NetworkView />
      case 'network-links':
        return <NetworkLinksView />
      case 'network-interfaces':
        return <NetworkInterfacesView />
      case 'data-locality':
        return <WorkloadPlacementView />

      // ── Tuning ──────────────────────────────────────────────────────────
      case 'inference-models':
        return <InferenceModelsView />
      case 'inference':
        return <InferenceOverviewView />
      case 'kv-cache':
        return <InferenceView />
      case 'elastic-pools':
        return <VolcanoPoolsView />
      case 'mps':
        return <MpsView />
      case 'ptp':
        return <PtpView />
      case 'burst-buffer':
        return <BurstBufferView />
      case 'ksm':
        return <KsmView />

      // ── Operations ──────────────────────────────────────────────────────
      case 'capacity':
        return <CapacityView />
      case 'resilience':
        return <ResilienceView />
      case 'security':
        return <SecurityView />
      case 'alerts':
        return <AlertsView />
      case 'events':
        return <ClusterEventsView />
      case 'tasks':
        return <TasksView />
      case 'accounts':
        // `resolveRoute` never lands a non-admin here (ADMIN_ONLY_TABS); gated
        // here too as a second guard — the real authorization is server-side.
        return admin ? <AccountsView currentEmail={selfEmail} /> : null
      case 'passkeys':
        return <PasskeysPanel />
      case 'updates':
        return <UpdatesView />
      case 'settings':
        return <SettingsView />

      default: {
        // Compile error if a TabId above gains a member with no case here.
        const unhandled: never = tab
        return unhandled
      }
    }
  }

  function renderScreen(): ReactNode {
    if (tabs.length === 1) return renderTab(tabs[0])

    return (
      // Controlled, so the selected tab can live in the URL.
      <Tabs key={route.screen} value={route.tab} onValueChange={setPendingTab} className="gap-4">
        <TabsList className="grid h-auto w-full grid-cols-2 sm:inline-flex sm:w-fit sm:flex-wrap">
          {tabs.map((tab) => (
            <TabsTrigger key={tab} value={tab} className="text-xs">
              {t(`tab.${tab}`)}
            </TabsTrigger>
          ))}
        </TabsList>
        {tabs.map((tab) => (
          <TabsContent key={tab} value={tab}>
            {renderTab(tab)}
          </TabsContent>
        ))}
      </Tabs>
    )
  }

  return (
    <NavigationContext.Provider value={{ screen: route.screen, navigate, pendingTab }}>
      <Shell
        active={route.screen}
        title={titleKeys(route.screen).map((k) => t(k)).join(' · ')}
        description={t(`nav.${route.screen}.desc`)}
        onSignOut={() => {
          // logout() clears the in-memory token in its own `finally` even
          // when the call to authd fails — it re-throws then, but the token
          // is already gone. The UI must follow it to signed-out regardless:
          // staying 'signed-in' with no token would only 401 every screen.
          void logout()
            .catch(() => {})
            .finally(() => setSessionState({ phase: 'signed-out' }))
        }}
      >
        {renderScreen()}
      </Shell>
    </NavigationContext.Provider>
  )
}

export default App
