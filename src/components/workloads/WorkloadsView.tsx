import { ReactNode, useMemo, useState } from 'react'
import {
  CaretDown,
  CaretRight,
} from '@phosphor-icons/react'

import { Badge } from '@/components/ui/badge'
import { CardContent } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import { LiveStates } from '@/components/LiveStates'
import { PodDetailPanel, type PodSelection } from '@/components/workloads/PodDetailPanel'
import { isStaleRead, useLiveResource } from '@/hooks/useLiveResource'
import { useSession } from '@/hooks/useSession'
import { StatusBadge } from '@/components/StatusBadge'
import { createHearthrackClient, workloadWatchPaths } from '@/lib/hearthrack-sdk'
import { resolveSelection, type NamespaceNode, type WorkloadPod } from '@/lib/workloads'
import { useI18n } from '@/i18n/context'
import { PageHeader } from '@/components/Primitives'
import { useListWindow } from '@/components/ListWindow'

const hearthrack = createHearthrackClient()

/**
 * Every workload on the cluster: namespace → controller → pods, with a detail
 * panel per pod.
 *
 * Infrastructure namespaces are folded by default (see
 * `isInfrastructureNamespace` in `@/lib/workloads`) so what someone came for is
 * at the top. That is presentation only — RBAC is the real filter, and a
 * namespace this list has never heard of still appears if the apiserver
 * returns it.
 */
