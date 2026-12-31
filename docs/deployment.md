# Deployment

---

## Prerequisites

- Docker (to build the UI image)
- `kubectl` 1.28+ with cluster access
- `kustomize` 5.0+ (or use `kubectl kustomize`)
- cert-manager installed on the target cluster (required for webhook TLS)

---

## 1. Build and push the images

Eight images, eight Dockerfiles, eight target pairs (`make docker-images` builds all eight). **`make docker-build` builds
the controller, not the UI** — it uses `Dockerfile.controller`. The UI is the
unsuffixed `Dockerfile` (React + Vite, served by nginx) and has its own target.

```bash
make docker-build       docker-push        IMG=ghcr.io/<org>/frame-controller:1.0.0
make docker-build-ui    docker-push-ui     IMG_UI=ghcr.io/<org>/frame-ui:1.0.0
make docker-build-authd docker-push-authd  IMG_AUTHD=ghcr.io/<org>/frame-authd:1.0.0
make docker-build-uiproxy    docker-push-uiproxy    IMG_UIPROXY=ghcr.io/<org>/frame-uiproxy:1.0.0
make docker-build-provisiond docker-push-provisiond IMG_PROVISIOND=ghcr.io/<org>/frame-provisiond:1.0.0
make docker-build-agent docker-push-agent  IMG_AGENT=ghcr.io/<org>/frame-agent:1.0.0
make docker-build-node-updates docker-push-node-updates IMG_NODE_UPDATES=ghcr.io/<org>/frame-node-updates:1.0.0
```

Or directly:

```bash
docker build -t ghcr.io/<org>/frame-ui:dev .                          # UI
docker build -f Dockerfile.controller -t ghcr.io/<org>/frame-controller:dev .
docker build -f Dockerfile.agent      -t ghcr.io/<org>/frame-agent:dev .
```

For the agent, `deploy/scripts/node-tuning-install.sh` builds and pushes it for
you as part of the install.

---

## Verify the images

