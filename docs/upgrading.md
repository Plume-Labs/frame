# Upgrading

> A cluster installed as **Frame** (`frame.plume-labs.io`) starts with [Coming from Frame](#coming-from-frame).

Four different things get called "upgrading" here, and they don't share a
procedure: moving today's kustomize install onto the Helm chart, moving from
one chart version to the next, what the API guarantees across versions, and the parts still not covered. Each gets
its own section below.

Everything marked "verified" in this doc was run against either the live k3s
test cluster (read-only checks and `--dry-run=server` only — nothing on that
cluster was created, changed, or deleted) or a disposable local kind cluster
built and torn down for this purpose. Nothing here is inferred from the
manifests alone.

---

## 1. Migrating an existing kustomize install to Helm

The starting point: a `hearthrack-controller-manager` installed with kustomize
(`make deploy-production`, or `make deploy` / `kubectl apply -k
config/default`) carries `app.kubernetes.io/managed-by: kustomize`, and no
Helm release exists yet.

If the cluster runs `config/overlays/production` rather than
`config/default`, taking it over with Helm needs the same per-namespace
Secret access in values — `rbac.managerSecretAccess.read` and `.write`
listing the namespaces bound in your `secret-access.yaml` — or its
HearthMachines lose their BMC credentials and its HearthServices their
Secrets. The overlay includes hearthrack-provisiond, as the chart does with
`provisiond.enabled: true` (unless you uncommented the overlay's delete
patches: then set `provisiond.enabled: false`). `make helm-parity`
compares the chart with `config/default` only, not with that overlay.

The chart was deliberately built to make this migration possible: every
object it renders uses the same fixed `hearthrack-` name kustomize's
`namePrefix: hearthrack-` produces, instead of the usual Helm pattern of deriving
names from the release name. See "Resource names are a fixed `hearthrack-`
prefix" in `charts/hearthrack/README.md` for the full reasoning — it is not
repeated here. That's what makes this the adoption command:

```bash
helm install hearthrack charts/hearthrack -n hearthrack-system --take-ownership \
  --set image.repository=<the image currently running> \
  --set image.tag=<the tag currently running>
```

`--take-ownership` tells Helm to adopt existing objects that match by name
instead of failing on the conflict. Match the currently-running
`image.repository`/`image.tag` (and any other non-default values already in
effect — `replicaCount`, `metrics.secure`, etc.) on this first install, or
the adoption also changes the running configuration in the same step.

### What has been verified, and what has not

**Verified — structurally, on every commit.** `hack/helm-parity.sh` renders
both `helm template` and `kustomize build config/default`, diffs the
`kind|namespace|name` set, then diffs the full body of every shared
resource. CI fails the build if either side ever grows something the other
lacks, or if a shared resource's body drifts (a dropped RBAC verb, a changed
probe port, a missing `--leader-elect`). This is what makes the adoption
command above trustworthy in principle — see `charts/hearthrack/README.md`,
"Anti-drift check," for exactly what the script does and does not compare.

**Verified — this session, against the live test cluster, without mutating
it.** Running the adoption command as a server-side dry run against the
cluster that is actually running the kustomize install:

```bash
helm install hearthrack charts/hearthrack -n hearthrack-system \
  --set image.repository=<current image> --set image.tag=<current tag> \
  --dry-run=server
```

fails, as expected, with:

```
Error: INSTALLATION FAILED: unable to continue with install: ServiceAccount "hearthrack-controller-manager"
in namespace "hearthrack-system" exists and cannot be imported into the current release: invalid ownership
metadata; label validation error: key "app.kubernetes.io/managed-by" must equal "Helm": current value is
"kustomize"; annotation validation error: missing key "meta.helm.sh/release-name": must be set to "hearthrack";
annotation validation error: missing key "meta.helm.sh/release-namespace": must be set to "hearthrack-system"
```

Adding `--take-ownership` to the same server-side dry run succeeds — Helm
renders the full manifest, the API server admits every resource under
`--dry-run=server`, and NOTES.txt prints normally. Afterwards, `helm list -n
hearthrack-system` was still empty and the Deployment's `managed-by` label was
still `kustomize`: the dry run changed nothing.

**Verified — this session, but not on the live cluster.** A disposable local
kind cluster (created and deleted solely for this check) was used to run the
*real*, non-dry-run sequence once: `helm install` (fresh, no prior kustomize
objects to adopt) → CRDs present → cert-manager issues the webhook cert →
`helm upgrade` with changed values → `helm uninstall`. That confirms the
chart's install/upgrade/uninstall mechanics work end-to-end. It does **not**
confirm the adoption path specifically, because a fresh kind cluster has no
pre-existing kustomize objects to take ownership of.