export function WorkloadsView() {
  const { t, tn } = useI18n()
  const { state, reload } = useLiveResource<NamespaceNode[]>(
    () => hearthrack.workloads.tree(),
    [],
    workloadWatchPaths(),
  )
  // Memoized on `state` itself (not derived inline) so its reference is
  // stable across re-renders that don't carry new data — both the selection
  // refresh below and the `visible` useMemo depend on it, and a ternary
  // recomputed inline defeats both.
  const tree = useMemo(() => (state.phase === 'ready' ? state.data : []), [state])

  const [showInfrastructure, setShowInfrastructure] = useState(false)
  const [query, setQuery] = useState('')
  const [open, setOpen] = useState<Set<string>>(new Set())
  const [selection, setSelection] = useState<PodSelection | undefined>()

  // Keeps the open panel's `selection` pointing at the pod and controller the
  // *latest* tree resolved, not the objects captured the moment the row was
  // clicked. Without this, a write performed from inside the panel itself —
  // scale, restart, delete — calls `reload()`, the tree refreshes, but
  // `selection` (set once, on click) never re-reads it: the panel's `key` is
  // pod identity only, so it does not remount, and every value the panel
  // renders straight from `selection.controller` (replica counts, readiness,
  // restart counts) goes stale the moment it changes on the cluster.
  //
  // Keyed on the tree's identity alone, so it cannot loop on its own output
  // (an unchanged selection is the same object, and setting it is a no-op). When the pod is missing from the refreshed tree —
  // the tree hasn't loaded yet, or the pod genuinely no longer exists — the
  // previous selection is kept rather than cleared, so a delete-in-progress or
  // a not-yet-caught-up watch doesn't yank the panel out from under the user;
  // `onClose` is still how the panel actually goes away.
  //
  // Done in the render that first sees a new tree (adjusting state while
  // rendering, keyed on the tree's identity) rather than in an effect, so the
  // panel never paints one frame of the previous tree's pod.
  const [seenTree, setSeenTree] = useState(tree)
  if (seenTree !== tree) {
    setSeenTree(tree)
    if (selection) setSelection(resolveSelection(selection, tree))
  }

  // The admin gate on the terminal tab. A courtesy, not a control: the
  // server refuses a non-admin whatever this renders.
  const { admin } = useSession()

  const q = query.trim().toLowerCase()
  const visible = useMemo(
    () =>
      tree
        .filter((ns) => showInfrastructure || !ns.infrastructure)
        .map((ns) => {
          if (!q) return ns
          return {
            ...ns,
            // A controller found by one of its pods shows those pods, as bare pods do, so
            // the pod searched for is never folded away behind its siblings.
            controllers: ns.controllers
              .map((c) =>
                c.controller.name.toLowerCase().includes(q) || ns.namespace.toLowerCase().includes(q)
                  ? c
                  : { ...c, pods: c.pods.filter((p) => p.name.toLowerCase().includes(q)) },
              )
              .filter((c) => c.pods.length > 0 || c.controller.name.toLowerCase().includes(q) || ns.namespace.toLowerCase().includes(q)),
            barePods: ns.barePods.filter(
              (p) => p.name.toLowerCase().includes(q) || ns.namespace.toLowerCase().includes(q),
            ),
          }
        })
        .filter((ns) => !q || ns.controllers.length > 0 || ns.barePods.length > 0),
    [tree, showInfrastructure, q],
  )

  const toggle = (key: string) =>
    setOpen((prev) => {
      const next = new Set(prev)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })

  const podRow = (pod: WorkloadPod, controllerName?: string) => (
    <button
      key={`${pod.namespace}/${pod.name}`}
      type="button"
      onClick={() =>
        setSelection({
          pod,
          controller: tree
            .find((n) => n.namespace === pod.namespace)
            ?.controllers.find((c) => c.controller.name === controllerName)?.controller,
        })
      }
      className="w-full flex items-center gap-3 pl-12 pr-3 py-1.5 text-left hover:bg-muted/50 font-mono text-xs"
    >
      <StatusBadge domain="pod" phase={pod.phase} iconOnly />
      <span className="flex-1 truncate">{pod.name}</span>
      {pod.restarts > 0 && (
        <Badge variant="outline" className="text-xs border-current text-destructive">
          {tn('wl.restarts', pod.restarts)}
        </Badge>
      )}
      <span className="text-muted-foreground w-24 truncate">{pod.nodeName || '—'}</span>
    </button>
  )

  return (
    <div className="space-y-6">
      <PageHeader state={state} onReload={reload}>
        {state.phase === 'ready' && (
          <CardContent className="space-y-3">
            <div className="flex flex-wrap items-center gap-4">
              <Input
                type="search"
                aria-label={t('wl.filter')}
                placeholder={t('wl.filter')}
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                className="max-w-xs text-xs"
              />
              <div className="flex items-center gap-2">
                <Switch
                  id="show-infra"
                  checked={showInfrastructure}
                  onCheckedChange={setShowInfrastructure}
                />
                <Label htmlFor="show-infra" className="text-xs text-muted-foreground">
                  {t('wl.showInfra')}
                </Label>
              </div>
            </div>

            <div className="border rounded-md divide-y">
              {visible.map((ns) => {
                const nsOpen = open.has(ns.namespace) || q !== ''
                return (
                  <div key={ns.namespace}>
                    <button
                      type="button"
                      onClick={() => toggle(ns.namespace)}
                      className="w-full flex items-center gap-2 px-3 py-2 text-left hover:bg-muted/50 text-xs"
                    >
                      {nsOpen ? <CaretDown size={12} /> : <CaretRight size={12} />}
                      <span className="font-mono font-medium">{ns.namespace}</span>
                      {ns.infrastructure && (
                        <Badge variant="outline" className="text-xs">
                          {t('wl.infra')}
                        </Badge>
                      )}
                      <span className="ml-auto text-muted-foreground">
                        {tn('wl.controllers', ns.controllers.length)} · {tn('wl.pods', ns.podCount)}
                      </span>
                    </button>

                    {nsOpen &&
                      ns.controllers.map((c) => {
                        const key = `${ns.namespace}/${c.controller.kind}/${c.controller.name}`
                        const cOpen = open.has(key) || q !== ''
                        return (
                          <div key={key}>
                            <button
                              type="button"
                              onClick={() => toggle(key)}
                              className="w-full flex items-center gap-2 pl-8 pr-3 py-1.5 text-left hover:bg-muted/50 text-xs"
                            >
                              {cOpen ? <CaretDown size={12} /> : <CaretRight size={12} />}
                              <Badge variant="outline" className="text-xs">
                                {c.controller.kind}
                              </Badge>
                              <span className="font-mono flex-1 truncate">{c.controller.name}</span>
                              <span className="text-muted-foreground">
                                {c.controller.readyReplicas}/{c.controller.desiredReplicas}
                              </span>
                            </button>
                            {cOpen && <PodList pods={c.pods} render={(p) => podRow(p, c.controller.name)} />}
                          </div>
                        )
                      })}

                    {nsOpen && ns.barePods.length > 0 && (
                      <div>
                        <div className="pl-8 pr-3 py-1.5 text-xs text-muted-foreground">
                          {t('wl.barePods')}
                        </div>
                        <PodList pods={ns.barePods} render={(p) => podRow(p)} />
                      </div>
                    )}
                  </div>
                )
              })}
            </div>
          </CardContent>
        )}
      </PageHeader>

      <LiveStates state={state} emptyLabel={t('wl.empty')} />

      {selection && (
        <PodDetailPanel
          // Keyed on pod identity so switching pods remounts the panel rather
          // than reusing it: without this, LogsTab's container/follow/previous
          // state survives the switch and the next fetch can carry a stale
          // container name into the new pod's request.
          key={`${selection.pod.namespace}/${selection.pod.name}`}
          selection={selection}
          admin={admin}
          onChanged={reload}
          onClose={() => setSelection(undefined)}
          stale={isStaleRead(state)}
        />
      )}
    </div>
  )
}

/** A DaemonSet has a pod per node: the pods of one controller grow with the cluster. */
function PodList({ pods, render }: { pods: WorkloadPod[]; render: (pod: WorkloadPod) => ReactNode }) {
  const list = useListWindow(pods, {
    label: 'wl.podFilter',
    text: (p) => [p.name, p.nodeName],
    rank: (p) => (p.phase !== 'Running' && p.phase !== 'Succeeded' ? 2 : p.restarts > 0 ? 1 : 0),
  })
  return (
    <>
      {list.filter && <div className="pl-12 pr-3 py-1.5">{list.filter}</div>}
      {list.rows.map(render)}
      {list.more && <div className="pl-12 pr-3 py-1.5">{list.more}</div>}
    </>
  )
}