Every image the CI publishes from `main` or a release tag is signed (images built from `develop` are not) with
[cosign](https://github.com/sigstore/cosign) **keyless**: there is no key to
trust or rotate. The signature says the image was built by this repository's
`build.yml` workflow on `main` or a `v*` tag, and it is recorded in the public
Rekor transparency log. Check it before you pull an image into a cluster you
care about:

```bash
IMAGE=ghcr.io/hearthrack/hearthrack-controller@sha256:<digest>   # sign and verify by digest
cosign verify "$IMAGE" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github\.com/hearthrack/hearthrack/\.github/workflows/build\.yml@refs/(heads/main|tags/v.+)$'
```

The eight images are `hearthrack-{controller,ui,authd,uiproxy,provisiond,agent,updater,node-updates}`,
and the former `frame-*` names carry the same signature. Verify the digest you
actually deploy, not a tag: a tag can be moved after signing. The build also
attaches an SBOM and SLSA provenance to each image as BuildKit attestations
(`docker buildx imagetools inspect "$IMAGE" --format '{{json .SBOM}}'`). The identity string follows the repository
name, so it changes if the repository is renamed.

---

## 2. Install the operator (CRDs + controller + webhooks)

```bash
# Full install: CRDs, RBAC, controller deployment, webhooks, cert-manager integration,
# frame-provisiond, plus the manager's Secret access (see "Manager access to Secrets")
make diff-production IMG=<registry>/frame-controller:<tag> \
  IMG_PROVISIOND=<registry>/frame-provisiond:<tag>             # read only: what would change
make deploy-production IMG=<registry>/frame-controller:<tag> \
  IMG_PROVISIOND=<registry>/frame-provisiond:<tag>
```

`config/overlays/production` is `config/default` (frame-provisiond
included) plus one RoleBinding per namespace where the manager must use
Secrets. **Deploy it with `make deploy-production`, never `kubectl apply
-k`**: the overlay carries no image — no registry address is written into
this repository — so `hack/render-overlay.sh` sets `IMG` and
`IMG_PROVISIOND` in a mktemp copy and renders that; a bare `apply -k`
would put the controller on the placeholder `example.com/frame:v0.0.1`,
which never pulls. The target refuses an empty, placeholder or `:latest`
image.

**frame-provisiond is optional.** It serves installer images to BMCs from
its media listener and is only used by `FrameInstall`. That listener's
Service, `frame-provisiond-media`, is `ClusterIP`: **closed to the machine
network by default**, no port opened on any node. A cluster that will never
provision a machine can leave it closed, or leave frame-provisiond out
entirely: the overlay's `kustomization.yaml` carries the three delete
patches, commented out — uncomment them (any `IMG_PROVISIOND` then
satisfies the target, since nothing renders it). To provision, expose the
media listener and set the media URL before the first `FrameInstall` (see
"Exposing the media listener" below).

**GPU memory for inference sizing.** The manager sizes every `FrameService`
inference instance (weights + KV cache) against
`--inference-gpu-memory-mib`, the usable memory of one GPU, in MiB. It
defaults to `7680` (an 8 GB-class card); set it to your GPUs' usable
memory, or instances that would fit are refused at admission (or ones that
would not are admitted and left Pending). Kustomize: change the argument in
`config/manager/manager.yaml`, or patch it in your copy of the overlay;
Helm: `inference.gpuMemoryMiB`.

**Adding models.** The Inference screen adds a model beside those that serve, in a namespace
set aside for that (`models`, or the one named in Settings): one that holds nothing else, and
that nothing discovers instances in, so that no Service, pool or application picks a new model
up by itself. Create it once, and let the manager write its Secrets and volumes there:

```bash
kubectl create namespace models
kubectl label namespace models services.plume-labs.io/added-models=true
kubectl -n models create rolebinding frame-manager-secret-writer \
  --clusterrole=frame-manager-secret-writer \
  --serviceaccount=frame-system:frame-controller-manager
kubectl -n models create rolebinding frame-manager-models \
  --clusterrole=frame-manager-models \
  --serviceaccount=frame-system:frame-controller-manager
```

A model is added on the processor alone, if the node has room for it: what the node uses,
what its pods reserve and do not use yet, and a tenth of its memory are left to the others.
If memory runs out all the same, the added model is the first one stopped.

An added model is reached at `http://<name>.models.svc.cluster.local:8080/v1`, OpenAI
compatible, with the key of the Secret `<name>-inference-key`. `<name>` is also the model's
name there, and neither changes with the model behind them. Deleting it deletes its volume:
on a StorageClass that retains, the PersistentVolume stays to be removed by hand.

By default llama.cpp downloads the weights itself, at full speed, which can stall the disks
behind the volume and whatever else uses them. Give the InferenceModel `hfRevision` and `hfFile`
(and `mmproj`, if it reads images) to have a Job fetch them first, at
`parameters.downloadMiBps` (15 MiB/s by default): see "Pinning a model's files" in
[crd-reference.md](crd-reference.md#pinning-a-models-files). The two role bindings above are all it
needs: the manager's ClusterRole already lets it make Jobs and list pods.

Not `config/default` either: it grants the manager nothing on Secrets
outside `frame-system`, so every FrameMachine, FrameInstall or FrameService
elsewhere would fail with Forbidden. `make deploy` (config/default) now
refuses unless `DEPLOY_DEFAULT=1` — for throwaway dev/e2e clusters only.
Edit the overlay's `secret-access.yaml` for your cluster's namespaces (or
copy the overlay).

This applies the `frame-system` namespace, all 21 CRDs (across `frame.plume-labs.io` and `services.plume-labs.io`), RBAC (ClusterRoles + bindings), the controller manager deployment, webhook configuration, and cert-manager certificate resources.

It does **not** install the node-tuning agent — that is a DaemonSet with node prerequisites, and it has its own step below.

Verify:

```bash
kubectl -n frame-system get pods
# NAME                                         READY   STATUS    RESTARTS   AGE
# frame-controller-manager-<hash>              2/2     Running   0          30s

kubectl get crds | grep frame
# framejobs.frame.plume-labs.io
# framenodes.frame.plume-labs.io
# ...
```

---

## 3. Deploy the UI

### Development overlay

Single replica, debug logging, `ENV=development`:

```bash
kustomize build deploy/kubernetes/overlays/development | kubectl apply -f -
```

Update the image tag in `deploy/kubernetes/overlays/development/kustomization.yaml`:

```yaml
images:
  - name: cluster-control
    newName: ghcr.io/<your-org>/frame-ui
    newTag: dev
```

### Production overlay

```bash
kustomize build deploy/kubernetes/overlays/production | kubectl apply -f -
```

Update `deploy/kubernetes/overlays/production/kustomization.yaml` with your registry and tag before applying.

---

## 4. Configure the UI for in-cluster auth

In production, the UI needs a ServiceAccount token to call the K8s API. Two options:

### Option A — Projected ServiceAccount token (recommended)

Mount a projected token into the nginx pod and serve it as a small config endpoint, or inject it at build time via a ConfigMap.

### Option B — Static token in ConfigMap

Create a long-lived token for a `frame-editor` or `frame-viewer` ServiceAccount and inject it via an init container or nginx config that sets `window.__FRAME_TOKEN__`.

```bash
# Create a long-lived SA token (K8s 1.24+)
kubectl create token frame-ui-sa -n cluster-control --duration=8760h
```

The UI reads `window.__FRAME_TOKEN__` on startup. Set it before the `<script>` that loads the app bundle.

### Where the console reads its own configuration

The console reads a ConfigMap, `cluster-control-config` in `cluster-control`,
at boot and merges it *over* its compiled defaults, so a fresh install works
with no ConfigMap and a stored config that predates a new field still boots
(`src/lib/frame-config.ts`). Every field is editable on the **Settings**
screen.

Two of its fields are namespaces that must match what is deployed, and they
are not the same namespace:

| Field | Default | Must match |
|---|---|---|
| `frameNamespace` | `default` | Wherever the Hearthrack objects (`FrameJob`, `FrameNode`, `SchedulingPolicy`, `FrameResourceQuota`) are created. |
| `taskNamespace` | `frame-system` | `frame-uiproxy`'s `TASK_NAMESPACE` (`deploy/kubernetes/base/deployment.yaml`), which is where every `FrameTask` is written. |

`taskNamespace` exists because those two were one value until 2026-09-09 and
were never the same on the cluster: the proxy wrote to `frame-system` and the
Tasks screen listed `default`, so it showed an empty table with no error from
the day it shipped. If you change `TASK_NAMESPACE`, change this field too —
nothing reconciles one against the other, and the symptom of a mismatch is
silence.

---

## 5. Ingress

The base kustomization includes an `Ingress` resource in `deploy/kubernetes/base/ingress.yaml`. Edit the host to match your cluster's ingress controller:

```yaml
spec:
  rules:
    - host: frame.your-cluster.example.com
```

Or use a port-forward for quick access:

```bash
kubectl -n cluster-control port-forward svc/cluster-control-ui 8080:8080
# → http://localhost:8080
```

---

## 6. Cert-manager (required for webhooks)

The operator's validating/defaulting webhooks require TLS managed by cert-manager. If cert-manager is not already installed:

```bash
kubectl apply -f https://github.com/cert-manager/cert-manager/releases/latest/download/cert-manager.yaml
kubectl -n cert-manager wait --for=condition=Available deployment --all --timeout=120s
```

Then install the operator:

```bash
kubectl apply -k config/default
```

---

## Node-tuning agent

`NodeTuning` needs a DaemonSet on every node. It is deliberately not part of
`kubectl apply -k config/default`, because two of its prerequisites cannot be
expressed as a manifest.

> **The Helm chart does not ship it either.** `charts/hearthrack/` installs the
> `NodeTuning` CRD and the controller's RBAC, but the agent DaemonSet lives
> only under `deploy/kubernetes/base/node-tuning-agent/`. After a pure
> `helm install`, a `NodeTuning` you apply will sit with every node `Drifted`
> and no agent to observe or apply anything. Run the script below.

```bash
# Dry run first — it changes nothing and prints every action it would take.
deploy/scripts/node-tuning-install.sh
deploy/scripts/node-tuning-install.sh --apply
```

The script refuses to start if any node is not `Ready`, then does five things:

1. **Removes superseded DaemonSets.** `ksm-tuner` wrote the same KSM knobs from
   a shell script and could only report what it had written; the agent reports
   what the node measures. Deleting the manifest does not delete a running
   DaemonSet — this does. It also recreates `nvidia-mps` if its selector
   predates the injected common labels, since a DaemonSet selector is
   immutable.
2. **Installs `tuned` on nodes that lack it.** Required only if a NodeTuning
   sets `spec.tunedProfile`. It cannot ship in the agent image: the agent's
   host commands are `nsenter`ed into PID 1's namespaces, so
   `tuned-adm` resolves to the node's own binary. Ubuntu Server does not ship
   it.
3. **Builds and pushes the agent image.**
4. **Applies the CRD and the agent** (`deploy/kubernetes/base/node-tuning-agent/`).
5. **Stops.** It creates no `NodeTuning` and enables nothing.

### Enabling KSM is a security decision, not a performance one

Merged pages make a write take a measurable copy-on-write fault, which lets one
container test whether another holds a given page. On a cluster running
notebooks or code sandboxes those are real neighbours. `ksm.enabled` therefore
defaults to **off**, and turning it on is a deliberate act. See
[SECURITY.md](../SECURITY.md).

### Tuning a set of nodes

```yaml
apiVersion: frame.plume-labs.io/v1beta1
kind: NodeTuning
metadata: { name: workers }
spec:
  nodeSelector:
    matchLabels: { "kubernetes.io/os": linux }
  ksm: { enabled: true, pagesToScan: 4000, sleepMillisecs: 200 }
```

The controller parks each node at `RebootPending` and waits for an explicit,
per-node, per-generation approval:

```bash
kubectl annotate node <NODE> --overwrite \
  frame.plume-labs.io/tuning-approved=$(kubectl get nodetuning workers -o jsonpath='{.metadata.generation}')
```

Then watch it converge, reading `realization` rather than `phase` alone:

```bash
kubectl get nodetuning workers \
  -o jsonpath='{range .status.nodes[*]}{.name}{"\t"}{.phase}{"\t"}{.realization}{"\n"}{end}'
```

`Effective` means new containers get the setting; `FullyRealized` means every
container on the node does. For KSM, the gap between the two is most of the
benefit.

---

## Pending node updates

`deploy/kubernetes/base/node-updates/` runs `frame-node-updates` on every node: it
reads the node's dpkg and apt state from read-only mounts, simulates
`apt-get dist-upgrade` once an hour and publishes what waits
(`frame_node_update_pending`, `frame_node_update_held`, `frame_node_reboot_required`,
`frame_node_apt_lists_age_seconds`, `frame_node_updates_read_success`, and
`frame_node_package_watched` and, when installed, `frame_node_package_installed` for the watched packages). The Updates screen reads
them from Prometheus. Spec: `docs/specs/2026-12-26-mises-a-jour-des-noeuds.md`.

- **Nothing is downloaded.** The answer is only as fresh as the node's last
  `apt update`. The lists age is the oldest `-security` index's, counted from its
  publication (never zero, even right after an update); the console says
  "unknown" past seven days, and when a security suite is enabled without an
  index or none is enabled at all.
- **Reboot required is worked out, not read from `/run`**: `/run` holds the
  host's sockets and is not mounted. A newer installed kernel than the running
  one, or `libc6`, `dbus`, `apparmor`, `libpam0g`, `podman`, a microcode or a
  kernel image installed since boot, means a reboot (Ubuntu asks for the middle
  three only under conditions, so this over-asks); unreadable means unknown. A
  node is never "up to date" while a reboot is needed or unknown, or while it
  has held packages (their updates are not computed). A `/run/reboot-required` written by hand
  is not seen.
- **The image is Ubuntu 24.04**, the nodes' release. On a node of another
  release the reading fails (`read_success` 0) rather than answering with the
  wrong apt. Move `Dockerfile.node-updates`' `FROM` with the nodes.
- **Phased updates are all counted**, as `apt list --upgradable` does; a held
  package is reported as held, not as pending. Host `apt.conf.d` options are not
  read; host pins (`preferences.d`) are.
- **Not privileged**: no host namespace, no token, no egress and ingress only
  from the `monitoring` namespace on port 9478 (a NetworkPolicy), read-only root,
  no capability, uid 65534. Host mounts: `/var/lib/dpkg`, `/var/lib/apt`, and from
  `/etc/apt` only `sources.list`, `sources.list.d` and `preferences.d`
  (`sources.list` is re-read only when the pod restarts). Directory mounts are
  `recursiveReadOnly: Enabled`, which
  needs Kubernetes 1.30+, containerd 2.0+ and Linux 5.12+. A runtime without it
  refuses the pod rather than mounting writable, but an API server before 1.30
  drops the field: check the version before applying. See the header of the DaemonSet.
- **Scrape**: `prometheus.io/*` pod annotations, or a PodMonitor
  (`deploy/samples/test-cluster/servicemonitors.yaml`). Every series carries its own
  `node` label.
- **Watched packages**: create the ConfigMap `frame-node-updates-watched` in
  `kube-system` with one package name per line under the key `watched`. It is
  optional and not shipped.
- The one-click updater does not move this image yet. Both overlays list
  `frame-node-updates` with no tag, like `cluster-control` and `frame-uiproxy`:
  set it before syncing,
  `kustomize edit set image frame-node-updates=<registry>/frame-node-updates:<tag>`.
- A Prometheus outside the `monitoring` namespace: change the namespace in
  `node-updates/networkpolicy.yaml`.
- `hack/node-updates-apt-check.sh` runs the real apt of the image's base against
  the test fixtures, read-only and without network (needs podman or docker).

---

## Runtime detections (Security screen)

The screen reads Falcosidekick's counters. It groups them, and sets expected activity apart
following a list of Falco rules, namespaces and/or users, each with a reason (Settings screen →
Security detections). What is set apart stays listed with its reason and its count.

- The list, and Falcosidekick's namespace, selector and port, live in their own ConfigMap,
  `cluster-control-security`, which only `frame:admins` may write. A Falcosidekick address saved
  earlier in `cluster-control-config` is ignored: an admin enters it again if it is not the default. A site whose own GitOps tool applies the base adds it to its ignored differences, as
  `deploy/gitops/argocd/applications/frame.yaml` does, or a sync empties it.
- The shipped list names no critical rule: a bench or CI namespace whose critical detections you
  expect needs an entry of your own. Once saved, your list replaces the shipped one for good.
- Critical detections, privileged or host-access pods, and system or full-admin role changes need
  their exact rule and exact namespace or user; wildcards do not apply to them.
- Never set apart: credential theft, container escape, takeover, and any impersonated request.

**Who acted.** By default Falcosidekick exports neither the user nor the target of an audit event,
and the screen says so. `deploy/scripts/security-up.sh` sets both halves:

- Falcosidekick: `config.prometheus.extralabels` =
  `ka.user.name,ka.impuser.name,ka.target.namespace`. This puts user names in Prometheus.
  `FALCO_AUDIT_TARGET_NAME=1` adds `ka.target.name`, the object acted on: one more series per
  object, kept until Falcosidekick restarts, so avoid it on a large or busy cluster.
- The k8saudit Falco: `append_output` with `ka.impuser.name`, the person the console acted for.
  Without it, an exec opened from the console shows the console's service account, and an entry
  naming that account would set it apart.

An action made with the cluster's admin certificate shows as such: the audit log holds the
certificate's name, not the person's.

**First and last seen** come from Prometheus scraping Falcosidekick, over 24 hours and to within
ten minutes. The counters themselves start again when Falcosidekick restarts.

## RBAC

### The viewer / editor / admin tiers

Thirty `ClusterRole`s, three per kind, across both API groups
(`frame.plume-labs.io` and `services.plume-labs.io`) — ten kinds of eleven.
`FrameTask` postdates the freeze the same as `NodeTuning`, but got the usual
three (`config/rbac/frametask_*.yaml`, wired into `config/rbac/kustomization.yaml`)
so a `FrameTask` — the record of who did what — is readable and manageable
through the same viewer/editor/admin split as everything else, rather than
only by whoever holds the ServiceAccount that writes it. `FrameMachine`
(lot 1, hardware/Redfish) got the same usual three
(`config/rbac/framemachine_*.yaml`) for the same reason. **`NodeTuning`
remains the sole exception, with no tier roles at all.** It postdates the
freeze, and access to it is currently whatever a cluster-admin holds. Anyone
able to write a `NodeTuning` and annotate a node can cause a rolling restart
of the cluster's kubelets; scope that accordingly until the tiers exist.
Each of the twenty-seven carries a `rbac.frame.plume-labs.io/tier: viewer|editor|admin`
label, and three aggregated `ClusterRole`s — `frame-viewer`, `frame-editor`,
`frame-admin` — pick them up, each selecting its own tier and every tier
below it (`deploy/kubernetes/base/rbac-tier-bindings.yaml`). Those three are
bound to three groups, `frame:viewers` / `frame:operators` / `frame:admins`
— never to a person directly.

**This is now enforced per person, which is the thing this lot exists to
close.** The `cluster-control-ui` ServiceAccount no longer authenticates the
UI's requests itself: the `frame-uiproxy` sidecar (`deploy/kubernetes/base/deployment.yaml`)
validates the bearer token authd issued, strips whatever `Impersonate-*`
headers the browser sent, and re-issues the request impersonating the
FrameUser's own email plus one group derived from `FrameUser.spec.role` —
`admin` → `frame:admins`, `operator` → `frame:operators`, `viewer` →
`frame:viewers` (note the mismatch: FrameUser roles are admin/operator/
viewer, RBAC tiers are admin/editor/viewer, and `operator` maps to the
*editor* tier — there is no "operator" tier and no "editor" role). The
apiserver evaluates that impersonated identity's own RBAC, not the
ServiceAccount's. Installing or upgrading the chart still grants nobody
anything by itself — a `FrameUser` has to exist and carry a role before its
holder can do anything through the console — but from here the binding that
matters is the one between that role and the impersonated group, not a token
shared by every browser.

**No RBAC binding may ever name an individual user.** The ServiceAccount
behind `frame-uiproxy` holds `impersonate` on `users` with **no
`resourceNames` restriction** — email addresses are not an enumerable set,
so there is no fixed list to bind it to — and only its `impersonate` on
`groups` is bounded, to exactly `frame:admins`, `frame:operators`,
`frame:viewers` (`deploy/kubernetes/base/rbac.yaml`,
`cluster-control-impersonator`). That split means the group restriction is
the *only* thing standing between a caller and whatever a bound
`ClusterRole` grants: a binding that names a `User` subject directly, the
way `kubectl create clusterrolebinding alice-frame-editor
--clusterrole=frame-framejob-editor-role --user=alice@example.com` used to
be shown here, would be reachable by anyone the proxy can be made to
impersonate as that literal string, with no `resourceNames` guard anywhere
in the path to stop it. Bind tiers to the three groups, never to a user:

```bash
kubectl create clusterrolebinding frame-operators-extra \
  --clusterrole=frame-framejob-editor-role --group=frame:operators
```

(`rbac.tierRoles.install=false` on the chart if you manage them yourself.)

Their verbs are enumerated explicitly rather than `'*'`. A wildcard also
covers verbs and subresources that do not exist yet, so an admin tier granted
`'*'` silently acquires whatever a future API version adds — which is not a
frozen tier. Admin is `create, delete, deletecollection, get, list, patch,
update, watch`; editor is the same minus `deletecollection`; viewer is `get,
list, watch`.

**FrameUser is not in the aggregation at all.**
`frameuser-viewer-role` and `frameuser-editor-role` carry no
`rbac.frame.plume-labs.io/tier` label, so no `frame:` group holds them by
installing the chart. Account management is `frameuser-admin-role`, admin tier
only. The reason is one sentence and it is the whole
of it: `get frameusers` is every password hash (see below), and `patch
frameusers` is a promotion to admin one token lifetime later.

**`framemachine-editor-role` carries no tier label either, for a different
reason: power is admin-only, not editor.** Restarting a Deployment is bounded
by an update strategy; powering off a chassis is bounded by nothing, and the
chassis may be carrying the cluster that hosts the console making the
request (see "Operating a workload" below for the same argument applied to
exec). Labelling this role `tier: editor` would have silently reopened that
through aggregation — `frame-editor` aggregates by label across every
`ClusterRole` in the cluster, not by what `rbac.yaml` itself grants — so the
role keeps the same `create`/`update`/`patch`/`delete` rules every other
kind's editor role has (legitimate `kubectl` operations for someone who
already holds them some other way) but no label to reach `frame:operators`
with. `framemachine-admin-role` and `framemachine-viewer-role` are labelled
normally and are in the aggregation; only the editor triplet's middle role
is held back. See `config/rbac/framemachine_editor_role.yaml`'s own header
and `test/manifests/framemachine_rbac_test.go`,
`TestViewersCanReadFrameMachinesAndNothingElseTiersCanWrite`.

That last one is closed twice over, deliberately. The label is RBAC — who may
send the request. The FrameUser validating webhook is admission — what the
request may say: `requireAdminRequester` refuses, from anyone who is not
already in `frame:admins` (or `system:masters`, the break-glass path the
rollout depends on): any change to `spec.role`, a **create** carrying
`spec.role: admin` (once any admin exists — the very first admin comes from
bootstrap, which has no admin requester by definition), and a **delete** of
an admin FrameUser. That last one matters on its own, not just as a
recreate-then-promote guard: without it, a non-admin holding `delete` could
remove an existing admin outright as long as a second one remained, with no
`spec.role` write involved at all. Re-add the label by hand and the webhook
still refuses — create, update and delete alike — disable webhooks and the
label still refuses. Removing both is what reopens it.

**`frameusers/status` is admin-only.** It carries an argon2id password hash.
`frameuser-editor-role` and `frameuser-viewer-role` carry **no `/status` rule
at all** — the only two tier roles of the twenty-seven that do not — and
`frameuser-admin-role` is the only admin tier with `patch`/`update` on a
`/status`, because setting or resetting a password is now only reachable
through the subresource.

**Know exactly what that buys, because it is less than it looks.** Both
halves below were measured against a real apiserver, not assumed:

- **Write protection: real, and it takes the webhook as well as the role.** An
  editor's `patch frameusers` cannot alter `status.passwordHash`. At `v1beta1`
  that is the apiserver: a merge patch carrying a spec change *and* a status
  change applies the spec half and drops the status half silently. At
  `v1alpha1` the same field is `spec.passwordHash`, and RBAC has no version
  dimension, so the role alone bought nothing for the whole deprecation
  window — the editor tier could set any account's password with one patch at
  the deprecated version, and erase one with a replace that merely omitted the
  field. The FrameUser validating webhook is what closes that: it refuses any
  main-resource write, at either version, that changes the hash. **Both halves
  are load-bearing.** If you disable webhooks (`webhooks.enabled: false`), the
  editor tier can set passwords again.
- **Confidentiality: not real.** A plain `GET frameusers` returns the whole
  object, status included. **A viewer or editor can still read the hash.** The
  Kubernetes status subresource splits *writes*, not reads; denying it removes
  the dedicated `/status` endpoint and nothing else.

So **treat `get frameusers` as equivalent to holding every password hash.**
Do not bind `frameuser-viewer-role` to anyone you would not hand the hashes
to — which is why it is not in the aggregation and `frame:viewers` does not
hold it. Moving the hash into a `Secret` is the only change that fixes this; it is
recorded as the destination in the CRD reference and is not part of the
freeze. The tiers are written in the shape they will need when it happens.

### Operating a workload: which tier gets what

Lot 2 (2026-09-09) added the Workloads screen, and with it a
`cluster-control-admin` ClusterRole — until then nothing in
`deploy/kubernetes/base/rbac.yaml` carried `tier: admin` at all, and the admin
tier was satisfied only by the twenty-seven per-kind Hearthrack CRD roles.

| Tier | Gains | Where |
|---|---|---|
| viewer | `apps/daemonsets`, `apps/replicasets`, `batch/jobs` read | cluster-wide |
| operator | `pods/log` get, `pods` delete | cluster-wide |
| operator | `apps/deployments`+`statefulsets` **patch** and their `scale` subresource | **only the namespaces enforcing `baseline`** |
| admin | `pods/exec` create | cluster-wide |
| admin | `update`/`patch` on `pods`, `deployments`, `statefulsets`, `daemonsets`, `jobs` | **only the namespaces enforcing `baseline`** |

The rule behind that column is one line: **no verb that can write a pod template
is granted cluster-wide.** `patch`, `update` and the `scale` subresource are all
bounded to the namespaces where `baseline` refuses a privileged pod. `pods/exec`
is the single exception, because a shell creates no pod and bounding it would
close nothing. State the corollary plainly rather than leaving it to be
inferred: a shell **inherits** the target pod's privilege, so exec into one of
the deliberately privileged pods in an exempt namespace — Ceph's OSDs, the
node-tuning agent — is root on the node. Pod Security has no
bearing there precisely because the privilege is already present. That is the
argument for keeping exec admin-only and recorded, and anyone weighing whether
to widen it below admin should weigh it against that sentence, not against the
first half of it.

**Bounded to the namespace is not bounded to the field, and that gap is
real.** `baseline` Pod Security refuses `securityContext.privileged`,
`hostPath` volumes, the host namespaces (`hostNetwork`/`hostPID`/`hostIPC`),
`hostPort` and added capabilities — host escape, specifically. It does **not**
refuse a `volumes.secret` mount, `envFrom.secretRef`,
`containers[].command`/`args`, `serviceAccountName` or `runAsUser`, and
`restricted` bounds Secret mounts no more than `baseline` does. So an account
in `frame:operators`, holding `patch` on Deployments in the seven enforced
namespaces plus the cluster-wide `pods/log get` above, can patch a pod
template to mount any Secret in that namespace, add
`command: ["sh","-c","env; sleep 1d"]`, and read the result back out of the
logs — or swap `serviceAccountName` to assume any ServiceAccount identity in
the namespace. No tier in this repository is granted `secrets` anywhere, so
this design grants indirectly, through a pod's own spec, exactly what it
refuses to grant directly. This is documented in full in the file itself
(`deploy/kubernetes/base/rbac-workload-operator.yaml`).

**This gap was weighed and accepted on 2026-09-10.** The two ways to close it
were moving restart and scale to the admin tier — which costs an operator the
daily operation the Applications → All workloads screen exists for — and a validating webhook that
refuses any patch touching more than the `restartedAt` annotation or the replica
count, which is a project of its own. Neither was judged worth its price against
a tier held only by people the cluster's administrator invited deliberately, and
whose every write leaves a `FrameTask` naming who patched what. The mitigation is
therefore the tier itself plus the audit trail, not admission control.

Two things follow, and whoever grants `frame:operators` should know both. An
operator can read any Secret in `default`, `inference` and any application
namespace your site adds to the grant, so grant that tier on the same footing you would grant read access to
those Secrets directly. And if the day comes that the tier is handed to someone
who should not have that reach — a contractor, an automation account, a wider
team — this decision is the one to revisit first, before inventing a narrower
grant that RBAC cannot express.

**Reads are not bounded.** The console shows any workload's YAML anywhere the
tree shows the workload, and writes only where the policy is enforced. The
Applications → All workloads screen's YAML tab renders everywhere and disables its Save button
outside the enforced namespaces, saying why.

**Logs start at operator, not viewer.** A viewer sees state; a log is the most
likely place in a cluster for a credential to appear in plain text. It is a
judgement, not a constraint — one line in `cluster-control-operator` moves it —
but note what makes it load-bearing: **reading logs leaves no `FrameTask`.** The
recorder ignores reads by design, so there will be no record that anyone read
one. The mitigation is this tier boundary, not the audit trail.

**`patch` on Deployments and StatefulSets is back, and it is earned rather than
accepted.** It was removed on 2026-08-10 because RBAC cannot bound a patch to
one JSON path: "may set the restartedAt annotation" and "may patch the pod
template to `privileged: true` with a `hostPath: /` volume" are the same grant,
and no namespace carried a `pod-security.kubernetes.io/enforce`
label to refuse the second. That comment named the safe way to earn it back,
and lot 2 took it rather than accepting the risk: `baseline` Pod Security is
enforced on the application namespaces
(`deploy/kubernetes/pod-security/namespaces.yaml`), and the grant is a
**RoleBinding into exactly those namespaces**
(`deploy/kubernetes/base/rbac-workload-operator.yaml`), carrying **no tier
label** so the aggregation cannot make it cluster-wide.

The shape is the control. Infrastructure namespaces are not labelled — Ceph's
OSDs, the node-tuning agent's `hostPID`, node-exporter's `hostPath` and the
CNI all need what `baseline` forbids — so a cluster-wide
grant would reach precisely the namespaces where nothing refuses the payload.
`go test ./test/manifests/` asserts both halves: that the RoleBinding exists in
every enforced namespace, and that it exists in no other.

**Restart and scale therefore work on application workloads and return 403 on
infrastructure ones.** That asymmetry is permanent and deliberate; the
Workloads panel says so rather than offering a button that fails. `kubectl`
remains the way to restart an infrastructure workload.

**The YAML editor is bounded the same way, and by the same mechanism.** A
cluster-wide `update` on those kinds is the same escalation through a different
door: an admin writes `privileged: true` and a `hostPath: /` volume into a pod
template in an exempt namespace and holds node root. So its verbs live in a
second unaggregated ClusterRole in the same file,
`cluster-control-workload-admin`, bound by RoleBinding into the same seven
namespaces and subjected to `frame:admins` alone. Two roles rather than one
because a RoleBinding carries a single `roleRef` and a single subject list, and
restart is an operator action while the editor is not.

**This repaired the Applications screen's Restart button**, which had returned
403 for everyone including admins since that audit — in the enforced namespaces
only.

**Exec is admin-only, and the session is recorded but its contents are not.**
Who, which pod and container, when, and for how long — never what was typed or
displayed. Keystroke capture was considered and rejected: it would put every
secret typed or printed into the audit store, which would make the audit store
the thing that needs protecting. The terminal tab says so where the person
opening the session can read it.

**The YAML editor is bounded to five kinds** — `pods`, `deployments`,
`statefulsets`, `daemonsets`, `jobs`. "Edit any resource" would mean granting
admins `patch` across the whole cluster, every `Secret` and `ClusterRole`
included, which is far larger than the screen needs and could not be tied to a
call site the way that file requires. Two tests in `go test ./test/manifests/`
cover this, and they bind different roles: `TestWorkloadRolesAreUnaggregatedAndNarrow`
checks the namespaced `cluster-control-workload-admin` role itself for the
five-kind grant's presence and for the absence of `secrets`, `configmaps` and
`serviceaccounts`; `TestTheManifestEditorIsNotAClusterWideGrant` separately
checks the aggregated cluster-wide `admin` tier for the absence of `secrets`,
`configmaps`, `clusterroles` and `customresourcedefinitions`. The first proves
the unaggregated role is narrow; the second proves aggregation never widens
it.

### Turning Pod Security on

`deploy/kubernetes/pod-security/` labels the application namespaces Hearthrack
ships with — `default` and `inference` — with `baseline`, pinned to `v1.29` so a
cluster upgrade cannot silently tighten what is admitted. Infrastructure
namespaces are deliberately absent: `kube-system`, `monitoring`, `alluxio`,
`ptp`, `cilium`, `rook-ceph`, `gpu-operator`, `node-feature-discovery`,
`velero`, `falco`, `tetragon` and `checkpoint-system` all run pods that
`baseline` forbids, and labelling them would refuse those pods at their next
restart.

**Your own application namespaces.** Hearthrack does not declare them: their names
belong to your site, not to the project. To give one restart, scale and the
manifest editor, add to your own overlay (a kustomization that takes
`deploy/kubernetes/overlays/production` as its base):

1. the Namespace with the same six `pod-security.kubernetes.io/*` labels as
   `default` in `namespaces.yaml`;
2. the two RoleBindings `deploy/kubernetes/base/rbac-workload-operator.yaml`
   gives `default` (`cluster-control-workload-operator` and
   `cluster-control-workload-admin`), with `namespace:` changed;
3. the namespace's name in the console's runtime config,
   `workloads.extraOperableNamespaces` (Settings screen → Workloads), so the
   screen offers the buttons the grant now backs.

Run the dry-run sweep below on the namespace first. Do not declare a namespace
that another chart already owns (`kind: Namespace` in two places is a
server-side-apply ownership conflict); label it out of band instead. A
namespace left out of all three stays readable, with no Restart or Scale
button — the same as any other unenforced namespace.

**Enforcing does not evict anything. It refuses the next admission.** A
workload that has always violated the policy keeps running and fails the next
time it restarts — which is during an incident, not during the change. That is
why the dry-run sweep has to run **before** anything that adds `enforce` —
not after, whatever this doc said before whole-branch review Important 5.
`deploy/kubernetes/pod-security/namespaces.yaml` has carried `enforce` on
every namespace it declares since commit `58ca5f6`, not `warn`/`audit` alone, so the
order below is what to run before applying that file — or before syncing any
overlay, since `deploy/kubernetes/base/kustomization.yaml` now renders it too
(see the comment on its `../pod-security` resource entry) — for the first
time, and before adding any new namespace to the list:

```bash
# 1. ask the apiserver what enforcing WOULD refuse, without refusing anything.
# Run this first — before `kubectl apply -k deploy/kubernetes/pod-security`,
# before syncing an overlay that renders it, and before adding a namespace to
# namespaces.yaml with `enforce` already set.
for ns in default inference; do   # plus each namespace your overlay adds
  echo "── $ns"
  kubectl label --dry-run=server --overwrite namespace "$ns" \
    pod-security.kubernetes.io/enforce=baseline \
    pod-security.kubernetes.io/enforce-version=v1.29
done
```

A clean namespace prints only `namespace/<ns> labeled (server dry run)`. A
dirty one prints a `Warning:` line per offending pod, naming the rule it
breaks. Resolve every one — replace a `hostPath` with a PVC, drop a
capability, or move the workload to an unlabelled namespace — before
applying anything.

```bash
# 2. only once every namespace above came back clean:
kubectl apply -k deploy/kubernetes/pod-security
```

The `audit` label is the backstop for a violation created after that sweep: it
writes a `pod-security.kubernetes.io/audit-violations` annotation into the
apiserver audit log, which is readable only if audit logging is configured on
your cluster's apiserver. Treat the server-side dry run as the instrument and
the annotation as the safety net, not the other way round.

**What the label set decides.** Every write the console can make to a pod
template — restart, scale, and saving an edited manifest — is granted by a
RoleBinding into exactly the namespaces listed there and nowhere else
(`deploy/kubernetes/base/rbac-workload-operator.yaml`). Reads are not bounded
at all: **the console can show any workload's YAML anywhere the tree shows the
workload, and can write only where this policy is enforced.** That is why the
Applications → All workloads screen's YAML tab appears on an infrastructure pod but its Save
button is disabled, and why Restart and Scale do not appear there at all.

So removing a namespace from that manifest is not only a Pod Security change:
it also removes restart, scale and Save there, and `OPERABLE_NAMESPACES` in
`src/lib/workloads.ts` must lose it too or the panel offers controls that 403.
A test in each language fails on the mismatch, in both directions.

### The check that has never once been run end to end

Everything below is proven in Go tests, in vitest and by reading manifests.
None of it has been done on the cluster, and an exec's failure modes are
physical — a session that will not close, a resize that leaves the display
offset, a `Ctrl-C` that does not reach the process. Until someone has done
this, the terminal is unproven.

Two more gaps ship unexercised by anything above, worth knowing before
running this list. `deploy/docker/nginx.conf` and `vite.config.ts` carry no
automated test: the WebSocket upgrade path — `proxy_http_version 1.1`, the
`Upgrade`/`Connection` header pair, the 3600s read timeout — is checked today
by reading the directives, not by a WebSocket that actually passes through
them, so step 5 below is also the first time either file is exercised. And
switching pods while a shell is open or a YAML edit is unsaved discards both
silently, with no confirmation: `PodDetailPanel` remounts fully on every pod
selection change, by design, for every other piece of pod-scoped state. Known
and deferred, not a defect found here — worth remembering before moving
between steps 5, 8 and 10 in one sitting.

The steps below use `acme` for an application namespace your overlay added to
the grant (see "Turning Pod Security on"); substitute your own, or `inference`.

1. Before anything else, prove Pod Security is doing its job — everything below
   assumes it. In an enforced namespace, ask for the exact payload the grant
   would otherwise permit:

   ```bash
   kubectl -n acme run pod-security-probe --image=busybox --restart=Never --dry-run=server \
     --overrides='{"spec":{"hostPID":true,"containers":[{"name":"probe","image":"busybox","securityContext":{"privileged":true}}]}}' \
     -- sleep 1
   ```

   Expected: a refusal naming `violates PodSecurity "baseline:v1.29"`. **If this
   succeeds, stop** — the label is not in force and the operator grant is node
   root, which is the state the 2026-08-10 removal existed to prevent.
2. Sign in as an operator. Open **Workloads**, expand `acme`, pick a pod, read
   its logs with **Follow** on. Confirm lines arrive without reloading, and that
   the pane is still live after five minutes of silence — that depends on two
   hops agreeing, not one: `proxy_read_timeout` in `deploy/docker/nginx.conf`
   (the pod's own nginx) and the `nginx.ingress.kubernetes.io/proxy-read-timeout`
   annotation on `deploy/kubernetes/base/ingress.yaml` (the ingress in front of
   it). Either being wrong cuts the connection at the same point, so a silent
   cut here does not by itself say which one to fix.
3. Switch **Previous container** on for a pod that has restarted. Confirm the
   output is the dead instance's, not the running one's.
4. Confirm the **Terminal** tab tells that operator it needs an admin account,
   and confirm the apiserver agrees: opening one anyway must fail, not connect.
5. Sign in as an admin. Open a shell. Run `top`, resize the browser window, and
   confirm the program reflows — that is channel 4 reaching the pty. Press
   `Ctrl-C` and confirm it reaches the process. Close the tab.
6. Open **Tasks**. Confirm there is one row for the session, that it names the
   pod and container, that its outcome is `Succeeded · 101`, and that the
   interval between `startedAt` and `finishedAt` matches how long the shell was
   open. A row saying `500`, or no row at all, is `statusRecorder.Hijack` or
   `isExecUpgrade`.
7. Restart a Deployment in `acme` from the panel, then scale it to zero and
   back. Confirm each leaves one row on Tasks naming the action rather than the
   request — `restart deployment acme/api`, not `patch deployments/api`.
8. Open a pod in `rook-ceph` or `monitoring`. Confirm the panel shows **no**
   Restart or Scale button and says why; confirm the **YAML tab still opens and
   shows the manifest** — reads are not bounded — and that its **Save button is
   disabled** with a reason, rather than 403-ing after an edit has been typed.
   Then confirm the apiserver agrees:

   ```bash
   kubectl auth can-i patch  deployments.apps -n acme     --as-group=frame:operators --as=alice@example.com
   kubectl auth can-i patch  deployments.apps -n rook-ceph --as-group=frame:operators --as=alice@example.com
   kubectl auth can-i update deployments.apps -n rook-ceph --as-group=frame:admins    --as=root@example.com
   kubectl auth can-i get    deployments.apps -n rook-ceph --as-group=frame:viewers   --as=bob@example.com
   ```

   Expected: `yes`, `no`, `no`, `yes`. A `yes` on either middle line means a
   grant escaped its namespaces and node root is one pod template away. A `no`
   on the last means the reads were bounded by mistake and the console goes
   blank on every infrastructure namespace.
9. Open the **Applications** screen as an operator and restart something in
   `acme`. That button has returned 403 since 2026-08-10 and this lot is what
   repairs it; confirm it now succeeds and leaves a Tasks row.
10. Edit a Deployment's `spec.replicas` in the **YAML** tab and apply. Confirm
    the Tasks row reads `edit deployment acme/api: spec.replicas` and that
    there is exactly **one** row, not two. Two means the dry run is being
    recorded; **none at all after a successful apply** means the label
    overflowed the 200-character cap and the apiserver refused the record.
11. Open the same object in two browser tabs, apply in one, then apply in the
    other. Confirm the second reports that someone else changed it and wrote
    nothing. That is the `resourceVersion` doing its job; a success here means
    an edit can silently overwrite another.
12. Open an object Argo CD manages and confirm the editor says so before the
    edit, not after.

### Rollout order

Turning per-user enforcement on is a five-step sequence, and the order is
load-bearing — not a preference, a dependency chain.

**This rollout cannot start until the console's real hostname is decided.**
It has been asked about and is not yet answered. `RP_ID` governs the *only*
credential the bootstrapped admin can ever hold (step 5 below), and a wrong
value there strands them with no way back short of the node's own
kubeconfig — so `deploy/kubernetes/authd/deployment.yaml` ships `RP_ID` /
`RP_ORIGIN` as `REPLACE_HOSTNAME`, the same placeholder token
`base/ingress.yaml` uses, rather than a guessed hostname someone could
deploy by accident believing it was configured. See step 2 below for where
to set it once the hostname is chosen, and the section after this sequence
for why the value matters as much as it does.

This order was rewritten on 2026-09-08 (whole-branch review, I5 and C5). The
previous one could not be executed: its step 1 said to bootstrap the first
admin *and* enrol a passkey "while the old anonymous path still works", but
the "Passkeys" entry, `LoginView` and `PasskeysDialog` all ship in the new UI
image, which lives in the same `Deployment` object as the `uiproxy` sidecar.
Applying it *is* the step that closes the anonymous path, so the two halves
of that step could not both hold. It also never said to build the uiproxy
image at all, so an operator following it reached the atomic step with the
pod in `ImagePullBackOff` and the ServiceAccount's direct RBAC already gone.

The key fact that makes the new order work, and that the old one missed:
**`/auth/bootstrap` does not go through the uiproxy.** The browser reaches it
through nginx's `location /auth/`, and authd creates the `FrameUser` under
its own ServiceAccount. So bootstrapping *after* impersonation is live works
fine — there is no chicken-and-egg.

1. **Build, push and retag every image the new `Deployment` names.** Nothing
   is applied yet.

   ```bash
   make docker-build-ui docker-push-ui           IMG_UI=<registry>/frame-ui:<tag>
   make docker-build-uiproxy docker-push-uiproxy IMG_UIPROXY=<registry>/frame-uiproxy:<tag>
   make set-image-ui set-image-uiproxy           IMG_UI=… IMG_UIPROXY=…   # or -prod
   ```

   `frame-uiproxy` is a second image in the same pod, and it was missing from
   the base and both overlays' `images:` until this was written — so
   `frame-uiproxy:latest` was never retagged and the kubelet went looking for
   it on Docker Hub. Render the overlay and check both images before
   applying: `kubectl kustomize deploy/kubernetes/overlays/production | grep
   'image:'`.

2. **Replace `REPLACE_HOSTNAME` with the real hostname in both `RP_ID` and
   `RP_ORIGIN`** (`deploy/kubernetes/authd/deployment.yaml`). Before step 4,
   not after: `RP_ID` is what WebAuthn binds a credential to, and a wrong one
   fails at the enrolment ceremony — the one moment where the first admin has
   no other way in. This is server configuration and depends on nothing else,
   so there is no reason for it to be late — and this whole rollout cannot
   reach this step at all until the hostname is decided (see above). See the
   open question below for what a wrong value costs.

3. **Apply the tier bindings** (`rbac-tier-bindings.yaml`) and the per-kind
   tier `ClusterRole`s. Before step 4 for the same reason as always: once
   impersonation is live, a token carrying `frame:admins` buys nothing until
   that group is actually bound to `frame-admin`.

   Check what a tier grants before trusting it. `go test ./test/manifests/`
   asserts the invariants that matter — an operator can cordon, a viewer
   cannot, and no tier below admin reaches `frameusers`.

4. **Apply the new `Deployment` (the `uiproxy` sidecar swap and the new UI
   image) and the ServiceAccount's RBAC change together.** These are one
   atomic change, not two: the new `deployment.yaml` requires impersonation to
   reach the apiserver at all, and the new `rbac.yaml` is what removes the
   ServiceAccount's direct `cluster-control-viewer`/`cluster-control-operator`
   binding and replaces it with `impersonate` on `users` and the three
   `frame:` groups.

   **Two preconditions, or the console does not start at all — not just
   `/auth/`.** Both are verified against a real `nginx -t`, not assumed, and
   both are explained at length in `deploy/docker/nginx.conf` and
   `deploy/kubernetes/base/deployment.yaml` themselves:

   - **The authd `Service` must already exist and resolve.** `nginx.conf`'s
     `location /auth/` proxies to it with a literal hostname, which nginx
     resolves once, at startup — not at request time. If the Service object
     is missing (authd is Stage 1; something would have had to delete it),
     nginx's config test fails with `[emerg] host not found in upstream` and
     the pod never becomes ready, taking every route down, not only `/auth/`.
   - **The `frame-auth-tls` Secret must exist and carry `ca.crt`.** It is what
     `deploy/kubernetes/base/deployment.yaml` projects into
     `/etc/frame-auth-ca/ca.crt`, which `nginx.conf`'s
     `proxy_ssl_trusted_certificate` reads to verify authd's TLS certificate.
     cert-manager populates it from `deploy/kubernetes/authd/certificate.yaml`
     (Stage 1, applied first) — if it is missing, or present without
     `ca.crt`, nginx fails with `[emerg] cannot load certificate
     "/etc/frame-auth-ca/ca.crt"`, same outcome: the whole console fails to
     start.

   **Between this step and the next, nobody can use the console.** Say it out
   loud rather than discovering it: every request now has to arrive as an
   impersonated `FrameUser`, and none exists yet. That is expected, it is
   minutes long, and step 5 ends it.

5. **Bootstrap the first admin from the browser, then enrol a passkey
   immediately.** From the browser, not `curl`, and this is the whole point:
   `/auth/bootstrap` answers with a `Set-Cookie` for a 12-hour session
   (`SessionTTL`), and that session is the *only* way to enrol a passkey
   (`/auth/register/begin` reads the account off that cookie). A `curl` leaves
   the cookie in a jar the browser will never see.

   Open the console — it shows the login screen — and in the devtools console,
   on that same origin:

   ```js
   await fetch('/auth/bootstrap', {
     method: 'POST',
     headers: { 'Content-Type': 'application/json' },
     body: JSON.stringify({ token: '<the frame-auth-bootstrap Secret>', email: 'you@example.com' }),
   })   // 204 on success
   ```

   Then reload. `currentSession()` mints a bearer token from the cookie and
   the console opens as an admin. **The very next thing to do is enrol a
   passkey**, via System → Accounts and access → Passkeys, also reached from the user menu
   (`src/components/PasskeysPanel.tsx`). The account bootstrap creates has
   `passwordAuth: disabled` and no credential of any kind
   (`internal/authd/server_bootstrap.go`); a passkey is the only credential it
   can ever acquire, and it can only be enrolled from inside that 12-hour
   window. Let the cookie lapse with none enrolled and there is no way back
   through the UI or through authd at all: recovery means hand-editing the
   `FrameUser`'s status or deleting the `ValidatingWebhookConfiguration` that
   guards the last admin, and both need the node's own kubeconfig.

   If an admin `FrameUser` already exists, `/auth/bootstrap` answers 404 by
   design (`AdminCount() > 0` closes it before the token is even checked) —
   sign in as that account instead.

**Rollback** is re-applying the previous kustomization (the old
`deployment.yaml` + `rbac.yaml`, before this lot). Accounts created in step 5
survive it — `FrameUser` objects are ordinary CRs, untouched by which sidecar
or RBAC is currently applied — so a rollback and a later re-attempt does not
need to bootstrap again.

**If you are stranded**, the way back is the node's own kubeconfig:
cluster-admin outside Hearthrack's RBAC entirely, used either to fix the missing
piece by hand or to re-apply the previous kustomization. That identity is in
`system:masters`, which is why the FrameUser webhook's role-change guard
admits it — see the RBAC section above.

**Open question, not yet answered: what is the console's real hostname?**
`deploy/kubernetes/authd/deployment.yaml` sets `RP_ID: REPLACE_HOSTNAME` and
`RP_ORIGIN: https://REPLACE_HOSTNAME` — the same placeholder token
`base/ingress.yaml` uses, deliberately, so that nobody can apply this
manifest by accident believing it is configured. It has been asked and is
not yet answered. `RP_ID` is what WebAuthn binds a credential to: a browser
will only complete a passkey ceremony when the page's origin matches
`RP_ORIGIN` and its domain matches or is a suffix of `RP_ID`. This matters
more than an unresolved placeholder normally would, because passkeys are
wired into the UI now (`src/components/LoginView.tsx`'s "Sign in with a
passkey", `src/components/PasskeysPanel.tsx`'s enrolment form) and step 5
above depends on one: the bootstrapped admin's *only* credential is a
passkey enrolled in the 12-hour window after bootstrap, and that enrolment
ceremony is exactly where a wrong `RP_ID` bites. It does not fail loudly,
and it does not fail invisibly-later either — it fails at the one moment
that matters, stranding the first admin before they have any other way in,
since authd serves no password sign-in to fall back on.

**This changes what "step 4" can mean in practice.** `authd` is already
running when step 1 executes (it has been since Stage 1), so the `RP_ID` /
`RP_ORIGIN` that actually govern the bootstrap admin's enrolment ceremony
are whatever is *already deployed* on that running pod at that moment — not
whatever step 4 will eventually set. **Confirm the currently-running value
is the decided hostname before starting step 1**, once the hostname has
been decided, and correct it now if the two differ. Step 4 remains the
place to *apply* a corrected value if that hadn't already been done — but by
the time this rollout reaches step 4, it is too late for it to help the
account created in step 1: a passkey enrolled against a wrong `RP_ID` does not
become valid retroactively when `RP_ID` is fixed later, because a passkey
is bound to the domain it was created for, not to the account.

### Inviting a second person

1. Sign in as an admin, open **Accounts**, choose **Invite**, give an address
   and `viewer` or `operator`.
2. Copy the link and send it however you already talk to that person. Hearthrack
   sends no mail: Hearthrack has no mail path, and adding one is a
   separate project.
3. They open the link and enrol a key. The link then dies — refused because
   the account holds a credential, not because a flag was flipped. Nothing
   needs cleaning up. **They do not land signed in.** The link's session is
   an enrolment session, sealed under its own purpose and good only for the
   two WebAuthn enrolment routes — it cannot mint a token and it cannot call
   `/auth/invite`. Once the key is enrolled, they hold no session at all and
   sign in normally, the same as anyone else (see `src/components/InviteAcceptView.tsx`).
4. To make someone an admin, invite them as an operator or viewer first and
   change the role in the table. An invitation cannot create an admin:
   `authd` acts under its own ServiceAccount, and admission refuses a
   `spec.role: admin` create from anyone who is not already an admin — the
   guard that stops everything holding `create frameusers` from minting one.
5. To cut someone off, set their `spec.state` to `disabled` in the Accounts
   table. Their keys stay enrolled; re-enabling restores them without a new
   ceremony. An open session stops working within one token lifetime (15
   minutes by default), because every identity-issuing route in `authd`
   checks `spec.state` before it will mint or re-mint anything for that
   account (see [crd-reference.md](crd-reference.md), "FrameUser").

**None of the writes in steps 1-3 appear on the Operations screen (Activity → Operations).** Invitation,
acceptance, enrolment, revocation and the original bootstrap all go to
`authd` directly, by `fetch` from the browser to `/auth/*`. They never pass
through `frame-uiproxy`, and it is the proxy — not the apiserver, and not
`authd` — that records a `FrameTask` for each write it forwards
(`internal/uiproxy/recorder.go`). So creating someone's account and removing
their sign-in credential, the two most privilege-affecting things this
console can do, leave no `FrameTask` at all.

They are not unrecorded: `authd` logs each of them, so
`kubectl -n cluster-control logs deploy/cluster-control-auth` is where that
trail lives. But the Operations screen advertises itself as "every write made
through the UI", and for these five routes it is not — a reader who takes
that promise literally will look at an empty Tasks list and conclude the
invitation never happened. Role and state changes from the Accounts table
*do* appear there, because those go through the proxy to the apiserver; only
the `authd` routes are missing.

Making `authd` write `FrameTask`s would close the gap, and is deliberately
not done here: it would give the identity provider a second write path into
the cluster API and a reason to hold `create frametasks`, which is a design
change rather than a documentation fix.

> **The check that has never once been run end to end.** Invite a viewer.
> Accept it in a separate browser profile and enrol a key — per step 3
> above, that ends the enrolment session, not a signed-in one. Sign in as
> the viewer with the new key. While signed in, open System → Accounts and
> access → Passkeys (`src/components/PasskeysPanel.tsx`) and use the revoke
> confirmation: a `.tsx` component cannot be exercised by the test suites available
> here, so it needs a human's eyes once. Expect a **409**, not a deletion:
> the viewer holds exactly one key at this point, and `RemoveCredential`
> refuses to strip a passkey-only account of its last credential
> (`server_credentials.go:116-124`) — the confirmation dialog still opens
> and stacks correctly, which is what is under test, and the refusal is
> correct, not a bug to chase. Then, still signed in as the viewer, attempt
> to cordon a node and confirm a **403** and a `FrameTask` recording the
> refusal. Finally, disable the account from the admin's Accounts screen and
> confirm the viewer's console returns to the login gate within one token
> lifetime without anyone clearing a cookie. **Until all of this has been
> done on the cluster, per-user identity is proven only in envtest and by
> `SubjectAccessReview`.**

### Running the storage-version migration

`hack/migrate-storage-version.sh` is **not** runnable under any of these
tiers, deliberately. It needs `patch` on every Hearthrack resource *and* `patch` on
`customresourcedefinitions/status` in `apiextensions.k8s.io` — a group no
Hearthrack tier mentions, and one where that single verb means "change which
version is stored for any CRD in the cluster", for any operator, not just
this one. That is cluster-admin power wearing a narrow name, and shipping a
bindable `ClusterRole` for it would invite exactly the mistake this section
is otherwise arguing against. Run the migration as a cluster administrator.

### Manager access to Secrets

The manager holds **nothing on Secrets cluster-wide**. It used to: one
ClusterRole rule gave it get, create, update and delete on every Secret of
the cluster, for FrameService's sake. Now:

| Where | Granted by | Verbs | Used for |
|---|---|---|---|
| the manager's namespace (`frame-system`) | Role `frame-manager-role` (generated from the `namespace=frame-system` markers) | get, create | alert token Secrets (`FrameAlertSubscription.spec.tokenSecretRef`, alert namespace = the manager's), the ceph-mgr dashboard account `frame-ceph-dashboard`, a FrameInstall's `<name>-kubeconfig` (created there when `POD_NAMESPACE` is set, which both install paths do) |
| same | same Role, `resourceNames: [frame-ceph-dashboard-state]` | get, update | the ceph-mgr login gate's state |
| each namespace you list | RoleBinding to ClusterRole `frame-manager-secret-reader` | get | FrameMachine `spec.bmc.credentialsRef`; FrameInstall `sshKeyRef`, `cluster.joinTokenRef` and its machine's BMC credentials |
| each namespace you list | RoleBinding to ClusterRole `frame-manager-secret-writer` | get, create, update, delete | FrameService: its API key Secret and binding Secret in its own namespace, and one copy in every `spec.binding.projectTo` namespace; a FrameInstall's kubeconfig if the manager has no `POD_NAMESPACE` |

Never granted anywhere: list, watch, patch. Every access is a by-name GET
(the manager's cache is disabled for Secrets, `cmd/main.go`) or a
CreateOrUpdate/Delete.

Grant a namespace — Helm:

```yaml
rbac:
  managerSecretAccess:
    read: [default]        # where FrameMachines / FrameInstalls live
    write: [apps, team-a]  # FrameService namespaces and their projectTo targets
```

Kustomize: the recommended overlay, `config/overlays/production`, holds the
bindings in `secret-access.yaml` — as shipped, one: `default` (reader: the
namespace the samples and this guide put FrameMachines and FrameInstalls
in). Nothing is bound to the writer: which namespaces hold FrameServices is
yours to say. `frame-system` (alert tokens, ceph-mgr) is covered by the
Role. To adapt it: list the namespaces holding each kind —

```bash
kubectl get framemachines,frameinstalls -A        # → reader
kubectl get frameservices.services.plume-labs.io -A \
  -o custom-columns=NS:.metadata.namespace,PROJECT:.spec.binding.projectTo   # → writer, own ns + each projectTo
kubectl get framealertsubscriptions -A            # must all be in frame-system
```

— and add one RoleBinding per namespace to `secret-access.yaml`, same
shape as the one there (subject `frame-system:frame-controller-manager`).
`test/managerrbac` renders the overlay and pins its bindings: update its
expected list along with the file. By hand, the same binding is:

```bash
kubectl -n default create rolebinding frame-manager-secret-reader \
  --clusterrole=frame-manager-secret-reader \
  --serviceaccount=frame-system:frame-controller-manager
```

**When a FrameService is declared**, bind the writer in its namespace and
in each namespace of its `spec.binding.projectTo`, before or right after
creating it (until then it stays degraded with `SecretAccessForbidden`,
which names the namespace):

```bash
kubectl -n <namespace> create rolebinding frame-manager-secret-writer \
  --clusterrole=frame-manager-secret-writer \
  --serviceaccount=frame-system:frame-controller-manager
```

(an inference instance whose [API key is yours](crd-reference.md#an-api-key-of-your-own) needs only `get` on it),
and add the same RoleBinding to `secret-access.yaml`, or the next
`make deploy-production` won't carry it on a fresh install. When the last
FrameService of a namespace goes, remove its binding the same way.

A namespace left out fails closed and says so: a FrameMachine's BMC read
returns Forbidden in its status (CredentialsUnavailable: no BMC polling,
no power control); a FrameService degrades with reason
`SecretAccessForbidden`, naming the namespace and the ClusterRole —
whether it's the API key Secret, the binding Secret or a projection. A
FrameService being deleted whose projection namespace is no longer
granted keeps its finalizer, with the same reason and "deletion waits
(finalizer kept)": removing the finalizer would orphan the projected
Secrets.

**What stays broad, and why.** Inside a granted namespace, the grant covers
every Secret of that namespace. RBAC can't do better here: the names come
from user specs (`credentialsRef`, `sshKeyRef`, `joinTokenRef`,
`spec.binding.secretName`), a `create` can't be limited by `resourceNames`,
and RBAC has no label selector. So keep FrameMachine/FrameService objects
out of namespaces holding unrelated secrets. The manager doesn't create
these RoleBindings itself: to do so it would need `bind` on the ClusterRole
and create on RoleBindings everywhere, which amounts to the cluster-wide
grant this replaces. `test/managerrbac` checks all of this against a real
apiserver, with the manager's identity and the RBAC rendered from the
deployed overlay.

---

## Registering a machine's BMC

Lot 1 (hardware over Redfish, 2026-09-10) added `FrameMachine`: a controller
polls a physical server's baseboard management controller (BMC) over Redfish
and writes inventory, sensors and the recent event log into `.status`; the
console reads it, and a `patch` on `spec.powerRequest` is how the console
powers the machine on, shuts it down or restarts it. Full design in
[`docs/superpowers/specs/2026-09-10-lot1-hardware-redfish-design.md`](superpowers/specs/2026-09-10-lot1-hardware-redfish-design.md).

**Registering a machine is a `kubectl` step, not a console form, and that is
deliberate.** Creating a `FrameMachine` is useless without the Secret beside
it holding the BMC's credentials, and — see "RBAC" above — **no console tier
is granted `secrets`**. Giving the console a way to register one would need
either a tier that can write Secrets directly (widening exactly the grant
this project has repeatedly refused to hand out, see "RBAC" above) or a back
door where the operator holds credentials on the caller's behalf and
mediates the write on request. Both are decisions in their own right, and
neither is taken here — this is documentation, not a place to smuggle one in.

**Two prerequisites, both worth confirming before writing the manifest
below.**

1. **The operator must reach the BMC's address at layer 3.** On a shared LOM
   port the BMC sits on the same `/24` as everything else and this is free;
   on a separate management VLAN it needs a route. **If you applied the
   containment policy**, it restricts the `cluster-control` namespace (see
   "Containing the control-plane UI" in [runbook.md](runbook.md)) — but
   nothing today restricts *this* traffic: that policy scopes ingress to the
   UI, not `frame-system`'s egress, and no `NetworkPolicy` names
   `frame-system` or a BMC's address at all. So the operator's egress to a
   BMC is unrestricted in practice, not because policies are off everywhere,
   but because none has ever been written for this path. If one ever is, a
   BMC's address is the first thing it needs an allow rule for.
2. **The BMC account needs `VirtualPowerAndResetPriv` to act, not just
   `LoginPriv` to read.** Verified against a real iLO4's captures
   (`internal/redfish/testdata/ilo4-real/reset_403_insufficient_privilege.json`,
   that directory's `PROVENANCE.md`): an account holding only `LoginPriv`
   reads the whole inventory — Systems, Chassis, Memory, Processors,
   EthernetInterfaces, the log — without error, and is refused with `403
   Base.0.10.InsufficientPrivilege` the moment a power action reaches
   `ComputerSystem.Reset`. Privileges are visible per-account at
   `/redfish/v1/AccountService/Accounts/<n>/` under `Oem.Hp.Privileges`. A
   machine registered with a read-only account looks fully working — the
   screen populates, sensors read, the event log shows — and every power
   button on it fails silently until someone reads
   `status.lastPowerActionError` (or the `PowerActionFailed` Warning Event)
   and works out why.

   That argues for **two BMC accounts** — one read-only for polling, one
   privileged for power actions — so a leaked polling credential cannot act
   on the machine. This lot deliberately does not add a second
   `credentialsRef` to `spec.bmc` for it: one account holding both
   privileges already works end to end, and which action would use which
   Secret, and what happens when only one is configured, is a design
   decision of its own — out of scope for a documentation task to smuggle
   in.

Register the machine — the Secret first, the object second. The manager
may read Secrets only in namespaces granted to it (see "Manager access to
Secrets"): `default` must be in `rbac.managerSecretAccess.read`, or bound
by hand.

```bash
# The credentials never enter the repo and never enter the console.
kubectl create secret generic ml350-g9-ilo \
  --namespace default \
  --from-literal=username='<iLO user>' \
  --from-literal=password='<iLO password>'

kubectl apply -f - <<'EOF'
apiVersion: frame.plume-labs.io/v1beta1
kind: FrameMachine
metadata:
  name: ml350-g9
  namespace: default
spec:
  bmc:
    address: 192.0.2.236
    credentialsRef: ml350-g9-ilo
    tls:
      insecureSkipVerify: true
EOF

kubectl get framemachine ml350-g9 -o wide
```

`tls.insecureSkipVerify: true` is what an iLO4's factory self-signed
certificate needs — there is no permissive default
(`api/frame/v1beta1/framemachine_types.go`'s `BMCTLSSpec`); a machine
registered without choosing this or `caBundleRef` is refused at admission by
the CRD's own CEL rule. The manifest above, with placeholders in place of
real values, is also `config/samples/frame_v1beta1_framemachine.yaml`.

**A note on `--dry-run=client` for this manifest.** Unlike a built-in kind
(a `Pod`, a `Deployment`), `kubectl apply --dry-run=client` on a CRD instance
still needs a reachable apiserver — it resolves the kind through API
discovery, not through client-side scheme, so a `FrameMachine` cannot be
validated fully offline the way core kinds can. Run in this session with no
cluster reachable, `kubectl apply --dry-run=client -f
config/samples/frame_v1beta1_framemachine.yaml` failed with `dial tcp
[::1]:8080: connect: connection refused`, not a local validation result — so
run it against a real (even disposable) cluster with the CRD installed, not
offline.

Once applied, `kubectl get framemachine ml350-g9 -o wide` shows a
`Reachable` column, and `status.conditions[].reason` carries why. See
[runbook.md](runbook.md) for the full reason vocabulary — `TLSError` is the
one to expect immediately after this step, since that self-signed
certificate has to be accepted or trusted explicitly.

### The check that has never once been run end to end

No BMC was reachable when this lot was written or documented. What backs the
claims above is 26 HTTP responses captured 2026-09-10 from a real HP
ProLiant ML350 Gen9 running iLO 4 v2.77, in three power states
(`internal/redfish/testdata/ilo4-real/`, provenance in that directory's
`PROVENANCE.md`), and the Redfish client is tested against them. **No
console has ever been opened against a live machine, no power action has
ever been sent to real hardware, and the captured machine has no operating
system installed** — so the `PostState` (and the sensor behaviour) a
*booted* machine reports has never been observed, and the controller treats
an unrecognised post state on a powered-on machine as trustworthy for
exactly that reason (see runbook.md, "Why a machine can show no sensors and
be perfectly healthy").

1. Register the machine, as above.
2. Watch `Reachable` go `True` with reason `Probed`:
   `kubectl get framemachine ml350-g9 -w`.
3. Read the model and serial number on the Machines list's Inventory tab,
   and compare them against the sticker on the chassis.
4. Compare a temperature reading on the Sensors tab against the same sensor
   in the iLO's own web UI. Do this only once the machine is powered on and
   past POST — see runbook.md's six sensor states for why the tab can
   legitimately show nothing before then.
5. Find the machine's most recent power-on in the Event log tab.
6. Turn the identification LED on from the console and confirm it is lit on
   the physical chassis; turn it off and confirm the same.
7. Shut the machine down gracefully from the console. This resolves to the
   Redfish `PushPowerButton` reset type, not `GracefulShutdown` (the
   captured iLO4 does not list it — see `internal/redfish/client.go`'s
   `resolveResetType`); an installed operating system is what is supposed to
   honour that ACPI signal; the captured machine carries no OS, so whether a
   real one on this hardware powers off promptly or needs a forced cut is
   itself unverified.
8. Confirm a `FrameTask` exists naming you (your `FrameUser` email) and the
   action, on the Operations screen.
9. Power the machine back on from the console.
10. Confirm the Event log tab gained an entry for the power-on.
11. Unplug the BMC's management network cable and confirm the screen greys
    itself and reports `Reachable=False` within about five minutes (the
    controller's failure backoff), rather than showing stale data silently.

Until this has been run, hardware over Redfish is proven only against
recorded fixtures and by reading the controller and the console's logic —
not against a machine that has ever booted an operating system or been
switched by a click.

---

## Provisioning a machine with Ubuntu

Hearthrack installs Ubuntu 24.04 LTS (decision of 2026-09-29, replacing the Debian
base of 2026-09-11: the NVIDIA GPU Operator publishes driver images for
Ubuntu 24.04 and none for Debian). `internal/provision` renders a subiquity
autoinstall document per machine and serves it over cloud-init's NoCloud
datasource, remasters the Ubuntu server ISO so it boots straight into that
install, drives the install over the BMC, checks the result over SSH and
joins k3s; the `FrameInstall` CRD plus its controller sequence all of that
against a real BMC. `frame-provisiond` builds the images and serves them —
and their seeds — to the machine's BMC. Full design in
[`docs/superpowers/specs/2026-09-29-provisioning-ubuntu-design.md`](superpowers/specs/2026-09-29-provisioning-ubuntu-design.md).

The base image must be the Ubuntu live-server ISO. A base whose `grub.cfg`
boots no `/casper/` kernel (a Debian netinst boots `/install.amd/vmlinuz`)
is refused at build time: any other installer ignores autoinstall and would
wait on its first question, on a machine reachable only by its BMC.

This assumes the machine is already a registered, reachable `FrameMachine`
(the "Registering a machine's BMC" section above) — `FrameInstall` drives
the BMC the same way the console's power actions do, over the object
already registered there.

### 1. Create the SSH key Secret

`FrameInstallSpec.sshKeyRef` names a Secret holding `id` (private) and
`id.pub` (public) — only the public half ever reaches an installer image,
written into the autoinstall document's `ssh.authorized-keys`. The
FrameInstall's namespace must be granted to the manager for reading (see
"Manager access to Secrets").

```bash
ssh-keygen -t ed25519 -f /tmp/frame-install-key -N "" -C "frame-install"
kubectl create secret generic frame-install-ssh \
  --namespace default \
  --from-file=id=/tmp/frame-install-key \
  --from-file=id.pub=/tmp/frame-install-key.pub
shred -u /tmp/frame-install-key /tmp/frame-install-key.pub
```

### 2. Deploy frame-provisiond, expose its media listener, set its URL

`kubectl apply -k config/default` (step 2 above) already applies
`config/provisiond` — it is wired in unconditionally, with no toggle on the
kustomize side. It creates two Services, both `ClusterIP`:
`frame-provisiond` (the build API, which the manager calls) and
`frame-provisiond-media` (the media listener, which the BMCs fetch from).
Neither is reachable from the management network as installed. Two things
are needed before a `FrameInstall` can do anything against a machine:
expose the media listener, then name the address it is exposed at.

#### Exposing the media listener

A BMC fetches the installer image, and the live installer fetches its
autoinstall seed and posts its progress, from `frame-provisiond-media`
(port 8081). Choose how the management network reaches it:

- **NodePort** — a fixed port of your choosing, so the BMC's boot media
  configuration can name a stable address. Pick one free on your
  management network: before this change every Hearthrack install opened
  30581, so a second Hearthrack cluster on the same network, or anything else
  holding that port, collides with it.
- **LoadBalancer** — if the cluster has a load balancer implementation
  (MetalLB, kube-vip…), with `loadBalancerSourceRanges` set to the BMCs'
  network.

Whichever you pick, **restrict it to the BMCs' network**:

- `externalTrafficPolicy: Local` is recommended. It keeps the client's
  source address, so a `NetworkPolicy` on the `frame-provisiond` pods can
  admit the BMC CIDR (and the installed machines' install-time addresses,
  which fetch the seed and post the beacon) and nothing else; with the
  default `Cluster`, traffic is SNATed and the source a policy sees is a
  node. Its cost: only the node running frame-provisiond answers, so a
  NodePort URL must name that node — or use a LoadBalancer, which routes
  to it for you.
- Or filter on the nodes' firewall (the NodePort on every node, or the
  load balancer's address), admitting only the BMC network.

Know what is being exposed: **plain HTTP**, no TLS, and each image's URL
carries its token (`/iso/<token>.iso`, `/autoinstall/<token>/`). The
token is the only thing that keeps one machine's image from another; a
host on the path or able to reach the port with a guessed or observed
token can fetch the image. No secret ever enters an image (the join token
and SSH private key are not in it), which is what makes this exposure
acceptable at all — but keep it off networks the BMCs do not need.

Kustomize: `config/overlays/production/kustomization.yaml` carries the
patch, commented out — copy it into your overlay and set your port:

```yaml
patches:
- target: {kind: Service, name: frame-provisiond-media}
  patch: |
    - op: replace
      path: /spec/type
      value: NodePort
    - op: add
      path: /spec/externalTrafficPolicy
      value: Local
    - op: add
      path: /spec/ports/0/nodePort
      value: 30581   # yours: a port free on the management network
```

Helm: `provisiond.media.service.*` —

```bash
helm upgrade frame charts/hearthrack --reuse-values \
  --set provisiond.media.service.type=NodePort \
  --set provisiond.media.service.nodePort=30581 \
  --set provisiond.media.service.externalTrafficPolicy=Local
# or: type=LoadBalancer plus
#   --set 'provisiond.media.service.loadBalancerSourceRanges={192.0.2.0/24}'
# Upgrading a release from a chart that predates provisiond.media.service?
# Use --reset-then-reuse-values plus --set provisiond.media.nodePort=null:
# --reuse-values brings back that chart's default for the removed key
# (docs/upgrading.md).
```

The chart refuses `nodePort`, `externalTrafficPolicy` or
`loadBalancerSourceRanges` while the type is still `ClusterIP`, and fails
outright on the removed `provisiond.media.nodePort` key (see
`docs/upgrading.md`).

**While the media listener is not exposed, Hearthrack says so instead of
waiting.** The shipped media URL is the placeholder
`http://ci-placeholder.invalid:30581` (`.invalid` never resolves, RFC
2606). The manager starts with it (or with none at all: the flag is
checked for syntax only at start-up, and logs that FrameInstall will
refuse), and every `FrameInstall` then fails at once — phase `Failed`,
`failedPhase: Pending`, before the BMC is touched or an image built — with
a message naming the placeholder and telling you to expose
`frame-provisiond-media` and set the URL. What Hearthrack cannot check is
whether a real, well-formed URL actually reaches the Service: point it at
an address the BMC cannot reach and the install fails later, at the
`MediaAttached` deadline. Hence the `curl` from the management network
below.

#### Setting the media URL

**The manager's `--provisiond-media-url` flag** (`config/manager/manager.yaml`)
ships `http://ci-placeholder.invalid:30581`. Patch it to the base URL a
machine's BMC — on the management network, not the pod network — reaches
the media listener you exposed above at, e.g. `http://192.0.2.10:30581`.
The manager refuses to start on a malformed value (`cmd/main.go`'s
`validateProvisiondMediaURL`); an unset value or the placeholder only make
`FrameInstall` refuse, as described above. The Helm chart takes this as
`provisiond.media.url`, required at render time while
`provisiond.enabled` is true — see "Installing the operator via Helm"
below.

**`frame-provisiond`'s own `MEDIA_URL` environment variable** carries the
same placeholder, from the same one value. Both manifests set it —
`config/provisiond/deployment.yaml` and
`charts/hearthrack/templates/provisiond-deployment.yaml` — to
`http://ci-placeholder.invalid:30581`, matching the manager's flag above
exactly, because it is the same address seen from the other side: the
manager hands it to a BMC's boot arguments, provisiond bakes it into the
image those arguments point at. `cmd/provisiond/main.go`'s
`validateMediaURL` refuses to start on an unset or malformed value, so left
at the placeholder the pod starts and the manager refuses every install.

*An earlier version of this step said, as something measured, that neither
manifest set `MEDIA_URL`. That was true when it was written and stopped
being true in commit `ff407fd`, which wired it into both from one value. It
also prescribed `kubectl set env` on a Helm-managed Deployment, which takes
field ownership away from Helm and makes the next `helm upgrade` report a
conflict — this estate has already lost a release to exactly that. And it
named a Deployment called `provisiond`; the object is `frame-provisiond`
(`config/default/kustomization.yaml` adds the `frame-` prefix).*

Patch it the way you installed it, never with `kubectl set env`:

```bash
# Helm — one value feeds the manager's flag and provisiond's env var:
helm upgrade frame charts/hearthrack --reuse-values \
  --set provisiond.media.url=http://192.0.2.10:30581

# kustomize — edit the two literals in the tree, then re-apply:
#   config/manager/manager.yaml       --provisiond-media-url=...
#   config/provisiond/deployment.yaml MEDIA_URL
kubectl apply -k config/default
kubectl rollout status deployment/frame-provisiond -n frame-system
kubectl rollout status deployment/frame-controller-manager -n frame-system
```

> `--reuse-values` drops any value added to `values.yaml` since the last
> install. Render offline first (`helm template ... | less`) if this release
> is older than the chart.

A cluster that will never provision a machine does not need either value:
install with `--set provisiond.enabled=false`, and the manager starts
without the flag. It refuses `FrameInstall` reconciliation instead, naming
the missing setting on the object.

Then confirm the media listener actually answers from where a BMC would
reach it — from a host on the management network, not from inside the
cluster, which proves nothing about it (and, if you restricted it, check
that a host outside the BMC network is refused):

```bash
curl -sf http://192.0.2.10:30581/healthz && echo "media listener reachable"
```

### 3. Facts about this machine, worth knowing before you point this at it

- **The install network must offer DHCP.** The autoinstall seed is fetched
  over HTTP before its own `network:` section applies, so the live
  environment takes an address with `ip=dhcp` first. The installed system
  then comes up on the static address from the `FrameInstall`. The Debian
  path needed `interface=auto` on this four-NIC, one-cable machine; whether
  `ip=dhcp` finds the cabled port unaided is **not yet observed** (see
  "Not yet executed").
- **The address lands on whichever `en*` port has carrier.** The rendered
  netplan has one stanza matching every `en*` interface, `optional: true`;
  networkd configures only a link with carrier. Two cabled ports in a bond,
  or a VLAN, are declared by MAC instead (see "Bond and VLAN" below).
- **A restart mid-install is a failed install, never a resumed one.** If the
  manager restarts while a `FrameInstall` is between `Preparing` and
  `Ready`, the controller marks it `Failed` on the next reconcile rather
  than replaying the destructive sequence against a machine whose real
  state it no longer knows. Recreate the `FrameInstall` rather than waiting
  for it to continue.
- **Nothing on the controller side confirms the named disks exist on the
  machine before wiping starts.** A guard against
  `FrameMachine.status.inventory.drives` was specified, built, and then
  removed (`frameinstall_controller.go`'s comment where it used to live):
  lot 1's Redfish client leaves `Drives` nil by design (physical drives sit
  under HPE's OEM SmartStorage tree, which nothing in this codebase walks),
  and even populated, a Redfish drive name and a `/dev/disk/by-id` path are
  different namespaces a BMC has no way to reconcile. The disk-level check
  that actually runs where the disks are is the installer's own on-machine
  size assertion (the first early-command; it aborts the install before
  anything is probed or wiped) — a controller-side equivalent is on this lot's list
  of gaps to close (see "Not yet executed" below), not something silently
  covered today.
- **IML entry `1832`** warns that residual logical-volume metadata can hide
  disks from the host. The check that settles it is `lsblk -d -o
  NAME,SIZE,MODEL` on the first booted system: it must list **8** disks.
  Fewer means the metadata must be cleared before trusting any `by-id` name,
  and Redfish's SmartStorage tree exposes no action that can do it. On the
  ML350 Gen9 this lot was built against, Debian saw **7 of the 8** — the
  absent one is confirmed to be the 1000 GB backup disk, not either of the
  300 GB SAS disks the mirror layout below names, so the mirror is
  unaffected. IML `1832` was telling the truth about this chassis, and the
  extent of it is exactly the one disk. Run the check again on any other
  machine rather than assuming the same count.

### 4. Create a `FrameInstall`

Mirror layout over the two 300 GB SAS disks, confirmed present by the check
above:

```bash
kubectl apply -f - <<'EOF'
apiVersion: frame.plume-labs.io/v1beta1
kind: FrameInstall
metadata:
  name: ml350-g9-install
  namespace: default
spec:
  machineRef: ml350-g9
  confirmSerial: "<the serial from `kubectl get framemachine ml350-g9 -o jsonpath='{.status.inventory.serialNumber}'`>"
  hostname: w3
  network:
    address: 192.0.2.213/24
    gateway: 192.0.2.1
    # At least one resolver is required and the apiserver enforces it: the
    # installer fetches security updates from the Ubuntu archive by name,
    # and the installed node needs a resolver too.
    dns:
      - 192.0.2.1
  layout:
    kind: mirror
    disks:
      - byID: /dev/disk/by-id/scsi-<first 300GB SAS disk's real by-id name>
        sizeBytes: 300000000000
      - byID: /dev/disk/by-id/scsi-<second 300GB SAS disk's real by-id name>
        sizeBytes: 300000000000
  cluster:
    mode: init
    k3sVersion: v1.33.4+k3s1
  sshKeyRef: frame-install-ssh
EOF

kubectl get frameinstall ml350-g9-install -w
```

`confirmSerial` must equal Redfish's `Systems/1.SerialNumber` exactly — a
typo refuses the create rather than installing on the wrong machine. The two
`by-id` names are read off the machine itself, not off `FrameMachine`'s
inventory — see the disk-guard note above for why the console's own install
dialog asks for them as free text rather than offering a picker.

`dns` is not optional: the installer reaches the Ubuntu archive by name
(`updates: security`), and the node needs a resolver afterwards. The
apiserver refuses a `FrameInstall` without one, `provision.ValidateSpec`
refuses it again before the BMC is read, and the console's dialog asks for
it.

**Bond and VLAN** (optional) are declared in the same place, and configure the
installer's own network as well as the installed system's. **The switch must
still offer the untagged, DHCP install network on one port**: the seed is
fetched with `ip=dhcp` before its `network:` section applies (see "The
install network must offer DHCP" above). So:

- a VLAN port is hybrid: the install network native (untagged, with DHCP),
  the VLAN tagged. A tagged-only port never fetches the seed and the install
  ends on the Installing timeout, no disk touched;
- an LACP group must pass a single port's traffic before LACP negotiates
  (LACP fallback / no `suspend-individual`), for the same reason;
- provisiond's media listener must be reachable from both networks: the
  early beacon leaves from the DHCP address, the later ones from the bond or
  VLAN.

```yaml
  network:
    address: 192.0.2.213/24
    gateway: 192.0.2.1
    dns: [192.0.2.1]
    bond:                       # 802.3ad (LACP), fast rate, layer3+4 hash
      members: ["aa:bb:cc:00:00:01", "aa:bb:cc:00:00:02"]
    vlan:
      id: 20                    # rides on the bond; without one, set parentMAC
```

Ports are named by MAC, never by kernel name or glob. The address, route and
resolvers go on the top interface (`vlan<id>`, else `bond0`); the ports carry
none. An install whose machine lacks a declared MAC stops in an early-command,
before any disk is touched. Without `bond` and `vlan`, nothing changes: the
installer takes the address on the cabled `en*` port and the installed system
pins it by MAC. After the first boot, Advanced → Network → Links (from
`FrameMachine.status.network`) shows the bond, its LACP partner and the VLAN.
Bond members are `optional`: one uncabled port does not hold boot on
`systemd-networkd-wait-online`; the bond itself stays required.
Unproven on hardware until the first R730 installation; the acceptance run
checks that subiquity brings the bond and VLAN up before it looks for the
route, and that a second `netplan apply` still finds every member by its
permanent MAC once the bond has given them all the same one.

`bootMode` decides the disk layout the image carries: an EFI System
Partition on each disk for `UEFI`, a `bios_grub` partition on each disk for
`Legacy`. It is never inherited from the machine.

### 5. Read the new cluster's kubeconfig

A `cluster-init` install writes its kubeconfig — with the `server:` address
rewritten from k3s's own `127.0.0.1` to the node's real address, so it
reaches from another machine — to a Secret named `<FrameInstall
name>-kubeconfig`, in the `FrameInstall`'s own namespace by default (or the
operator's own namespace if the controller was started with
`OperatorNamespace` set — check there first if the name below 404s):

```bash
kubectl get secret ml350-g9-install-kubeconfig -n default \
  -o jsonpath='{.data.kubeconfig}' | base64 -d > ./ml350-g9.kubeconfig
KUBECONFIG=./ml350-g9.kubeconfig kubectl get nodes
```

### 6. Reinstall a node of an existing cluster from a laptop (`hearthrack bootstrap`, join)

When a `FrameInstall` cannot do it — the machine being reinstalled is the
one the controller runs on, or the cluster is too degraded to host it —
`hearthrack bootstrap` reinstalls the machine from a laptop and has it rejoin
the cluster that still exists. With `cluster.mode: join`,
`internal/provision/join.go` runs, over SSH on the freshly installed
system:

```
# the token arrives on stdin, never on a command line
sudo -n sh -c 'umask 077 && mkdir -p /etc/rancher/k3s && cat > /etc/rancher/k3s/frame-join-token'
# downloaded first, so a failed download is a failed step, not an empty `sh`
curl -sfL -o frame-k3s-install.sh https://get.k3s.io
INSTALL_K3S_VERSION=<k3sVersion> K3S_URL=<serverURL> K3S_TOKEN_FILE=/etc/rancher/k3s/frame-join-token \
  sh frame-k3s-install.sh agent --node-ip <network.address without /NN>
```

So the machine comes back as a **k3s agent** (a worker), never as a server:
this path cannot restore a control-plane or etcd member. It passes no
`--node-name`: k3s names the node after the system hostname, which the
autoinstall wrote from `hostname`, so `hostname` must be the existing
node's name exactly. No kubeconfig is produced; the Ready phase checks the
`Node` named `hostname` through the existing cluster's kubeconfig, which the
config names — and does not take the old Node's status for the new one:
Ready counts only once the Node's boot ID **and** machine ID both differ
from the ones recorded before the wipe, and its Ready heartbeat is newer
than the start of `Joining`. That heartbeat is stamped by the node's clock;
a node running behind the laptop makes a real rejoin look stale, which ends
in the `Ready` timeout, never in a false success.

**Before** running it, against the existing cluster:

```bash
kubectl drain w3 --ignore-daemonsets --delete-emptydir-data
# Stop the old agent first -- or power the machine off. A k3s-agent still
# running re-creates the Secret below within seconds of its deletion.
ssh root@w3 systemctl stop k3s-agent
# k3s refuses an agent that registers under an existing name with a new
# node password (the reinstall generated one): delete the stored one.
kubectl -n kube-system delete secret w3.node-password.k3s
# Keep the Node object itself: do NOT `kubectl delete node w3`.
kubectl get node w3 --show-labels > w3-labels.before
```

The token is the content of `/var/lib/rancher/k3s/server/node-token` on a
server node. Every secret goes in a file of its own: the command refuses a
secret file or a kubeconfig that is a symbolic link, not owned by you, or
looser than 0600, and refuses an inline `cluster.joinToken` outright.
`bmc.password` in the clear is still accepted, for existing init configs —
but then the config file itself is held to the same rules as a secret file
(0600, yours, not a symbolic link), and it cannot be combined
with `bmc.passwordFile`. `serverURL` and the kubeconfig's `server:` must
name the same host and port, as written (an IP in one and a name in the
other is refused):

```yaml
# bootstrap-w3.yaml — mode 0600; holds no secret, only paths to them
bmc:
  address: 192.0.2.200
  username: admin
  passwordFile: /home/me/frame-secrets/w3-bmc-password
  insecureSkipVerify: true
confirmSerial: "<the machine's Redfish serial>"
hostname: w3                     # the existing Node's name, exactly
network:
  address: 192.0.2.213/24
  gateway: 192.0.2.1
  dns: [192.0.2.1]
layout:
  kind: mirror
  disks:
    - byID: /dev/disk/by-id/scsi-<first disk>
      sizeBytes: 300000000000
    - byID: /dev/disk/by-id/scsi-<second disk>
      sizeBytes: 300000000000
cluster:
  mode: join
  serverURL: https://192.0.2.201:6443
  joinTokenFile: /home/me/frame-secrets/node-token
  k3sVersion: v1.33.4+k3s1       # the version the cluster runs
kubeconfig: /home/me/.kube/config   # the EXISTING cluster's; required for join
installTimeout: 120m             # optional; default 90m
bootMode: UEFI
sshKeyPath: /home/me/.ssh/frame_install
mediaBaseURL: http://192.0.2.50:8081
# no `out`: a join produces no kubeconfig, and setting one is refused
```

```bash
make bootstrap   # builds bin/frame-bootstrap
bin/frame-bootstrap -config bootstrap-w3.yaml
```

Everything above is checked before the BMC is dialled. Loading the config
stays offline: a missing `serverURL`, `joinTokenFile` or `kubeconfig`, an
`http://` server, a kubeconfig that does not parse or names another server,
an `out` on a join or a `kubeconfig` on an init are each refused by name.
Then a preflight reads the existing cluster — the one network step before
the wipe — and refuses if the Node `hostname` does not exist, if its
`InternalIP` is not `network.address`, if `kube-system/<hostname>.node-password.k3s`
still exists (it prints the `kubectl` command), or if `k3sVersion` is newer
than the server's (older is allowed, with a warning). It also records the
Node's boot and machine IDs for the Ready check; if the Node reports either
one empty, it warns that telling the reinstalled machine from the old Node
then rests on the Ready heartbeat, and goes on. The node-password Secret is
checked a second time just before `MediaAttached` — after the image is
built, the last point before the BMC inserts media and resets the machine —
because an old `k3s-agent` left running re-creates it: that is why the agent
is stopped before the Secret is deleted. Success ends with `node w3 rejoined the
existing cluster and is Ready there`.

**After**: compare `kubectl get node w3 --show-labels` with
`w3-labels.before` and re-apply whatever is missing
(`kubectl label node w3 <key>=<value>`), then `kubectl uncordon w3`.

### Not yet executed

- [ ] The remastered image boots the ML350 Gen9 unattended, in the boot mode
      Hearthrack set, without a keypress, and `ip=dhcp` finds the one cabled
      port among four.
- [ ] The static address lands on the cabled port (netplan `en*` stanza,
      carrier only), and the installed system's netplan names that port alone
      by MAC (`/etc/netplan/60-frame.yaml`); cabling a second port afterwards
      gives it no address. Rehearsed in QEMU, not on real hardware.
- [ ] The two named 300 GB disks are resolved by the early-command,
      partitioned as a mirror with an ESP on each, and a named disk that is
      absent or the wrong size aborts the install before anything is wiped
      and reports `InstallerFailed`.
- [ ] `k3s server --cluster-init` produces a cluster whose kubeconfig, as
      rewritten by Hearthrack, reaches it from another machine.
- [ ] **The installed node's own kernel command line is clean.** Hearthrack
      inserts its arguments before `---`; read `/proc/cmdline` once on an
      installed node: `ds=nocloud` must not be there.
- [ ] Hostname and `/etc/hosts`: `sudo -n true` prints nothing on stderr.
- [ ] **The whole `Installing` gate has never run on hardware.** The
      installed machine answers SSH with Hearthrack's key, the
      `sudoers.d/hearthrack` drop-in landed with mode 440, and
      `/etc/frame-install-uid` holds the UID this run generated. Any one
      failing looks identical from Hearthrack: a silence ending in the
      `Installing` timeout.
- [ ] Rebooting with the medium still attached does not stop on a prompt
      (`noprompt`).
- [ ] **The one-time boot on the iLO 4 virtual CD has never been
      observed.** On an iLO 4, `SetBootOnce` sets
      `Oem.Hp.BootOnNextServerReset` on `VirtualMedia/2` and reads it back,
      and sets no `Cd` override on the system: the ML350 Gen9's UEFI boot list also
      holds an empty physical SATA DVD (`CD.Emb.9.1`), and nothing shows a
      `Cd` override would pick the virtual drive. Tested against captured
      GETs and a fake that refuses what the captured schema refuses; never
      written to the real iLO. To see on the first install: the PATCH is
      accepted with media inserted, the flag reads back `true`, the
      `ForceRestart` boots the ISO rather than the tray or the disks, and the
      flag is back to `false` after that boot and after `EjectMedia`. The
      boot mode is not set on this firmware (its `Boot` object has no
      `BootSourceOverrideMode`); it is read from the BIOS resource
      (`BootMode: Uefi`) and the install is refused if it differs. A BIOS
      change pending for the next reset is not read.
- [ ] **Preparing's budget is provisional** (30 min): time the base
      download and the remaster on an install, and set it from that.
      Installing is no longer provisional: the first install timed on an
      ML350 Gen9 (iLO 4) took 55 minutes from the live system to the reboot
      into the installed one (squashfs over virtual media 8 min, curthooks
      30 min, postinstall with `updates: security` 6 min), plus a POST on
      each side, and passed only under a 60-minute override. The default is
      now 90 minutes; `installTimeout` still overrides it per run.
- [ ] **`hearthrack bootstrap` with `cluster.mode: join` has never run.** The
      node-password secret deletion, the rejoin under the same name and
      the labels surviving it are documented from k3s's behaviour, not
      observed. Nor is the install script's handling of
      `K3S_TOKEN_FILE` with an explicit `agent` command: read from the
      script, not run.
- [ ] **Nothing exercises `cmd/bootstrap`'s `run()` end to end.** Its
      config loading, its listener start-up and its post-`Install`
      decision are each tested in isolation (`LoadConfig`,
      `startMediaListener`, `finish`), and the function that wires them
      together is only ever read. `hearthrack bootstrap` is the path that exists
      for the day a single-node cluster dies, which is the worst possible
      day to discover a wiring mistake.

Until these run, this lot is proven only against fakes and captures.

Lot 3 (storage, 2026-09-13) adds two more items to this list, unrelated to
provisioning — see [storage.md](storage.md) for the rest of what that lot
does and does not deliver:

- [ ] **The PVC content-type webhook needs a `caBundle` or cert-manager
      before it can be installed.** The webhook manifest
      (`config/webhook/manifests.yaml`) ships in this branch, but nothing has
      applied it to a cluster; like every other admission webhook here, its
      serving certificate and the injected CA come from cert-manager (see
      "Cert-manager (required for webhooks)" above), and it has never been
      exercised against a real PVC create.
- [ ] **The node agent needs its new RBAC before the disks screen shows
      anything at all.** `deploy/kubernetes/base/node-tuning-agent/rbac.yaml`
      already grants the agent's `ClusterRole` `get`/`list`/`watch` on
      `framemachines` and `get`/`patch`/`update` on `framemachines/status` —
      the storage lot's addition — but that file has not been re-applied to
      any running agent. Until it is, the agent cannot write
      `status.storage`, and the disks screen has nothing to read.

---

## Installing the operator via Helm

Alternative to step 2 above, for the operator only. The chart at
`charts/hearthrack/` packages the CRDs, the controller Deployment, RBAC, the
webhook configuration, and (optionally) the cert-manager `Issuer`/
`Certificate` that issues the webhook's TLS. **It does not install the UI or
authd** — those still come from `deploy/kubernetes/` via kustomize (steps 3-5
above). Read `charts/hearthrack/README.md` before changing anything in the chart:
it documents two decisions (fixed `frame-` resource names instead of the
usual release-name-derived ones, and CRDs rendered from `templates/` instead
of Helm's `crds/` directory) that look like bugs and are not.

If you already have the operator running from `kubectl apply -k config/default`
and want to move it onto this chart instead of doing a fresh install, see
[upgrading.md](upgrading.md) — that migration has its own procedure and its
own caveats.

### Prerequisites

- A Kubernetes cluster, 1.29+ (`Chart.yaml`'s `kubeVersion` gate). Verified
  in this session against a kind `v1.34.0` cluster and (read-only, via
  `helm template`/`--dry-run`) against the k3s `v1.36.2+k3s1` test cluster.
- Helm — verified with v4.2.3 locally; the chart pins no minimum Helm
  version.
- cert-manager installed on the target cluster. The chart's webhooks depend
  on it by default (`certManager.enabled: true`): it issues the webhook
  serving certificate and injects the CA into both `WebhookConfiguration`s.
  See the "Cert-manager" section above for the install command. Running
  without cert-manager is possible (`certManager.enabled: false`) but shifts
  certificate issuance onto you — see "Installing without cert-manager" in
  `charts/hearthrack/README.md` before choosing that path.
- A built operator image (`Dockerfile.controller`, **not** the root
  `Dockerfile`, which builds the UI). There is no published image yet, so
  `image.repository` has no default — the chart's `required` guard fails the
  install with an actionable message rather than installing into
  `ImagePullBackOff`.

### Install

```bash
helm install frame charts/hearthrack \
  --namespace frame-system --create-namespace \
  --set image.repository=<your-registry>/frame-controller \
  --set image.tag=<tag>
```

The release name (`frame` above) is cosmetic — every object this chart
renders uses a fixed `frame-` prefix regardless of it, so any release name
produces the same `frame-controller-manager`, `frame-webhook-service`, etc.
(`charts/hearthrack/README.md` explains why this is deliberate). This exact
invocation, with a real image swapped in, is what was run end-to-end
(install → CRDs present → cert-manager issues the cert → `helm upgrade` →
`helm uninstall`) against a disposable local kind cluster while writing this
guide.

### Values worth knowing on a first install

| Value | Default | Why it matters here |
|---|---|---|
| `image.repository` | `""`, **required** | No published image exists yet; must point at an image built from `Dockerfile.controller`. |
| `replicaCount` | `1` | `2` is a supported HA configuration (leader election is always on) — see the runbook's "Failover" section for measured takeover behaviour. |
| `crds.install` | `true` | Set `false` only if CRDs are managed some other way; the chart fails the render if `true` and no CRD files are found, so this is not a silent no-op. |
| `certManager.enabled` | `true` | `false` means you provision `webhooks.certSecretName` and `webhooks.caBundle` yourself — see "Installing without cert-manager" in `charts/hearthrack/README.md`. |
| `metrics.serviceMonitor.enabled` | `false` | Turn on only if the Prometheus Operator CRDs are already installed. |
| `networkPolicy.enabled` | `false` | Off by default, matching kustomize. If enabled, the webhook rule is intentionally open on port 9443 to any source — `charts/hearthrack/README.md` explains why a source-restricted rule breaks admission on real clusters. |
| `inference.gpuMemoryMiB` | `7680` | Usable memory of one GPU, in MiB, that inference instances are sized against (`--inference-gpu-memory-mib`); `7680` suits an 8 GB-class card — set it to yours. |
| `rbac.managerSecretAccess` | `read: []`, `write: []` | Namespaces where the manager may read (FrameMachine, FrameInstall) or write (FrameService) Secrets; nothing on Secrets is cluster-wide. Upgrading from a release that had the cluster-wide rule: list every namespace holding those objects, or they fail with Forbidden — see "Manager access to Secrets". |
| `rbac.tierRoles.install` | `true` | The 27 viewer/editor/admin convenience `ClusterRole`s (three per CRD); not required by the manager itself, and bound to nobody by the chart — the group bindings that make them reachable are `deploy/kubernetes/base/rbac-tier-bindings.yaml`, part of the UI/authd kustomize path, not this chart — see "RBAC" above. |

The full, commented list is in `charts/hearthrack/values.yaml`; `charts/hearthrack/README.md`
has the complete table with the reasoning behind each default.

### Verifying the install

```bash
kubectl -n frame-system rollout status deployment/frame-controller-manager
kubectl get crd | grep plume-labs.io
kubectl -n frame-system get certificate frame-serving-cert   # if certManager.enabled
```

All three are printed by the chart's own `NOTES.txt` after `helm install`
completes. For anything beyond "did the install come up" — leader lease,
certificate expiry, webhook CA match, the single dry-run command that
exercises the whole admission path — see the "Is it healthy?" section of
[runbook.md](runbook.md), which was written and measured against a running
cluster and is not repeated here.

### Uninstalling

```bash
helm uninstall frame -n frame-system
```

Every CRD this chart installs carries `helm.sh/resource-policy: keep`, so
`helm uninstall` removes the Deployment, RBAC and webhook configuration but
**leaves the CRDs (and any CRs) in place** — verified in this session: after
`helm uninstall` on a disposable kind cluster, all eight `plume-labs.io` CRDs
then present were still there afterwards, and `helm uninstall` printed each one
under "kept due to the resource policy." (`NodeTuning` and `FrameTask` both
postdate that run and carry the same annotation, but neither was part of the
verified set.) Removing the CRDs themselves is a deliberate, separate,
manual step (`kubectl delete crd <name>`) — not exercised here, since on a
real cluster it cascade-deletes every CR of that kind. See "CRDs are
rendered from `templates/`, not Helm's `crds/` directory" in
`charts/hearthrack/README.md` for why the chart is built this way.

---

## Kustomize overlay reference

```
deploy/kubernetes/
├── base/
│   ├── namespace.yaml
│   ├── rbac.yaml
│   ├── deployment.yaml
│   ├── service.yaml
│   ├── ingress.yaml
│   ├── hpa.yaml
│   └── pdb.yaml
└── overlays/
    ├── development/      # 1 replica, debug logging
    └── production/       # production replica count, image tag
```

That tree is the UI. The operator's own overlay is separate:
`config/overlays/production/` = `config/default` + the manager's
secret-access RoleBindings (see "Manager access to Secrets").

---

## Makefile targets

| Target | What it does |
|---|---|
| `make docker-build` | Build the controller image |
| `make docker-push` | Push the controller image |
| `make docker-build-ui` | Build the UI image (the unsuffixed `Dockerfile`) |
| `make docker-build-authd` / `make docker-push-authd` | Build/push the authd image (`IMG_AUTHD`) |
| `make docker-build-agent` / `make docker-push-agent` | Build/push the node-tuning agent image (`IMG_AGENT`, default `frame-agent:latest` — it matches the name the DaemonSet declares, so `kustomize edit set image frame-agent=…` works) |
| `make docker-build-node-updates` / `make docker-push-node-updates` | Build/push the pending-updates DaemonSet image (`IMG_NODE_UPDATES`, default `frame-node-updates:latest`, the name the DaemonSet declares) |
| `make install` | Apply CRDs to the cluster |
| `make deploy-production IMG=… IMG_PROVISIOND=…` | Apply `config/overlays/production` (the recommended install), images set in a mktemp copy |
| `make diff-production IMG=… IMG_PROVISIOND=…` | `kubectl diff` of the same render — read only |
| `make undeploy-production` | Remove what `deploy-production` applied |
| `make deploy DEPLOY_DEFAULT=1 IMG=…` | Apply `config/default` — dev/e2e clusters only; refuses without `DEPLOY_DEFAULT=1` |
| `make undeploy` | Remove what `make deploy` applied |
| `make setup-test-e2e` | Create a Kind cluster for e2e tests |
| `make test-e2e` | Run e2e tests against the Kind cluster |
