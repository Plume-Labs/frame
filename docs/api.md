# API & SDK

Hearthrack exposes the Kubernetes CRD API directly — there is no intermediate REST server. All reads and writes go through the standard Kubernetes API at `/apis/frame.plume-labs.io/v1beta1/`.

`v1beta1` is the frozen, stored version and what the SDK speaks. `v1alpha1` is still served and deprecated; a request to it gets a `Warning:` header naming what changed for that kind, and the conversion webhook translates it. See [upgrading.md](upgrading.md), "API versions and the migration path".

---

## Authentication

`authd` is the identity provider for the Cluster Control UI. It issues
`frame_session` cookies from a passkey, mints short-lived bearer tokens from
that cookie, and is where an admin invites a second person.

**There is no sign-in by password.** `POST /auth/login/password` is not
served: it answers the same 404 as any path authd has never had. Nothing ever
wrote `status.passwordHash`, and a password alone would be the one
single-factor door into an admin console. It comes back only together with a
second factor (TOTP), and so does any future "set a password" route
(`TestPasswordLoginIsNotServed` in `internal/authd/server_test.go`). The
`passwordAuth` field and `status.passwordHash` stay in the CRD and grant
nothing.

The routes:

| Route | Caller | Answer |
|---|---|---|
| `POST /auth/bootstrap` | one-shot token | 204 + `frame_session` (12h) — creates the first admin, then closes forever. |
| `POST /auth/login/begin` / `finish` | anyone | Usernameless WebAuthn. Disabled account: 401. |
| `POST /auth/token` | session | `{id_token, expires_in}`. Disabled account: 401. |
| `POST /auth/logout` | anyone | 204, clears the cookie. Unauthenticated by design — it reads no session and checks nothing, so it cannot itself 401. |
| `POST /auth/register/begin` / `finish` | session (an ordinary one, or the enrolment session an accepted invitation or enrolment link grants) | Enrols a key for the session's owner, never for anyone named in the body. |
| `POST /auth/invite` | admin session | `{url}` — an account with no credential, plus a 24h link of the shape `<origin>/invite#token=<sealed>`. The token rides in the **fragment**, which is never sent to a server, so it stays out of access logs at every hop and out of the same-origin `Referer` of every asset the `/invite` page loads. Single-use by *enrolment*, not by acceptance: accepting the same unspent link twice is harmless (204 both times); the link only dies once a credential is added. `role` is `operator` or `viewer` only. |
| `POST /auth/invite/accept` | invitation token | 204 + a 15-minute **enrolment session**, sealed under its own purpose. It reaches only the two WebAuthn enrolment routes above — it cannot mint a token and cannot call `/auth/invite`. The invitee holds no ordinary session after enrolling and signs in normally, the same as anyone else. Disabled account: **403** (`this account is disabled`), not the 401 every other route above answers with — deliberately: the caller has already proved a valid, unspent invitation for this exact account, so naming the reason leaks nothing a 401 would have hidden. 410 (`this account already has a credential`) once the account holds any credential — not "this invitation has already been used": the same guard also fires for a password, which need not have come from this invitation. |
| `POST /auth/enrol-link` | session, any role | `{url}` — a 10-minute link of the shape `<origin>/enrol#token=<sealed>` that lets another browser enrol **one** more key for the caller's **own** account; for when the console moved and the keys held no longer work on the new address. Nothing is read from the body or the query: the account is the session's, and `<origin>` is `RP_ORIGIN`, so after a move the link already points at the new address even when asked for from a tab still open on the old one. Fragment and `no-store` as for `/auth/invite`. It grants nothing a session lacks — a session can enrol a key directly — only narrower and portable. An enrolment session cannot call it. |
| `POST /auth/enrol-link/accept` | enrolment-link token | 200 `{email}` + a 15-minute enrolment session, as `/auth/invite/accept` gives. The address goes to the holder so the console names the account before the ceremony: a link someone else made enrols a key into *their* account (the token already carries it, signed, not encrypted). The session is bound to the account's exact version (uid and `resourceVersion`): the link and that session both stop working (410 / 401) at the account's next write, so one key is enrolled and no more, with nothing stored, and revoking that key does not revive them. The key's write is pinned to that version too, with no retry, so two ceremonies finishing at once on one session add one key and the other is refused. Any other write in between (a role change, a sign-in elsewhere that advances a sign counter) also voids the link; make a new one. Never a session: `/auth/token` and every other route answer 401. Disabled account: 403. Expired, forged, unknown account, or an invitation token: 401, one wording. |
| `GET /auth/credentials` | session (`?user=` for an admin) | The enrolled keys, without public-key material. |
| `DELETE /auth/credentials/{id}` | own, or admin | 204; 409 if it would remove the account's last key, whatever `passwordAuth` says — a password is no way in (no route serves password sign-in, and nothing writes `status.passwordHash`). |

