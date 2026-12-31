# Roadmap

Hearthrack is a **`v1beta1` beta**: the operator reconciles CRDs across two API groups (ten total; see [crd-reference.md](crd-reference.md) for which kinds have a controller and which don't) with webhooks, a conversion webhook and envtest coverage, the IaC under `deploy/` provisions the cluster, and the UI reaches the Kubernetes CRD API through the `hearthrack-uiproxy` sidecar, impersonating the signed-in person. `v1alpha1` is still served and deprecated on the eight kinds that predate the freeze — see [upgrading.md](upgrading.md).

Two things advance at once:

- **The V1 path** — clear the debt, go real-time, freeze the current API group, package it, release it. This is a narrowing exercise: no new capability enters V1.
- **New API groups** — a service catalog, SDN management, auto-update, and application management. Each lives in its own API group at `v1alpha1` so it can move without blocking the V1 freeze.

They are not fully independent. **The service catalog (S1) comes before the freeze**, because a catalog is the most likely thing to prove the core API wrong — service instances have to be counted by HearthResourceQuota, their workloads have to reach SchedulingPolicy, and HearthrackApplication has to bind to them. Freezing before learning that buys a conversion to v2 later.

The gate is narrow on purpose: the freeze waits for S1's *model* to settle, proven by one service type, not for all four types to ship. Otherwise V1 waits on KubeVirt.

Running both tracks with a single operator means alternating between them, not advancing both at once. Whichever gets attention, the other waits.

> **The OS decision moved on 2026-09-10: Talos is out, a custom Debian-based
> image is in (Ubuntu 24.04 LTS since 2026-09-29).** The Talos-shaped items — `TalosMachineConfig`,
> `TalosUpgrade`, and the provisioning half of `HearthNode` — were removed
> from the code on 2026-09-27; the auto-update track lost the mechanism it
> assumed. What survived, what died, and the order it was rebuilt in are in
> [provisioning.md](provisioning.md). **S3 has been rewritten to match;
> older items below still mention Talos as history.**

The bar for each phase is its **Exit criteria** — a phase is not done until those are demonstrable, not just coded.

> **Specs, plans and reviews.** `docs/superpowers/` was emptied on 2026-08-17 of
> everything dated before that day, leaving only the current plan. The paths
> cited below — and in `crd-reference.md` and `runbook.md` — therefore name
> files that no longer exist on disk. They are all still in git history:
>
> ```bash
> git log --diff-filter=D --name-only -- docs/superpowers/
> git show <sha>^:<path>
> ```

---

## Current state (baseline)

- ✅ 5 CRDs in `hearthrack.com`, frozen at `v1beta1`: HearthJob, HearthNode, HearthResourceQuota, HearthUser, SchedulingPolicy — with generated manifests and per-kind RBAC tiers (TalosMachineConfig and TalosUpgrade were the sixth and seventh until their removal on 2026-09-27)
- ✅ **NodeTuning**, an eighth kind in the same group, added **after** the freeze (17/08): cluster-scoped, `v1beta1` only, no webhook, no conversion, **no RBAC tiers**. Controller + a privileged node-agent DaemonSet (`cmd/agent`) that reports measured node state and performs approval-gated, one-node-at-a-time restarts. See [crd-reference.md](crd-reference.md) and [deployment.md](deployment.md)
- ✅ **HearthTask**, a ninth kind in the same group, added post-freeze (2026-09-08, per-user identity and tasks lot): namespaced, `v1beta1` only, no webhook, no conversion, **no controller** — a record of one mutating request the UI made through `hearthrack-uiproxy`, purged 7 days after it finishes. It does have RBAC tiers, unlike NodeTuning. See [crd-reference.md](crd-reference.md)
- ✅ **`HearthUser.spec.state`**, added post-freeze (2026-09-09, lot 0c): the
  first *field* added to a frozen kind, as opposed to a new kind alongside
  them. It is what makes deactivation non-destructive — the
  alternative was revoking every passkey, which is reversible only by
  re-enrolment in person. See [crd-reference.md](crd-reference.md).
- ✅ **`HearthTask.spec.target.subresource`**, added post-freeze (2026-09-09,
  lot 2): the second field added to a frozen kind, and the cheapest of them —
  `HearthTask` is `v1beta1`-only with no conversion webhook, so nothing is lossy
  and no conversion function exists to keep in step. It is what makes a shell
  opened in a pod (`create pods/<name>/exec`) distinguishable from a pod being
  created (`create pods/<name>`), without which the decision to record exec
  sessions had no visible effect. See [crd-reference.md](crd-reference.md).
- ✅ **Pod Security is enforced on the application namespaces** (2026-09-09,
  lot 2): `baseline`, pinned to `v1.29`, declared for `default` and
  `inference` (`deploy/kubernetes/pod-security/namespaces.yaml`). A site adds
  its own application namespaces in its own overlay, with the same labels and
  RoleBindings, and lists them in `workloads.extraOperableNamespaces` — see
  deployment.md, "Turning Pod Security on". A namespace owned by another chart
  is labelled out of band rather than declared, to avoid a server-side-apply
  ownership conflict. Infrastructure namespaces are deliberately exempt too — Ceph, the
  node-tuning agent, the CNI and node-exporter all need what `baseline`
  forbids. This is what earned back the `apps/deployments`
  `patch` grant removed on 2026-08-10 as "the single grant that turned the
  unauthenticated UI into cluster-admin": it is now bound by a `RoleBinding`
  into exactly the enforced namespaces — and so is the YAML editor's
  `update`/`patch`, which cluster-wide is the same escalation through a
  different door. Restart, scale and saving a manifest therefore work on
  application workloads and 403 on infrastructure ones; reads are untouched, so
  the console shows any workload's YAML anywhere and writes only where the
  policy is enforced. `pods/exec` is the one workload grant that stays
  cluster-wide, because a shell creates no pod — but it inherits the target
  pod's, so a shell in a privileged infrastructure pod is node root, which is
  why exec is admin-only and every session is recorded. `baseline` bounds host
  escape only, not a Secret mount, a command override or a service account
  swap — see [deployment.md](deployment.md), "Operating a workload: which tier
  gets what", for the residual reach that leaves open.
  It also repaired the Applications screen's Restart button, dead since that
  removal. The
  cluster-wide grant that the 2026-08-09 security review called for on *every*
  namespace is still not that — the exempt list is real and permanent. See
  [deployment.md](deployment.md), "Turning Pod Security on".
- ✅ **The cluster is operable from the console** (2026-09-09, lot 2): a
  workload tree, pod logs, an interactive shell, rollout restart, scale, delete
  a pod and an editable manifest — under the signed-in person's own identity,
  with every write recorded. Port-forward, resource creation, log download,
  cross-pod log search and batch actions are deliberately out
  ([the design](superpowers/specs/2026-09-09-lot2-workloads-design.md)). The
  terminal has **never been opened against the cluster**; see
  [deployment.md](deployment.md), "The check that has never once been run end
  to end". Two known gaps ship with it: `deploy/docker/nginx.conf` and
  `vite.config.ts` carry no automated test for the WebSocket upgrade path, and
  switching pods while a shell is open or a YAML edit is unsaved discards both
  silently, with no confirmation.
- ✅ Every CRD with a controller produces real cluster effects, with finalizers, Kubernetes Events and Prometheus metrics — all except HearthUser and HearthTask, neither of which is reconciled; see [crd-reference.md](crd-reference.md)
- ✅ Validating/defaulting webhooks + envtest coverage threshold ≥ 45% on `internal/controller`, tracked in CI
- ✅ UI (13 tabbed screens behind an Overview landing, plus a Tasks view) and SDK reach the Kubernetes API through the in-pod `hearthrack-uiproxy` sidecar, which impersonates the signed-in `HearthUser` — the direct-ServiceAccount-token path this bullet used to describe as "Prod" is gone; see [deployment.md](deployment.md)'s RBAC section. (Local development against a developer's own kubeconfig via `kubectl proxy` is a separate workflow, outside the deployed pod, but it is **not** unaffected, as this sentence claimed until 2026-09-08: the console now calls `currentSession()` before it renders anything, and `kubectl proxy` serves no `/auth`. `npm run dev` needs authd reachable too — a port-forward, or `AUTH_PROXY_TARGET`. See [development.md](development.md).)
- ✅ `deploy/` IaC: Ceph (RGW), Cilium/RDMA, Argo, monitoring, GitOps
- ✅ **authd is consumed.** Argon2id passwords, ES256 OIDC issuer with JWKS, usernameless WebAuthn, HearthUser store with a last-admin webhook guard — all merged and running in `cluster-control` since Stage 1. Stages 2 and 3 are done, by a different route than either was originally planned: Stage 2 was to configure the apiserver's `--oidc-issuer-url` to trust authd directly (native OIDC); instead, the `hearthrack-uiproxy` sidecar (replacing the `kubectl proxy` sidecar) validates authd's ES256 token itself and forwards the request to the apiserver as an impersonated user, which needs no apiserver flag. Stage 3 (switching the UI over) landed the same way: the UI now requires a session, and every request carries the impersonated identity through to RBAC. Native `--oidc-issuer-url` configuration remains a real follow-up — it belongs in the cluster's apiserver configuration (on k3s, `/etc/rancher/k3s/config.yaml`), not as an unfinished stage of this work, since it changes apiserver flags on a running control plane rather than anything this repository deploys. The login screen offers **both** password and usernameless passkey sign-in (`src/components/LoginView.tsx`), and enrolment is under System → Accounts and access (`src/components/PasskeysPanel.tsx`) — the rollout in [deployment.md](deployment.md) depends on it, because the bootstrapped first admin has `passwordAuth: disabled` and a passkey is the only credential it can ever acquire.
- ✅ Bare-metal provisioning on Ubuntu 24.04 LTS, Debian until 2026-09-29 (`HearthMachine` + `HearthInstall`, `internal/provision`). The Talos/Omni path (`deploy/talos`, `deploy/omni`, `deploy/pxe`, the two Talos CRDs, HearthNode's discovery half) was never executed and was removed on 2026-09-27; see [provisioning.md](provisioning.md) and [upgrading.md](upgrading.md).

---

## The V1 path

V1 means: a frozen, conversion-guaranteed API for `hearthrack.com`; live status instead of polling; and a repeatable, secured release. It does **not** mean per-user authentication — see the RBAC note in Phase B.

> **NodeTuning broke the "no new capability enters V1" rule**, and this is the record of it rather than a retroactive justification. A kind was added to the frozen group after the freeze. The freeze itself is intact — no existing kind changed, and NodeTuning has no `v1alpha1`, so nothing had to convert — but the narrowing discipline was not. What it costs is listed below, and each item is V1 work now, not post-V1:
>
> - **No RBAC tiers.** The other eight kinds have viewer/editor/admin `ClusterRole`s; NodeTuning has none. Writing a NodeTuning plus annotating a node rolls the cluster's kubelets, so this is the sharpest of the four.
> - **The Helm chart does not ship the agent.** `charts/hearthrack/` installs the CRD and the controller's RBAC, but the DaemonSet lives only in `deploy/kubernetes/base/node-tuning-agent/`. A pure `helm install` therefore gives you a kind nothing can satisfy: every node sits `Drifted` forever with no agent to observe it.
> - **No `Ready` condition.** Status is a per-node `phase`, which is the pattern the API conventions and this project's own CRD reference argue against.
> - **No UI or SDK surface.** `HearthrackClient` covers six of nine kinds.

### Phase A — Clear the debt ✅ DONE

Nothing here is new capability. It removes claims the code no longer backs, and proves the claims it does.

- [x] Delete `deploy/api/openapi.yaml`. It documented a REST API on `localhost:4000` served by an Express server that was removed. Keeping a spec for an API that does not exist is worse than having no spec. `PRD.md` described the same absent server and was corrected with it — the CRDs are the API, and their OpenAPI schema is served by the apiserver from the kubebuilder markers.
- [x] HearthResourceQuota's scheduler queue limits: **cut**. The controller already projects `corev1.ResourceQuota` into every matching namespace; `SchedulingPolicy` already reconciles Volcano/YuniKorn queues. Duplicating the ceiling into a queue makes two resources authoritative for one number, and no caller asked for it. Settling the CRD also turned up a real defect: `maxJobs` was projected as a pod quota, so a single HearthJob fanning out through its ArgoWorkflow could exhaust the whole service class. It now maps to the object-count quota `count/hearthjobs.hearthrack.com`.
- [x] Extend the Kind e2e suite to cover each CRD. It covered manager startup, the metrics endpoint, cert-manager provisioning and webhook CA injection; it now runs one spec per CRD against a real apiserver, 12 of 12 green. Writing them found a defect no unit test could: the HearthNode validating webhook demanded a network before discovery, which made node provisioning unreachable through the API. The six sample CRs were `# TODO(user)` stubs that fail validation, so the documented `kubectl apply -k config/samples/` smoke test could not have worked either; they are real now, and HearthUser has one.
- [x] `make lint` is green. The reported 21 was itself understated — golangci-lint caps at three per category, so each fix uncovered more of the same. Two deprecations are deliberately not migrated and carry a `nolint` with its reason: `GetEventRecorderFor`'s replacement returns the newer events API with a different signature, touching all seven reconcilers and every event-asserting test, and Talos's `LifecycleClient` is a raw gRPC stub whose adoption means reimplementing the error-shape handling the upgrade path's idempotency guard reads. Both are behaviour changes wearing a linter's clothes.
- [x] Document HearthUser and correct the CRD count. Writing the reference entry first, then fixing the count, turned up that not every "six" was wrong in the same direction: six of the seven CRDs have controllers (HearthUser has none), all seven have validating webhooks but only two have defaulting, and the docs stated each of those as "all six".
- [x] Close the SDK's coverage gap. `hearthrack-sdk.ts` read and wrote four kinds; TalosMachineConfig and TalosUpgrade appeared nowhere in `src/`, so the two CRDs driving node OS configuration and upgrades had no control-plane surface and `kubectl` was the only way to see whether a patch had landed. `hearthrack.talos` now lists both and a read-only panel on the Nodes screen shows each operation's outcome. Issuing one is left to the provisioning wizard, which already holds a node's endpoint and secret. HearthUser stays out: it is authd's record, not a control-plane resource.
- [x] Install the HearthUser CRD on the test cluster. Done by redeploying the operator rather than applying the CRD alone: the deployed `ValidatingWebhookConfiguration` also predated the type, so a bare CRD apply would have given authd a store with **no last-admin guard in front of it**. `hearthusers` and `hearthservices` are now installed and the operator runs `hearthrack-controller:3eedbbd`. authd still has no consumer — that is Stages 2 and 3 — but it is no longer writing into a void.

**Exit:** no document describes an API that does not exist, and every CRD is proven spec → cluster effect → status on Kind in CI.

### Phase B — Freeze the API, lock RBAC ✅ DONE

> `v1alpha1` and its conversion webhook, described below as they shipped, were removed on 2026-12-31 with the move to the `hearthrack.com` groups.

**Was gated on S1**, and S1 part 1 landed first as intended. See S1 under "New API groups" below for what implementing the inference type proved the core needed.

- [x] Freeze field names and semantics; remove speculative fields — `status.phase` on three kinds, `HearthJob.spec.namespace`, `TalosSecretReference.namespace`, `HearthNode.spec.serviceClass: ""`, and the GPU/`serviceClass: LOW` constraint that only ever ran for three pipeline names
- [x] Fold in whatever S1 proved the core needs — `HearthService` gets a `serviceClass` → `PriorityClass` mechanism symmetric to `HearthJob`'s, hoisted into `internal/scheduling` so the two cannot drift; `HearthResourceQuota` needed no API change and gained the usage projection its status always implied
- [x] Introduce `v1beta1` with a conversion webhook and a documented storage version — both groups, all eight kinds, `v1beta1` as storage and hub
- [x] Add CRD field validation (CEL / kubebuilder markers), printer columns, defaults — and `status.observedGeneration` on all eight, which is what makes the round trip lossless without an annotation escape hatch
- [x] Write a deprecation and migration policy — [upgrading.md](upgrading.md), "API versions and the migration path". **`v1` is not part of V1.** Hearthrack is still in beta and needs capability before it needs a stability promise it cannot yet keep; promotion waits until `v1beta1` has survived real use, and that document says what would justify it. Shipping V1 on `v1beta1` says that honestly, where a `v1` issued on schedule would not.
- [x] Lock the viewer/editor/admin RBAC tiers to the final schema, and extend them to the new API groups as those land — 24 per-kind tiers across both groups, `verbs: ['*']` replaced by an explicit list with no effective change to anything bound, and `HearthUser` given the tiers it never had. `services.hearthrack.com` was already covered; **S2–S4 will need the same treatment as they land, and that is Phase E, not a gap here.**

**On what RBAC means in V1.** When this phase shipped, the tiers existed as manifests but the UI authenticated with a single ServiceAccount token, so the tiers were not enforced against any human. V1 delivered *correct, frozen, tested tiers* and said so plainly rather than advertise RBAC it did not enforce. **Per-user enforcement has since shipped**, post-V1 as scoped here, in the 2026-09-08 per-user identity and tasks lot: authd Stages 2 and 3 are done (see "Current state" above), and every tier is now reached through a `hearthrack:` group an impersonated `HearthUser` carries, not through the ServiceAccount — see `docs/deployment.md`'s RBAC section for the enforcement model and the rollout order.

**Pre-freeze cleanup (done ahead of the phase proper).** A survey of `hearthrack.com/v1alpha1` turned up several fields worth cutting or hardening before conversion makes that expensive. Landed: `HearthNode.Spec.ServerClassRef`/`Status.ProviderID`/`Status.TalosVersion`/`Status.LastHeartbeat`, `HearthJob.Spec.Name`, `SchedulingPolicy.Spec.GangScheduling`, and `TalosUpgrade.Spec.PreserveData` removed (each had no reader anywhere in the controller, SDK, or UI — a follow-up review found the first pass had missed two *writers*, `test/e2e/e2e_test.go` and `deploy/samples/test-cluster/workloads.yaml`, both now fixed); CEL/kubebuilder validation pushed down for most rules a webhook already enforced in Go (conditional-required HearthNode network fields including a real `isIP()` check on `network.dns[*]`, `SchedulingPolicy` preemption/priorityClass, `HearthResourceQuota`'s at-least-one-limit rule, `TalosMachineConfig`'s configPatch/configPatchRef oneof, `host:port` — IPv6 included — and image-tag patterns); printer columns added to the four kinds that had none (`SchedulingPolicy`, `HearthResourceQuota`, `TalosMachineConfig`, `TalosUpgrade`). **The GPU/`serviceClass:LOW` conflict was deliberately *not* pushed into CEL**, unlike the others: the webhook only enforces it for pipelines in a known-list and returns early with a warning for everything else (including `training`, this project's own sample and e2e pipeline), so a CEL mirror rejected objects the webhook has always accepted and would have permanently stranded stored ones. Phase B resolved it by deleting the constraint outright (F8) rather than repairing the bypass — see docs/superpowers/specs/2026-08-09-frame-api-freeze-inventory.md. **`GangScheduling` specifically:** it was validated (required `queueName` alongside it) and shown in the UI, but no controller ever created a Volcano/YuniKorn `PodGroup` or set a `minMember` — the field gated an input-shape rule with zero cluster-side effect. Gang scheduling is unimplemented. It belongs on `HearthJob`, not `SchedulingPolicy`, when someone builds it — gang scheduling is a property of the job being scheduled, not of the queue/priority policy it schedules through. Left alone: renames (e.g. `HearthJob.Spec.ServiceClass` vs `HearthNode.Spec.ServiceClass` enum asymmetry, `HearthJob`'s `"Submitted"` condition-type outlier), the `status.phase`-vs-conditions-only split across kinds, the missing top-level `observedGeneration`, the cross-namespace reach of `TalosSecretRef.Namespace`/`HearthJob.Spec.Namespace` (form-validated now, but whether the controller should be allowed to act across namespaces at all is this phase's RBAC-tier question, not a pre-freeze one), whether `TalosSecretReference.Name` should become `Required` (an early draft did this by accident; reverted), and the HearthJob GPU/LOW bypass above — all deferred to this phase's own design work. Full detail, including a Fix Round 1 section covering a review pass's findings, in `.superpowers/pre-freeze-cleanup-report.md`. **Every item on that deferred list was resolved by the freeze**: the `ServiceClass` enum asymmetry became one shared type, the `Submitted` condition became `Ready`, `status.phase` is gone from all three kinds that had it, `observedGeneration` is on all eight, both cross-namespace reaches were removed outright rather than RBAC-narrowed, `TalosSecretReference.Name` is `Required`, and the GPU/LOW rule was deleted. The decision record for each is `docs/superpowers/specs/2026-08-09-frame-api-freeze-inventory.md`.

**Exit: met.** `v1beta1` is the storage version in both groups, `v1alpha1` is served and deprecated with a per-kind warning naming what changed, conversion is tested at three layers — a fuzzed round-trip per kind, envtest specs writing at one version and reading at the other against kustomize-rendered CRDs, and a Kind e2e spec through a real apiserver with a cert-manager-injected CA — and the storage migration is scripted and asserted. The upgrade path is in [upgrading.md](upgrading.md). Full decision record: `docs/superpowers/specs/2026-08-09-frame-api-freeze-inventory.md`; the implementation: `docs/superpowers/plans/2026-08-09-frame-api-freeze.md`.

**Two things this phase deliberately did not do.** `HearthUser`'s password hash moved from `spec` to `status`, not into a `Secret` — the right destination, and a real design change (authd's store gains a second object to keep consistent, and the last-admin webhook guard would have to survive a partially-written pair). Measuring it against a real apiserver also showed the move buys *write* protection and not confidentiality: a status subresource splits writes, not reads, so `get hearthusers` still returns the hash and must be treated as equivalent to holding every password. And `HearthJob.spec.namespace` was removed rather than gated on a `SubjectAccessReview`; the SAR is the correct multi-tenant answer and needs `AdmissionRequest.UserInfo` plumbed into a raw `admission.Handler`, a `create subjectaccessreviews` grant, and a fail-closed story. Removal got there first and is strictly safer.

**What the whole-branch review found that twenty-four per-task reviews could not.** Two earlier tasks each held half a sentence and nobody joined them: one measured that moving `passwordHash` to `status` protects it from an editor's writes, the other stated that the `v1alpha1` write path can violate any `v1beta1` guarantee because validation runs against the *request* version and conversion output is stored without re-validation. Together those mean the protection was unreachable — proven on a real apiserver, an editor holding only `patch hearthusers` could overwrite any account's hash by writing at `v1alpha1`, and a `replace` omitting the field wiped the credential silently. Closed by a validating webhook that refuses every write of `status.passwordHash` outside the subresource, with `matchPolicy: Equivalent` now explicit rather than inherited: flipping it to `Exact` reopens the hole with one field, and that is pinned by a spec.

The same review found the conversion round-trip specs were comparing `f(x)` with `f(f(x))` — idempotence, not fidelity — so deleting a whole field from a `ConvertFrom` left all seven green, including the only assertion guarding the HearthUser bijection. Both are the recurring shape of this phase: the code was right and the thing meant to prove it was not.

**And one thing it has not yet done anywhere it matters:** none of this is deployed. The live k3s test cluster still runs the pre-freeze operator with single-version `v1alpha1` CRDs, and `hack/migrate-storage-version.sh` has been rehearsed on a throwaway Kind cluster only.

**Open, and not blocking the merge.** The editor tier can still promote an account to `role: admin` — the webhook guards demotion, and C1 closed the other half of that takeover. `make test-e2e` is not in CI, and it is now demonstrated that a fully green unit and envtest suite is compatible with an operator broken for every existing client, so the e2e is the only automated guard on both the shipped conversion stanza and C1's RBAC premise. `helm upgrade` applies the two-version CRDs before the new manager serves `/convert`, which `upgrading.md` currently says is fine. And authd's availability is now coupled to the operator's `/convert` with nothing sequencing them. *Update 2026-11-19: the first two are closed. The `HearthUser` admission webhook now refuses a role change, a create with `role: admin`, an email change and the delete of an admin unless the requester is already in `hearthrack:admins` (or `system:masters`), and `hearthuser-editor-role` is not in the editor tier (specs in `hearthuser_webhook_test.go`, "refuses an operator promoting themselves to admin"). The e2e runs in CI (`test-e2e.yml`, plus the quickstart and upgrade jobs).*

### Phase C — Real-time

Runs in parallel with Phase B: it changes the SDK surface, not the CRD schemas.

The previous roadmap called for an "SSE/Watch endpoint". There is no server left to host one. The apiserver the UI already talks to serves watch streams natively (`?watch=true`, chunked), so this is a client change with nothing new to deploy.

It also called the current behaviour polling. It was not: `useLiveResource` fetched once and offered a manual `reload`, so outside the provisioning wizard's own loop **nothing in the UI ever refreshed itself**. A job that finished stayed running on screen until someone reloaded the page.

- [x] Watch streams in `src/lib/k8s-watch.ts`, read straight off the apiserver
- [x] Handle `resourceVersion` expiry with a re-list, reconnect with backoff, and fall back to an interval when a watch cannot be established at all
- [x] Convert the screens that change fastest first: HearthJobs (phase transitions), HearthNodes (plus the core `Node` its status mirrors), Events
- [x] Convert the remaining screens that read live cluster state. Twenty-two views, each given the mechanism its data actually supports: a watch for Kubernetes objects, an interval for metrics and proxied third parties, chosen per screen from how fast the thing moves. The split needed one correction — a fetcher reading both an object and a metric needs both, or its gauges freeze until an object changes, which is the failure the split existed to prevent.

A watch here is a change signal, not a data source: an event re-runs the fetch the view would have run anyway, rather than applying deltas to a local cache. Every view keeps its existing mapping code, at the cost of one list per change — free at this scale, and the note in `k8s-watch.ts` says what to do if a screen ever watches something that churns per second.

**Exit:** a HearthJob phase transition appears in the UI with no reload, and killing the stream mid-flight recovers on its own.

### Phase D — Production hardening and release

- [x] Packaging: a versioned Helm chart at `charts/hearthrack/`, covering the operator (the UI and authd stay on the kustomize manifests under `deploy/kubernetes/`). Two decisions are load-bearing and documented in the chart's README so a later reader does not "fix" them. **CRDs render from `templates/`, not Helm's magic `crds/` directory**, because that directory installs once and is never touched again on upgrade — and Phase B is nothing but schema evolution; `helm.sh/resource-policy: keep` is what protects a user's CRs on uninstall. **Default rendering reproduces kustomize's object names exactly**, so an existing `make deploy` install can be adopted with `helm install --take-ownership` rather than torn down. `hack/helm-parity.sh` is the guard on that second claim: it diffs the chart's rendering against `kustomize build config/default` by name *and by content*, and runs in CI.
- [x] Cert-manager-backed webhook TLS verified in-cluster. Both Certificates Ready with 90-day validity and renewal at 60; the `caBundle` in both webhook configurations byte-matches the issued CA; SANs correct. The real proof is a server-side dry-run apply succeeding — with `failurePolicy: Fail` on all webhooks, a verdict coming back at all means the apiserver completed the TLS call. Turned up one oddity: `hearthrack-metrics-certs` is issued and auto-renewed but mounted nowhere, because the metrics cert patch is commented out in `config/default` — dead weight that looks load-bearing.
- [x] HA manager validated under failover. Force-deleting the leader (no graceful lease release, the worst case) gives **takeover in 16s**, consistent with controller-runtime's 15s lease duration; the new leader restarts every controller and reconciles all existing CRs immediately. **Admission is never interrupted**: both replicas serve the webhook regardless of which holds the lease. That last point is the actual argument for two replicas — a 16s reconcile pause is unremarkable, but at one replica the same 16s is a window where nobody can write a Hearthrack CR at all.
- [x] Backup/restore (Velero) exercised — backup, delete, restore of a Hearthrack CR returns it spec-identical and the controllers reconcile it back to `Ready` unaided. Recipe in the runbook, including the insistence on checking `itemsBackedUp`: a selector matching nothing completes green, and months of backups have already been lost to exactly that. **The checkpoint and IPMI-watchdog paths in that original bullet were not exercised** and are not covered by e2e.
- [x] Security review — `docs/superpowers/reviews/2026-08-09-security-review.md`. **2 Critical, 11 Important, 16 Minor.** The Criticals are one finding in two parts: the control plane is an unauthenticated path to node root. nginx blanket-proxies `/api/` and `/apis/` to a `kubectl proxy` sidecar carrying the UI's ServiceAccount, with no authentication — the Bearer-token plumbing exists in the client but nothing sets it, so the credential is attached server-side and there is neither a token to steal nor one to revoke. That SA holds `pods/proxy` and `patch deployments.apps` cluster-wide, and with no PodSecurity enforcement anywhere the second reaches node root. No Ingress, so not reachable from the WAN — but `jupyterhub` and `acme-sandbox` run on the reviewed cluster, so anything already inside can reach it. The proper fix is authd Stages 2–3, which are post-V1; containment before then is narrowing `pods/proxy` to `services/proxy` with `resourceNames` and a default-deny NetworkPolicy on `cluster-control`. **This is an open posture decision, not a scheduled task.** The review also found the secret-logging sweep genuinely clean across 108 log sites, 20 Event calls and every status assignment.
- [x] Docs: install guide and values reference in `docs/deployment.md`, migration and upgrade in `docs/upgrading.md`, operations in `docs/runbook.md`, API in `docs/crd-reference.md`.

**Two things the NetworkPolicies taught us, worth keeping.** They were broken twice over — allowing port 443 while the webhook listens on 9443, and sourcing from a `namespaceSelector` that a k3s **host-process** apiserver can never match. Either one, with `failurePolicy: Fail` on all the webhooks, turns enabling the policy into a cluster-wide CR write outage. Both were found independently by the chart review and the security review, and the second survived a first fix round: a port fix that leaves an unmatched source is not a fix. They stay off by default.

**Exit:** a tagged `v1.0.0` installs from a published chart on a fresh cluster, passes e2e, and survives a manager failover and an upgrade from the prior release. **Not met, and blocked on one thing outside this phase.** The first half is now unblocked — Phase B shipped `v1beta1`, so there is a frozen version to tag. The second is not: nothing can be published until local `main` reaches GitHub, for which no working credential exists (see the release chain under S3). Everything the phase can deliver without that is delivered.

---

## New API groups

Four capabilities that Hearthrack does not have. Each gets its own API group at `v1alpha1`, versioned independently of `hearthrack.com`, so building them never blocks the V1 freeze. Each gets its own spec before any code.

Four of these requests share one shape — *declare a desired resource, a controller provisions it, a consumer binds to it*. Databases, queues, inference servers and VMs are not four projects; they are four types in one catalog.

### S1 — Service catalog (`services.hearthrack.com/v1alpha1`)

Declarative provisioning of service instances with a lifecycle and credential binding: **inference, database, queue, VM**.

**This is the one new group that precedes the V1 freeze**, and it is sliced so that only its first part does:

1. ✅ **Done. The model + inference** — the instance/binding shape, and one type implemented against it. Designed in `docs/superpowers/specs/2026-08-08-frame-service-catalog-design.md`: one generic `HearthService` CRD, a Go provider per type, per-type parameter schemas validated at admission, and a stated compatibility boundary around `parameters`. Today `InferenceView` reads llama.cpp metrics from Prometheus — monitoring only, no provisioning. Managing inference means declaring a model server and having Hearthrack stand it up. This part gates Phase B: whatever it proves the core API needs must land before the freeze. See "What implementing S1 proved" below for the answers.
2. **Database, queue, VM** — further types on a settled model. These do not gate anything. VM implies KubeVirt, which appears nowhere in the repo: greenfield, and the reason V1 must not wait for the full catalog.

Note the hardware constraint on the inference type: the current GPU is a Pascal P4 (`sm_6.1`), which rules out vLLM and KubeAI. `deploy/caching/vllm-rdma-kvcache.yaml` exists but cannot run here. llama.cpp is the only viable backend until the hardware changes — the model must not assume otherwise.

#### What implementing S1 proved about the core API

The design spec posed three hypotheses under "Where this may force the core API to change," to be settled by implementing the inference type rather than guessed up front. Implementing it gave a load-bearing answer for two, and left the third open on purpose:

- **HearthResourceQuota — turned out not to matter.** No change was made to `HearthResourceQuota`'s API or controller in this branch. `maxGPUs` maps straight to a Kubernetes `ResourceQuota`'s `requests.nvidia.com/gpu` hard limit (`internal/controller/hearthrack/hearthresourcequota_controller.go`), and that primitive already meters *currently outstanding* requests for as long as a pod holds them — it does not distinguish a job that ends from an instance that does not. A `HearthService`'s inference pod requests `nvidia.com/gpu` on its container (`internal/services/provider/inference/inference.go`), which Kubernetes mirrors into the pod's `requests` the same way for any workload, so it consumes exactly one accounting slot in its namespace's quota for exactly as long as it runs. The aggregate ceiling the spec worried about was already the right ceiling; nothing new to fold in.
- **SchedulingPolicy — the mechanism gap is proven; whether it is exploitable today is not, and Phase B has to close the gap either way.** What the code actually shows: `SchedulingPolicy`'s `reconcilePriorityClass` (`internal/controller/hearthrack/schedulingpolicy_controller.go`) creates a `PriorityClass` named by the CR with `value` defaulting to `0` unless `spec.priorityValue` is set, and always sets `GlobalDefault: false` — so no `hearthrack-*` class is ever the cluster's implicit default. `HearthJob` has a lever to reach one of these classes: `jobPriorityClass` (`internal/controller/hearthrack/hearthjob_controller.go`) maps `spec.priority` to `hearthrack-{priority}` and sets it as the Workflow's `priorityClassName`. **The `inference` provider has no equivalent anywhere in `internal/services/provider/inference/` — it never sets a `priorityClassName` at all**, so its pod always runs at the implicit Kubernetes default (`0`, since nothing here installs a `GlobalDefault` class), with no field or parameter able to change that. Whether that is *currently* exploitable depends on operator-configured `SchedulingPolicy` values this repository does not control or guarantee — the `deploy/kubernetes/scheduling/priority-classes.yaml` manifest sometimes cited for this is static IaC for unrelated `acme-*` namespaces, applied by `deploy/scripts/hpc-bootstrap.sh`, and says nothing about what value any `hearthrack-*` class actually holds on a given cluster. What the code does prove, independent of any cluster's configuration: a `HearthService` instance has no way to ask for scheduling protection that `HearthJob` already has. **Phase B must give `HearthService` a `serviceClass` → `PriorityClass` mechanism symmetric to `HearthJob`'s `priority` → `PriorityClass` one** — not because current values are known to be unsafe, but because today there is no lever an operator could turn to make a long-lived instance non-preemptible even if they wanted to. **Done (F10):** both mappings now live in `internal/scheduling`, so the two kinds cannot drift, and `HearthService` has no `spec.priority` or `spec.priorityClassName` — its tier *is* its urgency. Writing it surfaced a live gap the mapping does not create and cannot fix: **none of `hearthrack-critical`/`high`/`medium`/`low` exists on the test cluster**, and a pod naming a PriorityClass the apiserver cannot find is *rejected*, not merely unprioritised. Four `SchedulingPolicy` objects have to be provisioned; that is an operational prerequisite this API deliberately does not enforce, and it fires on the next HearthJob submitted with a non-empty priority.
- **HearthrackApplication (S4) — settled as "reference," pending S4 itself, and proven only up to where the code proves it.** `status.binding` (`api/services/v1alpha1/hearthservice_types.go`) already publishes exactly a reference shape: `secretRef` (a same-namespace `LocalObjectReference`, name only) plus a credential-free `endpoint`, and `spec.binding.projectTo` lets the owning `HearthService` push a copy of its credentials `Secret` into a consumer's namespace on request. The envtest suite in `internal/controller/services/binding_test.go` exercises this directly — writing the Secret, projecting it into listed namespaces only, never overwriting a Secret it does not own, and pruning a projection when a namespace leaves `projectTo` — so the mechanism itself is proven, independent of any specific provider reaching `Ready`. (The Kind e2e inference spec is not that evidence: its own comment records that the pod never reaches `Ready` in Kind, so `Bind` is never called and `status.binding.secretRef` is deliberately never asserted there.) That is the surface S4 binds to: a `HearthrackApplication` names a `HearthService` and reads its `status.binding`, requesting a projection into its own namespace rather than needing a selector or a claim object. No envelope field had to change to make this workable, and nothing in the inference type argued for a claim or label-selector model instead — S4 can consume what already exists.

### S2 — SDN (`net.hearthrack.com/v1alpha1`)

`deploy/networking/` is static YAML — Cilium, Multus, SR-IOV, RDMA device plugin, PTP, DPDK — applied once, with no management surface. S2 turns segmentation, policies and network attachments into declared resources a controller reconciles.

### S3 — Auto-update

Hearthrack itself — **and now the node OS too, which this section used to inherit rather than own.**

`TalosUpgrade` covered the node OS while the estate ran Talos. It does not any more: since 2026-09-10 a node is a machine installed by `HearthInstall` (Ubuntu 24.04 LTS since 2026-09-29), and **nothing upgrades it**. The `TalosUpgrade` CRD and its controller were removed on 2026-09-27 (work item 3 of [provisioning.md](provisioning.md)).

So S3 has three pieces, not two, and the third is the one that needs a design before anything else:

- **node OS updates — unscoped.** Whatever replaces `TalosUpgrade` has to answer what an update *is* on an Ubuntu node: unattended-upgrades in place, a rebuild through `HearthInstall`, or an image-based scheme. Each implies a different reboot story, a different rollback story and a different relationship with `HearthNode`'s drain. This is a design question, not a backlog item, and the two specs below do not touch it.

- a release chain (`docs/superpowers/specs/2026-08-09-frame-release-chain-design.md`) publishing the three images to GHCR from a git tag — a prerequisite, and the place where CI's own defect gets fixed: `build.yml` builds the root Dockerfile, which is the UI, and publishes it under the bare repository name as though it were the project, while the operator and authd are built by CI nowhere
- an update screen (`docs/superpowers/specs/2026-08-09-frame-update-screen-design.md`) showing what runs, what is available, and what an update would disturb right now

No self-updating operator: the UI patches the Deployment, so the bootstrap problem — a controller surviving its own rollout mid-reconcile — never arises. No new CRD either, which means **S3 does not gate the Phase B freeze**, contrary to the assumption behind the phase ordering.

Argo CD already converges declared versions and this does not compete with it. What Argo cannot see is whether now is a moment the cluster can afford the interruption. Hearthrack can, by reading its own resources. That panel is the point; the button is the easy part.

The addons under `deploy/` — Argo, cert-manager, Volcano, Cilium, the Postgres operator — stay out. They are Argo CD's to converge, and Hearthrack has nothing to add about them that Argo does not already know.

### S4 — Application management

Three layers of one subsystem:

1. **`HearthrackApplication` CRD** — the model. An application declares its components, the services it requires (binding to S1), its quotas and its scheduling policy; a controller reconciles it.
2. **Deploy from Hearthrack** — the action. Install and update an application (Helm chart or manifests) from the UI, with Hearthrack owning the lifecycle.
3. ✅ **A grouped view — largely shipped.** This item described `ApplicationsView` as listing Deployments; it has not done that for some time. `ApplicationClient.list()` groups workloads by their `app.kubernetes.io/instance` label — a Helm release — falling back to the namespace, which is how Acme (api + client + worker + postgres + redis) appears as one entry. `Application` carries typed `components` (kind, role, image, ready/desired replicas) and a three-state health, and the screen adds two actions the item never asked for: per-component restart behind a confirmation, and ±1 scaling.

   Three things from the item's own wording are **not** done, and they are not equal:

   - **Logs are not reachable from this screen.** They exist — `WorkloadClient.logs()` — but only from Workloads, so getting from an unhealthy application to its output means finding the pod by hand. Small, and reuses the existing mechanism.
   - **The screen does not refresh itself.** It loads once and offers a button. Phase C converted twenty-two views to watch streams to kill exactly this behaviour and this one was missed, so a scale or restart the operator just triggered stays invisible until they click again. Small, and it is the defect a user actually notices.
   - **Rollback does not exist anywhere** — no occurrence in `src/`, and the ReplicaSets the SDK reads are used only to build the workload tree, never to offer a previous revision. This one is a design question before it is work: **where Argo CD converges the cluster**, a rollback issued from the UI is reverted at the next sync. Hearthrack has to decide whether it refuses, warns, or suspends the Argo application — and that is the same "can the cluster afford this right now" judgment S3's update screen exists to make, so the two should answer it once, together.

Layer 3 needed neither the CRD nor S1, which is why it arrived first. Layers 1 and 2 follow S1, since an application binding to services requires services to exist.

### Phase E — Stabilize the new groups

The same ritual as Phase B — conversion webhook, CEL validation, printer columns, RBAC tiers — applied to S2–S4 once each surface has settled. Without this, the new groups stay alpha indefinitely and the point of separating them is lost.

S1 is already through it: `services.hearthrack.com` was frozen alongside `hearthrack.com` in Phase B, because `HearthService` is what the freeze had to prove itself against. That is the template — and the one warning it carries is that a group with a *single* kind is the easy case. S2–S4 each add several, and `status.storedVersions` only grows, so the migration cost is paid once per kind per group and never refunded.

---

## V2

**Multi-site / multi-region federation.** Note that `PRD.md` currently declares this out of scope — "Hearthrack manages a single local cluster", with an RDMA fabric that is local by construction and does not traverse the WAN. V2 will have to contradict the PRD; that argument belongs in the V2 spec, not here.

---

## Post-V1, unscheduled

- Native OIDC (`--oidc-issuer-url` on the apiserver) — authd Stages 2 and 3 shipped instead through impersonation via the `hearthrack-uiproxy` sidecar (2026-09-08 per-user identity and tasks lot; see "Current state" above and `docs/deployment.md`'s RBAC section). Configuring the apiserver directly remains open, and belongs in the cluster's apiserver configuration (on k3s, `/etc/rancher/k3s/config.yaml`).
- Autoscaling HearthNodes from spare bare metal
- Cost/capacity forecasting beyond the current dashboards

---

## V1 definition of done

1. `hearthrack.com` is `v1beta1` with tested conversion from alpha, and a written deprecation policy. Not `v1` — see Phase B.
2. UI and SDK drive real CRDs over watch streams; no polling and no simulation in the default path.
3. All eight controllers produce real, observable cluster effects with metrics and events, each proven end-to-end on Kind in CI. (`NodeTuning`'s effects are node-local and privileged; what "proven on Kind" means for it is an open question this item has to answer, not assume.)
4. One-command install from a published, versioned Helm chart.
5. CI is green across build, lint, unit/envtest, and Kind e2e.
6. Security and upgrade paths reviewed and documented. As of V1 itself, RBAC tiers were not enforced per user, and V1's own documentation said so explicitly rather than advertise enforcement it did not have; per-user enforcement shipped afterward, post-V1, in the 2026-09-08 per-user identity and tasks lot (see `docs/deployment.md`'s RBAC section).
