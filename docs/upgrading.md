# Upgrading

Four different things get called "upgrading" here, and they don't share a
procedure: moving today's kustomize install onto the Helm chart, moving from
one chart version to the next, moving an existing install across the
`v1alpha1` → `v1beta1` API freeze, and the parts still not covered. Each gets
its own section below.

Everything marked "verified" in this doc was run against either the live k3s
test cluster (read-only checks and `--dry-run=server` only — nothing on that
cluster was created, changed, or deleted) or a disposable local kind cluster
built and torn down for this purpose. Nothing here is inferred from the
manifests alone.

---

## 1. Migrating an existing kustomize install to Helm

The starting point: a `frame-controller-manager` installed with kustomize
(`make deploy-production`, or `make deploy` / `kubectl apply -k
config/default`) carries `app.kubernetes.io/managed-by: kustomize`, and no
Helm release exists yet.

If the cluster runs `config/overlays/production` rather than
`config/default`, taking it over with Helm needs the same per-namespace
Secret access in values — `rbac.managerSecretAccess.read` and `.write`
listing the namespaces bound in your `secret-access.yaml` — or its
FrameMachines lose their BMC credentials and its FrameServices their
Secrets. The overlay includes frame-provisiond, as the chart does with
`provisiond.enabled: true` (unless you uncommented the overlay's delete
patches: then set `provisiond.enabled: false`). `make helm-parity`
compares the chart with `config/default` only, not with that overlay.

The chart was deliberately built to make this migration possible: every
object it renders uses the same fixed `frame-` name kustomize's
`namePrefix: frame-` produces, instead of the usual Helm pattern of deriving
names from the release name. See "Resource names are a fixed `frame-`
prefix" in `charts/hearthrack/README.md` for the full reasoning — it is not
repeated here. That's what makes this the adoption command:

```bash
helm install frame charts/hearthrack -n frame-system --take-ownership \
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
helm install frame charts/hearthrack -n frame-system \
  --set image.repository=<current image> --set image.tag=<current tag> \
  --dry-run=server
```

fails, as expected, with:

```
Error: INSTALLATION FAILED: unable to continue with install: ServiceAccount "frame-controller-manager"
in namespace "frame-system" exists and cannot be imported into the current release: invalid ownership
metadata; label validation error: key "app.kubernetes.io/managed-by" must equal "Helm": current value is
"kustomize"; annotation validation error: missing key "meta.helm.sh/release-name": must be set to "frame";
annotation validation error: missing key "meta.helm.sh/release-namespace": must be set to "frame-system"
```

Adding `--take-ownership` to the same server-side dry run succeeds — Helm
renders the full manifest, the API server admits every resource under
`--dry-run=server`, and NOTES.txt prints normally. Afterwards, `helm list -n
frame-system` was still empty and the Deployment's `managed-by` label was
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
doing it for real: back up `frame-system` (Velero, or at minimum
`kubectl get -o yaml` every object in the namespace plus every CRD —
note that `NodeTuning` is cluster-scoped, so a namespaced dump misses both
the CRD and its CRs),
run the adoption command for real, then confirm
`kubectl -n frame-system get deploy frame-controller-manager -o
jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}'` now reads
`Helm` and `helm list -n frame-system` shows the release — and follow the
"Is it healthy?" checks in [runbook.md](runbook.md), which cover the leader
lease, the certificate, and the webhook CA match this doc does not repeat.

---

## 2. Chart-to-chart upgrades