**Both accept routes** (`invite/accept`, `enrol-link/accept`) answer 415 with
no cookie to a body not sent as `application/json`: they are anonymous and
set `frame_session`, and a cross-site form can post `text/plain` without a
preflight.

**Sign-in throttling (`TRUSTED_PROXY_HOPS`), off by default.** Passkeys
cannot be brute-forced, and a limit keyed on an address many users share lets
one caller lock everyone out, which is worse than no limit. Turned on, it makes
`bootstrap`, `login/begin`, `login/finish`, `register/begin`,
`register/finish`, `invite/accept`, `enrol-link` and `enrol-link/accept` answer 429 with `Retry-After` (seconds)
once a client address has made 20 calls in a burst, then allow one every 3
seconds — per address, per authd replica. `/auth/token`, `/auth/logout` and
the admin routes are never throttled, so an open tab keeps renewing its
session. The address is read from `X-Forwarded-For`, which the console nginx
extends with its own peer: authd takes the entry `TRUSTED_PROXY_HOPS` places
from the right, so whatever a client prepends is never read. IPv6 is counted
per /64. A request whose chain is too short to hold that entry, or whose entry
does not parse, is not throttled: it is never keyed on a shared or
client-written address. Set it to the number of proxies in front of the
console nginx (`1` for the ingress, `2` with one more trusted proxy that
appends to the header) only when the ingress keeps the client address
(`externalTrafficPolicy: Local` on its Service; with `Cluster` every user
arrives as a node address) and nothing reaches the console nginx or authd
without crossing the ingress (no NodePort to the UI).

**User verification (`WEBAUTHN_USER_VERIFICATION`).** WebAuthn user
verification (UV) is the authenticator itself checking a PIN or a biometric.
Without it, a security key with no PIN set signs in on a touch: possession
alone. authd takes the setting from the `WEBAUTHN_USER_VERIFICATION`
environment variable (`deploy/kubernetes/authd/deployment.yaml`), in two
steps:

| Value | Ceremonies | Logs |
|---|---|---|
| `log` (default, also when unset) | Unchanged: the options leave UV at WebAuthn's default, *preferred*, and a key without a PIN still signs in and enrols. | One `Signed in with passkey` line per successful sign-in, with `userVerified=true\|false`, a 12-character fingerprint of the credential ID (`credential=`, a SHA-256 prefix, not the ID), the account's `role` and the mode. Never the email address or the account name, which is derived from it. |
| `required` | `userVerification: required` in the login and registration options; an assertion or an attestation without the UV flag is refused (sign-in 401, enrolment 400), including for a ceremony opened before the switch. | `Refused passkey sign-in without user verification` / `Refused passkey registration …` on each refusal. Only an assertion or attestation valid in every other respect (signature included) gets this error, so the line needs an enrolled key to produce; any other failure keeps its own error and is not logged. |

Any other value stops authd at start-up. To move to `required`: run in `log`,
read `kubectl -n cluster-control logs deploy/cluster-control-auth | grep
'Signed in with passkey'` until no line says `userVerified=false` (set a PIN
on, or replace, each key that does — the fingerprint tells keys apart), then
set the variable to `required` and roll the Deployment. Have a key with UV
enrolled on every admin account first: `required` refuses a key without one,
and revoking down to zero is refused anyway, so an account whose only key has
no PIN is locked out until it gets one.

**Replace a key without a PIN by a hardware key with a PIN, not by a synced
passkey.** Known issue: authd does not store a credential's
backup-eligible (BE) flag, and go-webauthn 0.17.4 refuses an assertion whose
BE flag differs from the stored one. A synced passkey (iCloud Keychain,
Google Password Manager, …) sets BE, so it enrols but then fails every
sign-in. A hardware security key does not set it.