**Not verified, and not attempted.** Actually running
`helm install --take-ownership` (without `--dry-run`) against the live test
cluster to adopt the real, running kustomize objects. That cluster runs
other workloads and this migration was explicitly out of scope for this
session — the dry-run evidence above is as far as this doc goes. Before
doing it for real: back up `hearthrack-system` (Velero, or at minimum
`kubectl get -o yaml` every object in the namespace plus every CRD —
note that `NodeTuning` is cluster-scoped, so a namespaced dump misses both
the CRD and its CRs),
run the adoption command for real, then confirm
`kubectl -n hearthrack-system get deploy hearthrack-controller-manager -o
jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}'` now reads
`Helm` and `helm list -n hearthrack-system` shows the release — and follow the
"Is it healthy?" checks in [runbook.md](runbook.md), which cover the leader
lease, the certificate, and the webhook CA match this doc does not repeat.

---

## 2. Chart-to-chart upgrades

```bash
helm upgrade hearthrack charts/hearthrack -n hearthrack-system \
  --set image.repository=<registry>/hearthrack-controller \
  --set image.tag=<new-tag>
```

This is the minimal form. For a running installation prefer `-f values.yaml`
(see "Before you upgrade" below): a bare `--set` resets every value not repeated.

**Verified this session**, on the same disposable kind cluster: upgrading a
running release with `--set replicaCount=2 --set
podDisruptionBudget.enabled=true` scaled the Deployment to 2 replicas and
created the PodDisruptionBudget immediately, and `helm history` showed a
second, `deployed` revision superseding the first.

A controller that reads SMART under an agent that does not yet makes
`StorageDegraded` and `DiskWearHigh` `Unknown` on solid-state disks until the
agent is rolled out too. Nothing open is touched.

### Before you upgrade, and going back

Not rehearsed end to end: the checklist below is derived from how the chart and
the CRDs are built, and each step says what it protects. An e2e that upgrades
N-1 to N and rolls back is on the production-readiness backlog
(production-readiness audit of 2026-11-18, item P0-5); until it exists, treat a
rollback as something to try on a disposable cluster first.

Before the upgrade:

1. **Take a Velero backup of the Hearthrack resources.**
   `deploy/resilience/velero-hearthrack.yaml` is an hourly `Schedule`, so either
   take the latest scheduled backup or start one now with
   `velero backup create pre-upgrade --from-schedule hearthrack-resources`, then
   check that `status.progress.itemsBackedUp` is not zero (the command is in the
   runbook, "Backup and restore"). A restore needs `restoreStatus`, or accounts
   lose their passkeys.
2. **Keep your values in a file** and upgrade with `-f values.yaml`, not a bare
   `--set`: `helm upgrade --set` without `--reuse-values` resets every value you
   did not repeat, including `replicaCount` and the webhook certificate settings.
   `helm get values hearthrack -n hearthrack-system -o yaml > values.yaml` captures what is running.
3. **Run two replicas** (`charts/hearthrack/values-production.yaml`): the manager serves
   admission, and a single replica restarting refuses every write for the
   duration (see the runbook, "The blast radius").
4. **Read the release notes for a CRD change.** `helm upgrade` applies the new
   CRDs and the new Deployment in the same release.

Going back:

- `helm rollback hearthrack <revision> -n hearthrack-system` reverts the Deployment, RBAC
  and webhook configurations, **and re-applies the older CRD schemas**, because
  the CRDs are templates here. That is safe only while the older schema can
  still read everything stored. If the upgrade you are leaving added a field
  that objects now carry, the field disappears from reads straight away and the
  stored data is destroyed on the next write; if it moved the stored version
  (section 3), do not roll back.
- Check before you roll back, for every Hearthrack CRD, not only one:
  `kubectl get crd -o custom-columns=NAME:.metadata.name,STORED:.status.storedVersions | grep hearthrack.com`.
  If one lists a version the older chart does not serve, the apiserver refuses
  the older CRD and the rollback fails midway; **roll forward** (fix or pin the
  newer release) instead.
- A rollback does not undo what the controllers did in the meantime
  (a drain, a Ceph flag, a disk replacement in progress): look at the Tasks and
  Ceph/OSD screens before and after.

### CRDs