```bash
helm upgrade frame charts/hearthrack -n frame-system \
  --set image.repository=<registry>/frame-controller \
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
   `helm get values frame -n frame-system -o yaml > values.yaml` captures what is running.
3. **Run two replicas** (`charts/hearthrack/values-production.yaml`): the manager serves
   admission and CRD conversion, and a single replica restarting makes every
   kind that has two versions unreadable for the duration (see the runbook, "The blast radius").
4. **Read the release notes for a CRD change.** `helm upgrade` applies the new
   CRDs and the new Deployment in the same release, and the old manager keeps
   serving `/convert` until the roll-out finishes.

Going back:

- `helm rollback frame <revision> -n frame-system` reverts the Deployment, RBAC
  and webhook configurations, **and re-applies the older CRD schemas**, because
  the CRDs are templates here. That is safe only while the older schema can
  still read everything stored. If the upgrade you are leaving added a field
  that objects now carry, the field disappears from reads straight away and the
  stored data is destroyed on the next write; if it moved the stored version
  (section 3), do not roll back.
- Check before you roll back, for every Hearthrack CRD, not only one:
  `kubectl get crd -o custom-columns=NAME:.metadata.name,STORED:.status.storedVersions | grep plume-labs.io`.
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
here. Section 3 is the first schema change to go through that mechanism, and
it is the one the choice was made for: the chart now ships two-version CRDs
with `conversion.strategy: Webhook` and a cert-manager-injected `caBundle`,
which Helm's magic `crds/` directory would have installed once and never
updated.

### `helm.sh/resource-policy: keep`

Every CRD is stamped with this annotation. Its effect on `helm upgrade` is
none — it only matters on `helm uninstall`, where it makes Helm skip
deleting the CRD (and, by extension, protects every CR of that kind from a
Kubernetes cascade delete). Verified this session: uninstalling the release
on the kind cluster removed the Deployment, RBAC, and webhook configuration
but left all eight `plume-labs.io` CRDs in place, and `helm uninstall`
printed each one under "kept due to the resource policy." Nothing about
`resource-policy: keep` is specific to upgrades — it is mentioned here
because "what happens to my CRDs" is the question people actually ask when
planning an upgrade, and the answer is the same regardless of how many
`helm upgrade`s came before the eventual `helm uninstall`.

---

## 3. API versions and the migration path

Hearthrack's API is frozen at **`v1beta1`**, in both `frame.plume-labs.io` and
`services.plume-labs.io`, on the eight kinds that existed at the freeze.
`v1beta1` is the storage version and the conversion hub; `v1alpha1` is still
served, is marked `deprecated: true`, and emits a warning on every read and
write naming what changed for that kind.

**`NodeTuning` is outside all of this.** It was added after the freeze, so it
has exactly one version, no `v1alpha1` to convert from, no conversion webhook,
and nothing in this section applies to it. The newer kinds have exactly one version
and no migration path. Only the six oldest
(FrameJob, FrameNode, FrameResourceQuota, FrameUser, SchedulingPolicy, FrameService)
serve `v1alpha1`.

**`v1` is deliberately not part of V1.** Hearthrack is in beta and needs
capability before it needs a stability promise it cannot yet keep; promotion
waits until `v1beta1` has survived real use, not until a date arrives.
Shipping V1 on `v1beta1` says that honestly, where a `v1` issued on schedule
would not. Concretely, what would justify promotion: `v1beta1` carried by
installs other than this project's own test cluster, for long enough that a
missing field or a wrong bound would have surfaced; the `parameters` maps
(see below) either bounded per-provider or accepted as permanently
out-of-guarantee; and `FrameUser`'s password hash moved out of the CR into a
`Secret`, because that move is a spec change on a `v1` kind and there is no
reason to spend a conversion on it later when it can be spent now. None of
those has happened.

### What the guarantee is

Within `v1beta1`:

- No field is renamed, removed, or given a new meaning.
- No validation is tightened. It may be loosened. One stated exception, made for
  security before the first release: a FrameJob that reads a Secret needs its
  namespace to be opted in (see the upgrade notes for that change).
- New optional fields, new status fields, new printer columns and new enum
  *values* may appear in any `v1beta1.z`. They require no conversion and old
  clients ignore them.
- Condition `type` strings are part of the contract. Every kind that has a
  controller writes `Ready`; its `reason` vocabulary is documented per kind
  in [crd-reference.md](crd-reference.md), and clients branch on it now that
  `status.phase` is gone.

Two carve-outs, both deliberate:

- **`spec.parameters` on `FrameJob` and `FrameService` is outside the
  guarantee.** The envelope is bounded — at most 64 keys, each value at most
  1024 characters — but the *meaning* of a key belongs to the pipeline or the
  provider, not to this API. A provider needing a breaking parameter change
  ships a new `spec.type` value rather than redefining an existing one's
  parameters.
- **The validation tightening happened at the version bump, and that was the
  point of doing it there.** `v1beta1` added bounds `v1alpha1` did not have
  (`rack`/`zone` length and pattern, a CEL `isIP()` on `spec.ip`, ceilings on
  `gpuCount`/`maxGPUs`/`queueWeight`, a length cap on `email`, form patterns
  on `pipeline` and `FrameService.spec.type`). Those are the last tightenings
  this API group gets; the rule above starts from here.

### Upgrading from `v1alpha1`

**Order matters, and getting it wrong is a full outage for the affected
kinds.** A two-version CRD declaring `conversion.strategy: Webhook` with
nothing answering `/convert` fails *every* read and write of that kind, not
just the conversions.

1. Roll out the manager that serves `/convert` — the image from this release.
   `helm upgrade` does both in one apply, which is fine because the CRDs are
   inert until something reads them; a kustomize install must not apply
   `config/crd/bases/` from a checkout whose manager image is not yet
   deployed.
2. Let cert-manager issue the webhook certificate and confirm the `caBundle`
   is injected into every CRD that serves a conversion webhook (the six that serve `v1alpha1`). `make helm-parity` proves the manifests
   agree; the cluster-side check is in [runbook.md](runbook.md).
3. Only then migrate the storage version.

Existing objects keep working from step 1 — the apiserver converts them on
read — but they are still *stored* at `v1alpha1` until something rewrites
them, and a version cannot be removed from a CRD while it appears in
`.status.storedVersions`.

> **Experimental.** This migration has been rehearsed on a throwaway Kind cluster
> only, never on a long-lived one. Back up first, and run the dry run before
> `--apply`. See [known-limitations.md](known-limitations.md).

```bash
./hack/migrate-storage-version.sh            # dry run, changes nothing
./hack/migrate-storage-version.sh --apply
```

Run it as a cluster administrator: it needs `patch` on every Hearthrack resource
*and* `patch` on `customresourcedefinitions/status`, and no shipped role
grants the second (deliberately — see
[deployment.md](deployment.md), "Running the storage-version migration").
[runbook.md](runbook.md), "Migrating the storage version", is the reference
for what the script does, including the kinds that have no objects at all and
are therefore never rewritten.

**One precondition the script cannot check for you: the Argo Workflows.**
Rewriting a FrameJob re-triggers its controller, which is wanted — see the
FrameJob note below — but if a completed job's Workflow has been
garbage-collected, the controller's `IsNotFound` branch creates a new one and
silently re-runs the job. List them first:

```bash
kubectl get framejobs -A \
  -o custom-columns=NS:.metadata.namespace,NAME:.metadata.name,WF:.status.argoWorkflowName