**The switch does not end sessions already open.** `required` applies to
ceremonies, and a `frame_session` cookie, once issued, lasts its 12 hours
whatever mode issued it. `POST /auth/bootstrap` also issues a session with no
ceremony at all. So `required` is fully in force only 12 hours after the
rollout; to make it immediate, have every user sign out (`POST /auth/logout`)
or rotate the challenge HMAC key (the `challenge-hmac` entry of the
`frame-auth-keys` Secret) and restart authd, which invalidates every sealed
cookie — and signs everyone out.

**Recovery if `required` locks someone out.** Set the variable back to `log`
and roll the Deployment:
`kubectl -n cluster-control set env deploy/cluster-control-auth
WEBAUTHN_USER_VERIFICATION=log` (it triggers the rollout itself; wait with
`kubectl -n cluster-control rollout status deploy/cluster-control-auth`), or
edit `deploy/kubernetes/authd/deployment.yaml` and re-apply it — which is also
what keeps the change from being undone by the next apply. The locked-out
user then signs in, adds a key with a PIN, and the switch can be made again.
Another admin cannot help from the console: inviting the account again is
refused with 410 (it still holds a credential), and removing its last key is
refused with 409. Short of editing the FrameUser's status by hand, going back
to `log` is the way out.

**Every route in this table is invisible to the Operations screen.** A `FrameTask`
is written by `frame-uiproxy` for each mutating request it forwards
(`internal/uiproxy/recorder.go`); the console calls these routes directly, so
the proxy never sees them and no `FrameTask` is created. That covers
bootstrap, invite, accept, enrolment links, enrolment and revoke — including the two writes
with the largest privilege consequences the console can produce, creating an
account and removing a credential.

Their audit trail is `authd`'s own log
(`kubectl -n cluster-control logs deploy/cluster-control-auth`), not
`FrameTask`. An enrolment link logs `Created enrolment link` and `Accepted enrolment
link` with the role, never the address or the token. Worth stating plainly, because the Tasks nav entry reads "every
write made through the UI, and how it ended": someone who believes that will
read an empty Tasks list as evidence that nothing happened. Everything the
Accounts screen writes *through the apiserver* — role and state changes — is
recorded normally; it is only the `/auth/*` routes above that are not.

The `window.__FRAME_TOKEN__` prose below describes the pre-`authd` world,
where a Secret-issued ServiceAccount token was injected directly into the
page. That path predates the routes above and is not how the console
authenticates today; rewriting it is not this lot's job.

### Development (kubectl proxy)

```bash
kubectl proxy --port=8001
```

Vite proxies `/apis/*` → `localhost:8001`. No token needed — kubectl uses your local kubeconfig.

### Production (ServiceAccount token)

Inject the token before mounting the app:

```html
<script>
  window.__FRAME_TOKEN__ = "eyJhbGc..."  <!-- SA token from K8s Secret -->
</script>
```

The SDK reads `window.__FRAME_TOKEN__` and adds `Authorization: Bearer <token>` to every request. The token must have RBAC rights on the Hearthrack CRDs in the target namespace.

---

## TypeScript SDK

`src/lib/frame-sdk.ts` — `FrameClient` is the main entry point. Import it directly from the repo:

```typescript
import { FrameClient } from '@/lib/frame-sdk'

const frame = new FrameClient()
```

### Jobs

```typescript
// List all FrameJobs (all namespaces)
const { items } = await frame.jobs.list()

// Submit a job — creates a FrameJob CR
const job = await frame.jobs.submit({
  name:         'llm-finetune-v4',
  pipeline:     'training',
  serviceClass: 'HIGH',          // HIGH | MEDIUM | LOW  (default LOW)
  priority:     'critical',      // critical | high | medium | low  (default medium)
  namespace:    'acme-prod',    // the namespace the FrameJob is CREATED in
  gpuCount:     8,
  parameters:   { epochs: '10', lr: '0.0001' },
})

// Cancel a job — deletes the FrameJob CR (and the Argo Workflow via finalizer)
await frame.jobs.cancel('llm-finetune-v4', 'acme-prod')

// Suspend / resume
await frame.jobs.suspend('llm-finetune-v4', 'acme-prod')
await frame.jobs.resume('llm-finetune-v4', 'acme-prod')
```