This chart's CRDs are **not** in Helm's special `crds/` directory — they
live at `charts/hearthrack/files/crds/*.yaml` and are rendered by
`templates/crds.yaml`. That is a deliberate choice, not an oversight: Helm
installs the magic `crds/` directory once and never touches it again on
`helm upgrade`, which would make CRD schema changes (Phase B's whole
purpose — new fields, tightened validation, eventually a new version)
un-shippable through a normal upgrade. Rendering from `templates/` means
`helm upgrade` **does** apply CRD changes, the same as any other templated
resource. The full reasoning is in "CRDs are rendered from `templates/`, not
Helm's `crds/` directory" in `charts/hearthrack/README.md` — it is not repeated
here.

### `helm.sh/resource-policy: keep`

Every CRD is stamped with this annotation. Its effect on `helm upgrade` is
none — it only matters on `helm uninstall`, where it makes Helm skip
deleting the CRD (and, by extension, protects every CR of that kind from a
Kubernetes cascade delete). Verified this session: uninstalling the release
on the kind cluster removed the Deployment, RBAC, and webhook configuration
but left all eight `hearthrack.com` CRDs in place, and `helm uninstall`
printed each one under "kept due to the resource policy." Nothing about
`resource-policy: keep` is specific to upgrades — it is mentioned here
because "what happens to my CRDs" is the question people actually ask when
planning an upgrade, and the answer is the same regardless of how many
`helm upgrade`s came before the eventual `helm uninstall`.

---

## 3. API versions and the migration path

Hearthrack's API is frozen at **`v1beta1`**, in both `hearthrack.com` and
`services.hearthrack.com`, and serves no other version.

**`v1` is deliberately not part of V1.** Hearthrack is in beta and needs
capability before it needs a stability promise it cannot yet keep; promotion
waits until `v1beta1` has survived real use, not until a date arrives.
Shipping V1 on `v1beta1` says that honestly, where a `v1` issued on schedule
would not. Concretely, what would justify promotion: `v1beta1` carried by
installs other than this project's own test cluster, for long enough that a
missing field or a wrong bound would have surfaced; the `parameters` maps
(see below) either bounded per-provider or accepted as permanently
out-of-guarantee; and `HearthUser`'s password hash moved out of the CR into a
`Secret`, because that move is a spec change on a `v1` kind and there is no
reason to spend a conversion on it later when it can be spent now. None of
those has happened.

### What the guarantee is

Within `v1beta1`:

- No field is renamed, removed, or given a new meaning.
- No validation is tightened. It may be loosened. One stated exception, made for
  security before the first release: a HearthJob that reads a Secret needs its
  namespace to be opted in (see the upgrade notes for that change).
- New optional fields, new status fields, new printer columns and new enum
  *values* may appear in any `v1beta1.z`. They require no conversion and old
  clients ignore them.
- Condition `type` strings are part of the contract. Every kind that has a
  controller writes `Ready`; its `reason` vocabulary is documented per kind
  in [crd-reference.md](crd-reference.md), and clients branch on it now that
  `status.phase` is gone.

One carve-out, deliberate:

- **`spec.parameters` on `HearthJob` and `HearthService` is outside the
  guarantee.** The envelope is bounded — at most 64 keys, each value at most
  1024 characters — but the *meaning* of a key belongs to the pipeline or the
  provider, not to this API. A provider needing a breaking parameter change
  ships a new `spec.type` value rather than redefining an existing one's
  parameters.

---

## 4. What is still not covered

- **No stable chart release yet.** A `v*` tag publishes the chart to
  `oci://ghcr.io/hearthrack/charts/hearthrack` (`.github/workflows/build.yml`),
  but only a release candidate has been tagged. `image.repository` still has
  no default: set it to `ghcr.io/hearthrack/hearthrack-controller`.
- **The new API groups are not frozen.** `services.hearthrack.com` got
  `v1beta1` alongside `hearthrack.com` because `HearthService` is part of
  what the freeze covers, but S2–S4 (see [roadmap.md](roadmap.md)) will
  arrive at `v1alpha1` in their own groups and this section's guarantee will
  not apply to them until Phase E.

See [roadmap.md](roadmap.md) — Phase D's exit criteria ("a tagged `v1.0.0`
installs from a published chart on a fresh cluster, passes e2e, and survives
a manager failover and an upgrade from the prior release") is the bar this
document does not yet meet. Phase B's exit criteria, which closed the
schema-stability gap, is met.

## Coming from Frame