kubectl get workflows.argoproj.io -A
```

### What changed between `v1alpha1` and `v1beta1`

Nine changes, each announced by the deprecation warning on the version you
are leaving:

| Change | Effect on a `v1alpha1` client |
|---|---|
| `status.phase` removed from FrameJob, FrameNode and FrameService | Still readable at `v1alpha1`, computed from `status.conditions` on the way down. Never stored. Writing it has no effect. |
| `FrameJob.spec.namespace` removed | Ignored. The Argo Workflow is created in the FrameJob's own namespace. A read at `v1alpha1` returns the object's own namespace, not the value you set. |
| `TalosSecretReference.namespace` removed | Moot since 2026-09-27: TalosMachineConfig and TalosUpgrade are no longer served, in either version (see below). |
| `TalosSecretReference.name` now required | Same. |
| `FrameUser.spec.passwordHash` moved to `status.passwordHash` | Read-only at `v1alpha1`. A write that changes it is rejected by the validating webhook, and so is a full replace that omits it — omitting it would erase the credential. Set it through the `v1beta1` `frameusers/status` subresource. Reading it is unaffected — see below. |
| `FrameNode.spec.serviceClass` no longer accepts `""` | Omit the field instead; absence means unclassified. |
| `FrameJob.spec.serviceClass` and `spec.priority` default in the schema, not only in the webhook | Unchanged values (`LOW`, `medium`), but they are now applied before CEL rather than after. |
| The GPU / `serviceClass: LOW` constraint deleted | A GPU job at `LOW` is admitted. It was only ever enforced for three pipeline names, so it never applied to `training` — this project's own sample. |
| `topology.kubernetes.io/rack` on Nodes → `frame.plume-labs.io/rack` | Any selector you wrote on the old key must be updated. The controller removes the old key on reconcile. `rack` is not a well-known `kubernetes.io` key and that prefix is reserved for upstream. |

### Two client-visible breaks that are not schema changes

Both come from the SDK moving to `v1beta1` and are visible in the UI:

- **`JobSpec.namespace` now steers the request URL.** It used to be copied
  into the removed `spec.namespace` field and otherwise ignored; the SDK now
  uses it as the namespace the FrameJob is created *in*. This is the correct
  behaviour — the Jobs view's Retry button passes the original job's
  namespace, and ignoring it would silently relocate every retried job to the
  default — but it is a behaviour change for any caller that was passing a
  namespace it did not mean.
- **The two FrameJobs already stored on the test cluster will display
  `queued`, not `completed`, until they are re-reconciled.** They predate the
  change that made `Ready` track the lifecycle (F3): they carry a write-once
  `Submitted` condition, no `Ready` condition, and a `status.phase:
  Completed` that is not derivable from anything else in the object. The
  outcome is genuinely not in the object, and a projection that guessed it
  from `completionTime` would report an old *failure* as healthy, since the
  controller sets that field on both outcomes. The storage migration's
  rewrite forces the re-reconcile that restores the real answer.

### The deprecation policy

`v1alpha1` is served for at least **two minor chart releases** after the
release that introduced `v1beta1`, and is removed no earlier than the first
release in which every install this project knows about reports
`storedVersions: ["v1beta1"]`. The `deprecationWarning` on each `v1alpha1`
kind is the policy's only enforcement mechanism; it costs nothing and it is
what a client sees before the removal rather than after.

**Removal is a hand-run migration plus an explicit claim, not a version
bump.** `.status.storedVersions` only grows. The apiserver appends the
storage version the moment an *apply* makes that version storage — not when
an object is written at it — and nothing ever prunes the list. So dropping
`v1alpha1` from `spec.versions` requires running
`hack/migrate-storage-version.sh --apply`, whose final step patches
`status.storedVersions` to `["v1beta1"]`. That patch is a **claim** that
nothing remains stored at the old version. The script does what it can to
make the claim true and refuses to half-finish — it aborts rather than treat
a failed listing as "no objects", it refuses a CRD whose storage version is
not the one it is migrating to, and it exits non-zero if a CRD does not end
at a single stored version — but the apiserver does not verify it. If you
patch and you were wrong, the objects you missed are unreadable.

**The script has not been run against the live cluster.** It was rehearsed on
a throwaway Kind cluster carrying the pre-freeze CRDs plus copies of the live
cluster's nine objects, where all eight CRDs went `["v1alpha1"]` →
`["v1alpha1","v1beta1"]` on apply → `["v1beta1"]` after migration. The live
k3s test cluster still runs the pre-freeze operator and single-version
`v1alpha1` CRDs; the whole of section 3 is untried there.

### The one thing the deprecation window costs

**While `v1alpha1` is served, it is the only way to violate a `v1beta1`
bound.** CR schema validation runs against the *request* version, and
conversion-webhook output is stored **without re-validation**. So every bound
`v1beta1` adds that `v1alpha1` lacks — the `rack`/`zone` patterns, the
`isIP()` rule, the numeric ceilings, the `parameters` envelope — is
enforceable only against clients that already moved. A `v1alpha1` write can
still land an object that a `v1beta1` write would refuse, and the controller
will read it back through the hub as though it were valid.

That is a property of the window, not a defect in it, and it argues for
closing the window rather than for widening the rules — **with one exception,
and it is worth understanding why it had to be an exception.**

`FrameUser.status.passwordHash` is a `v1beta1` guarantee that could not be
left to the window. The field is credential material, and the whole point of
moving it onto `status` (F11) was that `patch frameusers` should no longer set
anyone's password. RBAC has no version dimension: `resources: [frameusers]`
covers every served version. So the paragraph above applied to it exactly as
it applies to a `maxLength` — a `v1alpha1` write of `spec.passwordHash`
travelled through conversion into `status.passwordHash` and was stored — and
the consequence was not an out-of-bounds string but any account's password,
set by anyone holding the editor tier. Worse, a plain `kubectl replace` at
`v1alpha1` that simply *omitted* the field erased the credential, needing no
ill intent and surfacing as a 401 much later.

The generic remedy — "move to `v1beta1`" — cannot work for a security
property, because the attacker chooses the version. So this one is enforced at
admission instead: the FrameUser validating webhook rejects any main-resource
write, at either version, that changes `status.passwordHash`, and
`matchPolicy: Equivalent` is what brings the `v1alpha1` request to it. Only
the `v1beta1` `frameusers/status` subresource can write the field.

The lesson generalises even if the mechanism does not: a bound that exists for
tidiness can wait for the window to close; a bound that exists for safety
needs a webhook, because schema validation is version-scoped and RBAC is not.
Nothing else `v1beta1` added is in the second category today.

It is also why the
same asymmetry bit in the other direction during the freeze: the apiserver
also declines to re-default conversion output, which made a `v1alpha1` status
patch on SchedulingPolicy evaluate a CEL rule against an absent
`spec.preemption` key. Every CEL rule in `api/` was surveyed for unguarded
scalar dereferences after that; `preemption` was the only one.

---

## 4. What is still not covered

- **The chart is versioned, but not yet published.** `Chart.yaml` is at
  `version: 1.0.0`/`appVersion: 1.0.0` since the `v1.0.0` release was
  prepared (2026-09-24), but nothing in this repository publishes it — no
  chart repository, no CI job — and `image.repository` still has no
  default because no operator image is published anywhere. Until the
  publication steps in `docs/release-v1.0.0-publication.md` are carried
  out, "upgrading" the chart means moving between two locally built
  versions, not pulling a release from a chart repository — the "one-command
  install from a published, versioned Helm chart" in the roadmap's V1
  definition of done has not happened yet.
- **Nothing has upgraded across the freeze for real.** Section 3's ordering,
  script and rollback story are rehearsed, asserted in the Kind e2e suite,
  and unexercised on any cluster that matters. Test against a disposable
  cluster first.
- **The new API groups are not frozen.** `services.plume-labs.io` got
  `v1beta1` alongside `frame.plume-labs.io` because `FrameService` is part of
  what the freeze covers, but S2–S4 (see [roadmap.md](roadmap.md)) will
  arrive at `v1alpha1` in their own groups and this section's guarantee will
  not apply to them until Phase E.

See [roadmap.md](roadmap.md) — Phase D's exit criteria ("a tagged `v1.0.0`
installs from a published chart on a fresh cluster, passes e2e, and survives
a manager failover and an upgrade from the prior release") is the bar this
document does not yet meet. Phase B's exit criteria, which closed the
schema-stability gap, is met.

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

## 2026-12-30 — Breaking: FrameJobs that read Secrets need a namespace opt-in

A container FrameJob that takes a value from a Secret
(`env[].valueFrom.secretKeyRef` or `envFrom[].secretRef`) is now admitted, and
its workload created, only in a namespace a cluster administrator has labelled
`frame.plume-labs.io/job-secrets=allowed`. This is a separate label from
`frame.plume-labs.io/job-volumes`. Before upgrading, list the namespaces whose
FrameJobs, or the clients that submit them, use Secrets, and label each one:

    kubectl label namespace <namespace> frame.plume-labs.io/job-secrets=allowed

Without it, a job not yet started stays `Submitted` with the condition
`SecretsAllowed=False`, whose message names the label, and the webhook refuses
new ones. Workloads that already exist keep running, and stored jobs stay
editable and deletable as long as `spec.container` is not changed. ConfigMap
references and pipeline jobs are not affected. Details:
[crd-reference.md](crd-reference.md), FrameJob.

## 2026-12-30 — FrameJob container pods locked down, volumes added

`spec.container` gains `activeDeadlineSeconds`, `nodeSelector` and
`volumes` (PVC or emptyDir), all optional: apply the CRD before the manager
or a new field is pruned. Every container pod now runs without a
ServiceAccount token and with seccomp `RuntimeDefault`: an image that calls
the Kubernetes API stops working as a FrameJob. A pod that mounts volumes is
also run with no privilege escalation and all capabilities dropped. A PVC
volume is refused unless a cluster administrator labels the namespace
`frame.plume-labs.io/job-volumes=allowed`. Workloads that already exist keep
their pod. Details and the
volume reach rule: [crd-reference.md](crd-reference.md), FrameJob.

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
`siderolabs/talos` Go dependency. FrameNode loses its Talos provisioning
half — `spec.disk`, `status.discoveredHostname`, `discoveredTalosVersion`,
`discoveredDisks`, `discoveredNICs`, and the CEL rule tying `disk` to a
complete `network` block — and keeps its classification half. A FrameNode
whose node is absent now reports `Ready.reason: AwaitingNode` instead of
dialling a maintenance API.

Upgrading an existing install:

1. Check nothing uses the two kinds:
   `kubectl get talosmachineconfigs,talosupgrades -A` must list nothing.
2. Roll out the new manager and CRDs. The FrameNode CRD's schema no longer
   carries the removed fields; the apiserver prunes them from any stored
   object on its next write.
3. Delete the two CRDs, which the new release no longer ships:
   `kubectl delete crd talosmachineconfigs.frame.plume-labs.io talosupgrades.frame.plume-labs.io`.
   Deleting a CRD deletes every object of that kind — step 1 is what makes
   this safe. Nothing does this for you: the chart stamps its CRDs with
   `helm.sh/resource-policy: keep` (`templates/crds.yaml`), so a
   `helm upgrade` leaves the two orphaned rather than removing them, and a
   kustomize `apply` never deletes what it no longer renders. Left behind,
   each still declares `conversion.strategy: Webhook` pointing at a
   `/convert` that no longer knows the kind.

## 2026-09-27 — Storage diagnostic fields (FrameMachine)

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
   with kustomize, `kubectl apply -f config/crd/bases/frame.plume-labs.io_framemachines.yaml`).
   Check it took: `kubectl get crd framemachines.frame.plume-labs.io -o jsonpath='{..occupancy.enum}'`
   lists `md-member` and `zfs-member`.
2. Then roll out the manager and the node agent DaemonSet.
3. Rolling back the agent alone is safe; rolling back the CRD while a new
   agent still runs brings the rejection back — roll the agent back first.

FrameDiskClaim refuses both new occupancies, as it refuses anything that is
not `free`.

## 2026-09-27 — Node-local storage stacks (FrameMachine)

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

## 2026-10-20 — frame-provisiond's media listener closed by default

The `frame-provisiond-media` Service — the media listener BMCs fetch
installer images from — is now `ClusterIP` in both install paths
(`config/provisiond/service.yaml`, so `config/default` and
`config/overlays/production`; and the chart). It was a `NodePort` fixed at
30581 on every node.

**If you provision machines, open it before or with the upgrade**, or every
`FrameInstall` waits for media its BMC cannot reach until the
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
  helm upgrade frame charts/hearthrack -n frame-system --reset-then-reuse-values \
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
NodePort it answers only on the node running frame-provisiond: if your
media URL names a different node, adding it breaks the URL. See
docs/deployment.md, "Exposing the media listener".

**If you never provision machines**, there is nothing to do beyond
`--set provisiond.media.nodePort=null` (with `--reset-then-reuse-values`
rather than `--reuse-values`, as above): the port closes, and a `FrameInstall` fails at once with a message saying the media
listener must be exposed and its URL set.