> **`namespace` changed meaning at `v1beta1`.** It used to be copied into
> `FrameJob.spec.namespace`, a separate field naming where the Argo Workflow
> would be created; the CR itself lived somewhere else. That field is gone
> (F5) — the Workflow is created beside its FrameJob — so `namespace` now
> steers `metadata.namespace` and the request URL. Callers that were passing
> a namespace they did not mean will now create the job there.
>
> A FrameJob with no `Ready` condition — one written before the condition
> tracked the lifecycle — maps to `queued`, and so does one whose `Ready`
> reason is `Submitted`. The two jobs currently stored on the test cluster
> are in that state and will read `queued` until a reconcile gives them a
> real condition. The outcome is not recorded anywhere in those objects; see
> [upgrading.md](upgrading.md).

### Nodes

```typescript
// List FrameNodes
const { items } = await frame.nodes.list()

// Discover a new bare-metal node (creates a FrameNode CR)
const { crName } = await frame.nodes.discover('192.168.10.25')

// Poll until phase === 'Discovered', then configure
await frame.nodes.patchSpec(crName, {
  ip:           '192.168.10.25',
  role:         'worker',
  disk:         '/dev/nvme0n1',
  rack:         'rack-01',   // ≤ 63 chars, label-value pattern
  zone:         'zone-a',    // ≤ 63 chars, label-value pattern
  serviceClass: 'HIGH',      // HIGH | MEDIUM | LOW — '' is no longer accepted
})

// Get node status
const status = await frame.nodes.getStatus(crName)
// → { phase, discoveredHostname, discoveredDisks, discoveredNICs, … }
```

> `FrameNodeStatus.phase` is an **SDK-side** field. `v1beta1` has no
> `status.phase`; the SDK reads the `Ready` condition's `reason`, which holds
> the same strings the field used to (`Discovered`, `Provisioning`, `Online`,
> `Degraded`, `Offline`). An empty string means unreconciled, which is what an
> absent phase always meant, so the wizard's polling contract is unchanged.
> `FrameNode.spec.serviceClass` has **no default** — unlike FrameJob (`LOW`)
> and FrameService (`MEDIUM`) — so an unclassified node reads back as `''` and
> renders as *unclassified*. Do not reintroduce a client-side fallback; the
> disagreement between an SDK default and a schema default is exactly what
> the freeze removed.

### Scheduling policies

```typescript
// List SchedulingPolicy CRs
const { items } = await frame.scheduler.listPolicies()

// Create / update a policy
await frame.scheduler.applyPolicy({
  name:       'hpc-critical',
  scheduler:  'volcano',    // volcano | yunikorn | default
  queue:      'hpc',
  priority:   100,
  preemption: true,
})
// SchedulingPolicySpec has no maxGPUs/maxCPUs — resource ceilings live on
// FrameResourceQuota, not the scheduling policy.

// Delete
await frame.scheduler.deletePolicy('hpc-critical')
```

### Resource quotas

```typescript
// List FrameResourceQuota CRs — usedCPU/usedMemory/usedGPUs and namespaces
// come from status.used / status.namespaces, the controller's real
// aggregation across every projected corev1.ResourceQuota. A field the
// controller hasn't measured yet (or that no namespace reported) reads back
// as '0'/0, which is indistinguishable from a measured zero without also
// checking status.observedGeneration and the Ready condition.
const { items } = await frame.resources.listQuotas()

// Set a namespace quota
await frame.resources.setQuota('acme-prod', {
  maxCPU:    '128',
  maxMemory: '512Gi',
  maxGPUs:   16,
})
```

### Health check

```typescript
const health = await frame.health()
// → { status: 'ok' | 'degraded', version: 'v1beta1', uptime: 0 }
```

---

## Raw Kubernetes API

The Hearthrack CRDs are standard Kubernetes resources. You can use `kubectl` directly:

```bash
# List all FrameJobs in a namespace
kubectl get framejobs -n acme-prod

# Inspect a job (shows conditions + events)
kubectl describe framejob llm-finetune-v4 -n acme-prod

# Create from a manifest
kubectl apply -f config/samples/frame_v1beta1_framejob.yaml

# Watch status
kubectl get framejobs -n acme-prod -w

# Delete (triggers finalizer → removes Argo Workflow)
kubectl delete framejob llm-finetune-v4 -n acme-prod
```

---

## Operating a workload from the console

The Applications → All workloads screen talks to ordinary Kubernetes endpoints through
`frame-uiproxy`, like everything else. Nothing here is a Hearthrack API.

| What | Request |
|---|---|
| The tree | `GET /apis/apps/v1/{deployments,statefulsets,daemonsets,replicasets}`, `GET /apis/batch/v1/jobs`, `GET /api/v1/pods` — all cluster-wide |
| Logs | `GET /api/v1/namespaces/{ns}/pods/{pod}/log?container=&follow=&previous=&tailLines=` |
| Shell | `GET /api/v1/namespaces/{ns}/pods/{pod}/exec?container=&stdin=true&stdout=true&tty=true&command=…`, upgraded to a WebSocket |
| Restart | `PATCH` the controller, `application/strategic-merge-patch+json`, bumping `spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]` |
| Scale | `PATCH …/{name}/scale`, `application/merge-patch+json` |
| Delete a pod | `DELETE /api/v1/namespaces/{ns}/pods/{pod}` |
| Read a manifest | `GET` the object with `Accept: application/yaml` |
| Write a manifest | `PUT` the object with `Content-Type: application/yaml`, twice: once with `?dryRun=All`, then for real |

**The dry run leaves no `FrameTask`, and that is a rule rather than an
accident.** `TaskRecorder.Start` refuses any request carrying a `dryRun`
parameter (`internal/uiproxy/recorder.go`), because a dry run stores nothing —
recording it would put two rows in the trail for one edit, one of which changed
nothing. So an edit is **one** row. Reading the trail: two rows for one edit
means that rule was lost; *no* row after a successful edit means the action
label overflowed `FrameTaskSpec.Action`'s 200-character cap and the apiserver
refused the record, which the recorder logs and the user never sees.

Four things about that list are not obvious.

**YAML is the apiserver's, not the console's.** `application/yaml` is a
supported representation of every resource, for both `Accept` and
`Content-Type`, so the console ships no YAML parser and no serialiser. That is
also what makes the audit label trustworthy: the "after" side of the diff is
the apiserver's own reading of the edited text, returned by the dry run, rather
than this repository's guess at it.

**The edit carries the `resourceVersion` that was read**, because it is still in
the YAML the person edited. A concurrent change therefore produces a **409**
instead of silently overwriting someone else's work. Do not strip it.

**The shell's token rides a subprotocol.** `new WebSocket(url, protocols)`
accepts no request headers, so the bearer token cannot travel in
`Authorization`. The console offers two subprotocols —
`v4.channel.k8s.io` and
`base64url.bearer.authorization.k8s.io.<unpadded-base64url-token>` — which is
Kubernetes' own convention for this. Here `frame-uiproxy` consumes and
**strips** the second one: the token is authd's, the apiserver would neither
accept it nor recognise the entry, and forwarding it would write a live
credential into the apiserver's audit log on every shell.

Once upgraded, every frame is binary and begins with a channel byte: 0 stdin,
1 stdout, 2 stderr, 3 a `metav1.Status` for the exit, 4 a terminal resize
(`{"Width":n,"Height":n}` — capitalised, because the apiserver unmarshals it
into a Go struct with no json tags). `stderr` is never requested, because the
apiserver rejects it alongside `tty=true`.

The handshake always arrives as an HTTP GET — `new WebSocket()` can issue
nothing else — and the apiserver authorizes the whole exchange as `create
pods/exec` regardless. That is why `pods/exec` is the one grant in
[deployment.md](deployment.md)'s RBAC section that stays cluster-wide, and why
the `FrameTask` this opens records `verb: create` rather than `get` (see
[crd-reference.md](crd-reference.md), "FrameTask").

---

## CRD API endpoints

Eight are under `frame.plume-labs.io/v1beta1`; `FrameService` is under the
separate `services.plume-labs.io/v1beta1` group (see
[crd-reference.md](crd-reference.md) for why). Both groups also serve a
deprecated `v1alpha1` — except `NodeTuning`, which postdates the freeze and is
`v1beta1` only.