Until 2026-12-31 the API groups were `frame.plume-labs.io` and `services.plume-labs.io`, the
kinds `Frame*`, the namespace `frame-system`. A Kubernetes API group cannot be renamed, so
nothing upgrades in place, and the one-click updater cannot cross this version.
`hack/migrate-from-frame` copies the objects to the new groups and hands them the workloads
and volumes that exist: these are not recreated.

**What restarts.** An inference instance Hearthrack created (not an adopted one) reloads once,
because the names inside its pod template change. Everyone signs in again; passkeys and
passwords are kept. The console is closed and alerts are not relayed for the duration.

**What is not carried over.** Finished HearthJobs (saved to the backup only: a copy could run
again), an unanswered node tuning approval, a release's `verified` mark (release-sync checks it
again), and the provisiond images volume (images are built again). A cache instance stops the
tool: its StatefulSet cannot be relabelled.

1. Run the dry run from a checkout of this version, as a cluster administrator. It only reads,
   and lists what stands in the way: work in progress, or a CRD that may still store `v1alpha1`
   (the old version's `hack/migrate-storage-version.sh` settles that one).

   ```bash
   go run ./hack/migrate-from-frame -backup ~/frame-backup move
   ```

2. Back up the cluster (etcd, and Velero if you have it). If a GitOps tool applies the old
   manifests, stop it, without letting it prune.
3. Install the new kinds, and only them: `kubectl apply -k config/crd`.
4. Move. The tool stops the old version, saves every object to the backup directory (it holds
   password hashes: keep it private), copies, then changes owners. It can be run again after an
   interruption, with the same directory; after a rollback, name a fresh one. Read its notes: it
   says which of your own roles still name the old kinds, and what stays in `frame-system`.

   ```bash
   go run ./hack/migrate-from-frame -backup ~/frame-backup -context <name> -apply move
   ```

5. Install this version as on a new cluster ([deployment.md](deployment.md)); with Helm, add
   `--take-ownership`, for the Secrets already copied. Then sign in, and check that every node,
   machine and instance is `Ready`. Point Alertmanager at
   `hearthrack-alert-receiver.hearthrack-system.svc`, and your own manifests, dashboards
   (`hearthrack_*` metrics) and clients at the new names.
6. **To go back**, before step 7: `rollback` instead of `move`, then apply the old version's manifests.
   What was created or changed since step 5 is lost. It works without the
   backup directory too: the originals are in the cluster until step 7. Never delete a new object by hand to go
   back: it would take the workload it owns with it.
7. When satisfied, delete the old objects. **There is no way back from here.** The tool refuses
   while anything still belongs to an old object or names an old label, and unless every object
   is both copied and in the backup. Cut short, it is run again: no rollback
   is accepted once it has begun. It never deletes `frame-system`: it lists what is in it.

   ```bash
   go run ./hack/migrate-from-frame -backup ~/frame-backup -context <name> -apply cleanup
   ```

`hack/migrate-from-frame/e2e.sh` rehearses all of this on a throwaway Kind cluster, and CI runs
it. It has not proven GPUs, Ceph, BMCs, the real PostgreSQL operator, the console or the agent.

## 2026-12-31 — The updater also moves the console's HTTPS front

A console given a name by the guided installer has a second Deployment,
`hearthrack-console-tls`, on the console's own image. The updater moves it with
the `ui` component, through a new grant in `deploy/kubernetes/updater/rbac.yaml`.
A one-click update replaces images only and never applies that file.

- **No `hearthrack-console-tls` in `cluster-control`** (every install made
  before this version): nothing to do. Updates work without the grant.
- **With it**: run `kubectl apply -f deploy/kubernetes/updater/rbac.yaml`.
  Without the grant updates still succeed, but the HTTPS front keeps its old
  image, and the updater's log says so ("Skipped an optional workload").

## 2026-12-30 — Breaking: HearthJobs that read Secrets need a namespace opt-in

A container HearthJob that takes a value from a Secret
(`env[].valueFrom.secretKeyRef` or `envFrom[].secretRef`) is now admitted, and
its workload created, only in a namespace a cluster administrator has labelled
`hearthrack.com/job-secrets=allowed`. This is a separate label from
`hearthrack.com/job-volumes`. Before upgrading, list the namespaces whose
HearthJobs, or the clients that submit them, use Secrets, and label each one:

    kubectl label namespace <namespace> hearthrack.com/job-secrets=allowed

Without it, a job not yet started stays `Submitted` with the condition
`SecretsAllowed=False`, whose message names the label, and the webhook refuses
new ones. Workloads that already exist keep running, and stored jobs stay
editable and deletable as long as `spec.container` is not changed. ConfigMap
references and pipeline jobs are not affected. Details:
[crd-reference.md](crd-reference.md), HearthJob.

## 2026-12-30 — HearthJob container pods locked down, volumes added

`spec.container` gains `activeDeadlineSeconds`, `nodeSelector` and
`volumes` (PVC or emptyDir), all optional: apply the CRD before the manager
or a new field is pruned. Every container pod now runs without a
ServiceAccount token and with seccomp `RuntimeDefault`: an image that calls
the Kubernetes API stops working as a HearthJob. A pod that mounts volumes is
also run with no privilege escalation and all capabilities dropped. A PVC
volume is refused unless a cluster administrator labels the namespace
`hearthrack.com/job-volumes=allowed`. Workloads that already exist keep
their pod. Details and the
volume reach rule: [crd-reference.md](crd-reference.md), HearthJob.

## 2026-12-23 — The updater reads Ceph health

The updater refuses an unforced update while a CephCluster is not
`HEALTH_OK`. It reads CephClusters with a new grant in
`deploy/kubernetes/updater/rbac.yaml` (`list` on `cephclusters.ceph.rook.io`).
A one-click update replaces images only; it never applies that file. Apply it
by hand with this updater version:
`kubectl apply -f deploy/kubernetes/updater/rbac.yaml`.

Without it, the read is forbidden and every unforced update is refused with
`CephNotHealthy` ("health could not be read"). The console then offers
"Update anyway", with the version typed back, even when Ceph is healthy.
Rollback from the console stays unavailable until the file is applied: the
console never forces a rollback.

## 2026-09-27 — Talos removed

`TalosMachineConfig` and `TalosUpgrade` are gone, in both versions: types,
controllers, webhooks, RBAC roles, CRDs, the console panel, and the
`siderolabs/talos` Go dependency. HearthNode loses its Talos provisioning
half — `spec.disk`, `status.discoveredHostname`, `discoveredTalosVersion`,
`discoveredDisks`, `discoveredNICs`, and the CEL rule tying `disk` to a
complete `network` block — and keeps its classification half. A HearthNode
whose node is absent now reports `Ready.reason: AwaitingNode` instead of
dialling a maintenance API.

Upgrading an existing install:

1. Check nothing uses the two kinds:
   `kubectl get talosmachineconfigs,talosupgrades -A` must list nothing.
2. Roll out the new manager and CRDs. The HearthNode CRD's schema no longer
   carries the removed fields; the apiserver prunes them from any stored
   object on its next write.
3. Delete the two CRDs, which the new release no longer ships:
   `kubectl delete crd talosmachineconfigs.hearthrack.com talosupgrades.hearthrack.com`.
   Deleting a CRD deletes every object of that kind — step 1 is what makes
   this safe. Nothing does this for you: the chart stamps its CRDs with
   `helm.sh/resource-policy: keep` (`templates/crds.yaml`), so a
   `helm upgrade` leaves the two orphaned rather than removing them, and a
   kustomize `apply` never deletes what it no longer renders.

## 2026-09-27 — Storage diagnostic fields (HearthMachine)

`status.storage.observed[]` gains `wwn`, `byIdPath`, `model`, `rotational`,
`mountPoint`, `fsType` and `members`, and its `occupancy` enum gains
`md-member` and `zfs-member`. `status.inventory.drives[]` gains `firmware`,
`rotationSpeedRPM`, `linkSpeedMbps`, `temperatureCelsius`, `powerOnHours`
and `ssdEnduranceUsedPercent`; `status.inventory.storageControllers[]` is
new.

**Order matters: the CRD first, then the node agent.** The new fields are
additive and an old CRD would merely prune them, but the enum is not: a new
agent that publishes `occupancy: md-member` against the old CRD has its
whole `status.storage` write rejected (`Unsupported value`), so the
machine's disk list stops updating and `observedAt` freezes — on every node
with an md or ZFS member, which on a typical host is the system disk.

1. Apply the new CRD (`helm upgrade` renders it from `templates/crds.yaml`;
   with kustomize, `kubectl apply -f config/crd/bases/hearthrack.com_hearthmachines.yaml`).
   Check it took: `kubectl get crd hearthmachines.hearthrack.com -o jsonpath='{..occupancy.enum}'`
   lists `md-member` and `zfs-member`.
2. Then roll out the manager and the node agent DaemonSet.
3. Rolling back the agent alone is safe; rolling back the CRD while a new
   agent still runs brings the rejection back — roll the agent back first.

HearthDiskClaim refuses both new occupancies, as it refuses anything that is
not `free`.

## 2026-09-27 — Node-local storage stacks (HearthMachine)

`status.storage.local` is new: the node agent publishes the node's ZFS
pools (health, capacity, scrub, vdev tree, datasets), mdadm arrays (from
`/proc/mdstat`) and LVM (PVs, VGs, LVs), each with a `state` of `present`,
`absent` or `error`.

The field is additive: a new agent against the old CRD has it pruned, and
the rest of `status.storage` still lands, so the order is free this time.
Apply the CRD first anyway if you want the stacks to show from the first
agent cycle. The agent needs no new privilege, capability or mount: it
reads `/proc/mdstat` and `/sys/module/zfs` from its own view, and runs the
host's `zpool`, `zfs`, `pvs`, `vgs` and `lvs` (listing verbs only, fixed
argv, under the host's `timeout --foreground -k 2 10`) through the nsenter
it already uses. A command that outlives that (a `zpool status` blocked on
a suspended pool) is killed as a process group at 15 s; the group is
killed again as soon as the command returns, so a child that ignored the
host timeout's TERM does not live on; and the command is never started
again while any of its processes is alive: the stack is then published
`busy` with its last complete read and its `readAt`. The collection runs in
the background, so it never holds the agent's cycle; LVM is re-read every
5 minutes, ZFS and md every cycle. The host needs GNU coreutils `timeout`
(a missing one is reported as an explicit error, not as "no ZFS").

## 2026-10-20 — hearthrack-provisiond's media listener closed by default

The `hearthrack-provisiond-media` Service — the media listener BMCs fetch
installer images from — is now `ClusterIP` in both install paths
(`config/provisiond/service.yaml`, so `config/default` and
`config/overlays/production`; and the chart). It was a `NodePort` fixed at
30581 on every node.

**If you provision machines, open it before or with the upgrade**, or every
`HearthInstall` waits for media its BMC cannot reach until the
`MediaAttached` deadline:

- Helm — the old key `provisiond.media.nodePort` is removed, and any render
  that still carries it fails with this migration in the message: a values
  file setting it, a release that set it, and **every `--reuse-values`
  upgrade from the previous chart**, set or not — `--reuse-values` renders
  with the previous chart's `values.yaml` as defaults, and that file held
  `nodePort: 30581`. Upgrade with `--reset-then-reuse-values` (Helm
  3.14+: this chart's defaults, then the values you had set) and null the
  old key in the same command:

  ```bash
  helm upgrade hearthrack charts/hearthrack -n hearthrack-system --reset-then-reuse-values \
    --set provisiond.media.nodePort=null \
    --set provisiond.media.service.type=NodePort \
    --set provisiond.media.service.nodePort=30581
  ```

  `--reuse-values` with the same `--set`s works only if you never set
  `provisiond.media.nodePort` yourself: if you did, Helm drops your null
  while merging your old values and the previous chart's default brings the
  key back, so the render still fails.

  `--reuse-values` does not see the new `provisiond.media.service` defaults
  either; the chart reads an absent block as `ClusterIP`. Without a values
  file and without either flag, `helm upgrade` takes this chart's defaults
  plus the values you had set: unless you had set the old key yourself, the
  Service becomes `ClusterIP` without any error — open it in that same
  command if your BMCs used it.
- Kustomize — copy the commented patch from
  `config/overlays/production/kustomization.yaml` into your overlay and
  set `nodePort: 30581`. Render (`make diff-production`) and check the
  Service still reads `type: NodePort` before applying.

Keeping 30581 keeps your media URL valid. **Consider another port**: 30581
was the same on every Hearthrack install, so two Hearthrack clusters on one
management network — or anything else holding that port — collided. A new
port means updating the media URL with it (`provisiond.media.url`, or the
manager's `--provisiond-media-url` and provisiond's `MEDIA_URL`).

`externalTrafficPolicy: Local` is recommended for a new exposure (a
NetworkPolicy can then admit the BMC network by source address), but on a
NodePort it answers only on the node running hearthrack-provisiond: if your
media URL names a different node, adding it breaks the URL. See
docs/deployment.md, "Exposing the media listener".

**If you never provision machines**, there is nothing to do beyond
`--set provisiond.media.nodePort=null` (with `--reset-then-reuse-values`
rather than `--reuse-values`, as above): the port closes, and a `HearthInstall` fails at once with a message saying the media
listener must be exposed and its URL set.