All are namespaced except `NodeTuning`, `StorageHealthPolicy`,
`NetworkHealthPolicy` and `InferenceModel`, which are
**cluster-scoped**: their URL has no `/namespaces/<ns>` segment, and a namespaced
list will never return them.

| Resource | Group | Plural | Shortname | Scope |
|---|---|---|---|---|
| FrameJob | `frame.plume-labs.io` | `framejobs` | `fj` | namespaced |
| FrameNode | `frame.plume-labs.io` | `framenodes` | `fn` | namespaced |
| SchedulingPolicy | `frame.plume-labs.io` | `schedulingpolicies` | `sp` | namespaced |
| StorageHealthPolicy | `frame.plume-labs.io` | `storagehealthpolicies` | — | **cluster** |
| NetworkHealthPolicy | `frame.plume-labs.io` | `networkhealthpolicies` | — | **cluster** |
| FrameResourceQuota | `frame.plume-labs.io` | `frameresourcequotas` | `frq` | namespaced |
| FrameUser | `frame.plume-labs.io` | `frameusers` | — | namespaced |
| NodeTuning | `frame.plume-labs.io` | `nodetunings` | — | **cluster** |
| InferenceModel | `services.plume-labs.io` | `inferencemodels` | — | **cluster** |
| FrameService | `services.plume-labs.io` | `frameservices` | — | namespaced |

Direct API path pattern:

```
/apis/<group>/v1beta1/namespaces/<namespace>/<plural>/<name>
```

Example curl (with kubectl proxy running):

```bash
curl http://localhost:8001/apis/frame.plume-labs.io/v1beta1/namespaces/acme-prod/framejobs
```

---

## RBAC

`config/rbac/` defines three tier `ClusterRole`s **per kind** — 24 in total,
across both API groups — not three global ones:

| Tier | Verbs on `<kind>` | Verbs on `<kind>/status` |
|---|---|---|
| `<kind>-viewer-role` | `get`, `list`, `watch` | `get` |
| `<kind>-editor-role` | viewer + `create`, `update`, `patch`, `delete` | `get` |
| `<kind>-admin-role` | editor + `deletecollection` | `get` |

(kustomize's `namePrefix: frame-` and the chart both render these as
`frame-<kind>-…-role`.) `frameusers` is the exception in both directions: its
viewer and editor tiers have **no** `/status` rule at all, and its admin tier
has `get`, `patch`, `update` there.

The admin tier used to ship `verbs: ['*']` on the resource. It now ships that
explicit eight-verb list, and **the effective permissions of anything bound to
an admin tier are unchanged** — verified against a real apiserver, allow *and*
deny, on all 24 roles — no existing role gained a verb. `'*'` on `framejobs`
never implied `framejobs/status`, because RBAC resource names are literal, so
the `/status` rules were left at `get` rather than widened to match a wildcard
that did not cover them. The three `frameusers` roles are new rather than
widened: they did not exist before, which made the one kind holding credential
material the one kind with no tier.

Nothing in this repository binds any of these roles. They are correct, frozen
and tested tiers; enforcing them against a human requires authd Stages 2 and 3
(see [roadmap.md](roadmap.md)). Today the UI authenticates with a single
ServiceAccount token.

> **`get frameusers` is equivalent to holding every password hash.** Moving
> `passwordHash` from `spec` to `status` in `v1beta1` bought **write**
> protection — and only in company with the FrameUser validating webhook,
> which is what covers the `v1alpha1` spelling of the same field, RBAC having
> no version dimension. It bought no confidentiality: a status subresource
> splits writes, not
> reads, and a plain `GET frameusers` returns the whole object including
> `status`. A viewer with no `/status` rule at all still reads the hash —
> measured, not assumed. The fix is moving the hash into a `Secret`, which is
> post-freeze. Until then, treat `frameuser-viewer-role` as a
> credential-disclosure role and bind it accordingly.

Bind the appropriate role to the ServiceAccount whose token you inject via `window.__FRAME_TOKEN__`.

---

## Field reference

See [crd-reference.md](crd-reference.md) for the field-level documentation of the CRDs across both API groups.
