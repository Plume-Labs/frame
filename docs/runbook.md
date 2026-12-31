# Runbook

Operating the Hearthrack operator: what healthy looks like, what breaks, and what
to do about it. Every timing and command here was measured against the k3s
test cluster, not inferred from the manifests.

Throughout: the manager is the Deployment `frame-controller-manager` in
namespace `frame-system`.

## Is it healthy?

Four things, in the order they fail:

```bash
# 1. The manager is running.
kubectl get deploy -n frame-system frame-controller-manager

# 2. Exactly one replica holds the leader lease, and it is being renewed.
kubectl get lease -n frame-system b9bf5a0e.plume-labs.io \
  -o custom-columns='HOLDER:.spec.holderIdentity,TRANSITIONS:.spec.leaseTransitions,RENEW:.spec.renewTime'

# 3. The webhook certificate is issued and not near expiry.
kubectl get certificate -n frame-system \
  -o custom-columns='NAME:.metadata.name,READY:.status.conditions[?(@.type=="Ready")].status,NOTAFTER:.status.notAfter,RENEW:.status.renewalTime'

# 4. The CA in the webhook configurations matches the certificate that was issued.
CA=$(kubectl get secret -n frame-system webhook-server-cert -o jsonpath='{.data.ca\.crt}')
for k in validatingwebhookconfiguration mutatingwebhookconfiguration; do
  for n in $(kubectl get $k -o name | grep frame); do
    B=$(kubectl get $n -o jsonpath='{.webhooks[0].clientConfig.caBundle}')
    [ "$B" = "$CA" ] && echo "$n OK" || echo "$n MISMATCH"
  done
done
```

The single check that covers all four at once, because it exercises the whole
path — apiserver to webhook over TLS, with `failurePolicy: Fail` behind it:

```bash
kubectl apply --dry-run=server -f config/samples/frame_v1beta1_framejob.yaml
```

A success means the apiserver reached both the mutating and the validating
webhook and got a verdict. Nothing is created.

## The blast radius when the operator is down

Every validating webhook is registered `failurePolicy: Fail` with a 10s
timeout. That is the right default — a silently unvalidated CR is worse than a
rejected one — but it means **an operator that cannot be reached blocks every
create and update of every Hearthrack CRD, cluster-wide**. Existing objects keep
running; the controllers simply stop reconciling. Reads are unaffected.

If you must write a CR while the manager is unrecoverable, delete the webhook
configurations, do the write, and reinstall them:

```bash
kubectl delete validatingwebhookconfiguration frame-validating-webhook-configuration
kubectl delete mutatingwebhookconfiguration frame-mutating-webhook-configuration
# ... write the CR, unvalidated and undefaulted ...
make deploy-production IMG=<registry>/frame-controller:<tag> \
  IMG_PROVISIOND=<registry>/frame-provisiond:<tag>             # or: helm upgrade, which recreates both
```

Reach for this only when the alternative is worse. The defaulting webhook is
what fills in fields the controllers assume are set, so an object written this
way can be one the reconcile loop has never had to handle.

**That escape hatch does not cover conversion, and conversion is worse.** Each
CRD also declares `conversion.strategy: Webhook` pointing at the same
manager's `/convert`, and CRD conversion is configured *on the CRD*, not in a
`ValidatingWebhookConfiguration` you can delete. With the manager
unreachable, every read and write of a Hearthrack kind fails at **both** versions —
including `kubectl get`, which the paragraph above says is unaffected. It is
unaffected only for the single-version CRDs of the pre-freeze install.

There is no safe local escape hatch for that: setting `strategy: None` on a
live CRD makes the apiserver hand back stored `v1beta1` bytes to a `v1alpha1`
client unconverted, which is how fields get silently dropped. Fix the manager
instead; that is what `failurePolicy` and the leader lease's takeover
are for, and it is the argument for `replicaCount: 2` restated in
sharper terms.

## Failover

Leader election is wired (`--leader-elect`) and 2 replicas is a supported
configuration — `replicaCount: 2` in the chart, or
`kubectl scale deploy -n frame-system frame-controller-manager --replicas=2`.

Measured behaviour, force-deleting the leader pod (no graceful lease release,
the worst case):

- **takeover up to about 70 seconds** (60s lease + 10s retry period, worked out
  from `cmd/main.go`, not re-measured since the lease was lengthened). The
  lease is long on purpose: the 15s defaults made the manager miss its renewal
  on a saturated node. The lease is not released on shutdown
  (`LeaderElectionReleaseOnCancel` is off), so a graceful deletion waits for
  expiry too. (Older versions of this page said 16s: that was measured with the
  15s defaults.)
- the new leader starts all controllers and reconciles every existing CR
  immediately — it does not wait for the next resync.
- **admission keeps working throughout.** Both replicas serve the webhook
  regardless of which holds the lease, and the webhook Service has both as
  endpoints, so a second replica improves admission availability even though
  only one replica reconciles.

That last point is the real argument for running two: reconciliation pausing
for up to a minute is unremarkable, but with one replica the same window is one
where *nobody can write a Hearthrack CR at all*.

Helm installs for production should start from
`charts/hearthrack/values-production.yaml` (`replicaCount: 2` and a
PodDisruptionBudget). The kustomize path (`make deploy-production`) stays at one
replica: scale it with `kubectl scale deploy -n frame-system
frame-controller-manager --replicas=2` and add your own PodDisruptionBudget.

## Certificates

cert-manager issues the webhook cert from the `frame-selfsigned-issuer`
Issuer, and the cainjector keeps the CA bundle in both webhook configurations
in sync. Certificates are 90-day, renewed at 60 days — check `renewalTime`
above, not `notAfter`.

If a cert is stuck, force reissue by deleting the Secret; cert-manager
recreates it and the cainjector re-injects:

```bash
kubectl delete secret -n frame-system webhook-server-cert
kubectl rollout restart deploy -n frame-system frame-controller-manager
```

The restart matters: the manager reads the cert from a mounted volume, and
kubelet's Secret refresh is not immediate.

> `frame-metrics-certs` is also issued and auto-renewed, but the manager does
> not mount it — the metrics cert patch is commented out in
> `config/default/kustomization.yaml`, so metrics are served with
> controller-runtime's own self-signed cert. The Certificate is currently dead
> weight rather than a misconfiguration, but it looks load-bearing and is not.

## Migrating the storage version

`.status.storedVersions` on a CRD only grows. The apiserver appends the new
storage version the moment an apply makes it the storage version — whether or
not anything is ever stored at it — and **never removes an entry**: not on its
own, not once the last object at the old version has been rewritten, not ever.
A version cannot be dropped from `spec.versions` while it appears in
`storedVersions`, so the list has to be pruned by hand, and that patch is a
*claim* that nothing is stored at the old version any more. Objects are
rewritten at the storage version on any write, so a no-op annotation patch is
enough; a kind with **zero** objects has nothing to rewrite and the status
patch is its whole migration.

Order matters. Apply the CRDs and roll out the manager that serves `/convert`
**first**: a two-version CRD with `strategy: Webhook` and nothing answering
`/convert` fails every read and write of that kind.

> **Experimental.** This migration has been rehearsed on a throwaway Kind cluster
> only, never on a long-lived one. Back up first, and run the dry run before
> `--apply`. See [known-limitations.md](known-limitations.md).

```bash
./hack/migrate-storage-version.sh            # dry run, changes nothing
./hack/migrate-storage-version.sh --apply
```

**Run it as a cluster administrator.** It needs `patch` on every Hearthrack
resource *and* `patch` on `customresourcedefinitions/status` — none of the
`*-admin-role` tiers grant the latter, and none should: that one verb changes
which version is stored for *any* CRD in the cluster, for any operator. There
is deliberately no narrow, bindable role for this; see "Running the
storage-version migration" in [deployment.md](deployment.md).

The script fails loudly rather than half-finishing: it refuses to touch a CRD
whose storage version is not the one it is migrating to, it aborts rather than
treat a failed listing as "no objects", and it exits non-zero if a CRD does not
end at a single stored version — in which case that CRD's old version must not
be removed.

**Check the Argo Workflows before running it against a cluster with completed
FrameJobs on it.** Rewriting a FrameJob re-triggers its controller, which is
wanted — the legacy stored `status.phase` does not survive conversion, and only
a reconcile puts a real `Ready` condition in its place — but if a job's Workflow
has been garbage-collected the controller's `IsNotFound` branch creates a new
one and silently re-runs a completed job.

```bash
kubectl get framejobs -A \
  -o custom-columns=NS:.metadata.namespace,NAME:.metadata.name,WF:.status.argoWorkflowName
kubectl get workflows.argoproj.io -A
```

Afterwards, confirm the objects still read correctly through both versions and
that the projected phases came back:

```bash
kubectl get framejobs -A -o wide     # PHASE from the Ready condition's reason
kubectl get framenodes -A -o wide
```

A blank `PHASE` means the `Ready` condition carries a reason outside the
projection's vocabulary — compare what the controller wrote against the
`…PhaseFromConditions` helper for that kind.

## Backup and restore

The operator is stateless. Everything worth restoring is CRs in etcd, which
Velero handles as ordinary API objects — no volume snapshots, no plugins.

Schedule it with `deploy/resilience/velero-hearthrack.yaml` (hourly, every
Hearthrack kind). The `frame-system` Secrets and ConfigMaps hold credentials:
back them up only to an encrypted location, with the opt-in
`velero-hearthrack-secrets.yaml.example`. A test
fails if a CRD under `config/crd/bases` is missing from that list, so a new
kind cannot ship unbacked. An ad-hoc restore of a backup looks like:

```bash
kubectl apply -f - <<'YAML'
apiVersion: velero.io/v1
kind: Restore
metadata: {name: frame-crs-restore, namespace: velero}
spec:
  scheduleName: hearthrack-resources   # restores from its latest backup
  # Without this, status is NOT restored: FrameUser passkeys and password
  # hashes live in status, and every account would come back without a credential.
  restoreStatus:
    includedResources: ["*"]
YAML
```

Restored objects come back spec-identical and the controllers re-reconcile
them into a `Ready` condition without intervention.

**Check `status.progress.itemsBackedUp`, every time.** A Velero backup whose
selector matches nothing completes green with zero items — backups that
were silently empty for months have already been seen in practice.

```bash
kubectl get backup -n velero -l velero.io/schedule-name=hearthrack-resources \
  -o jsonpath='{.status.phase} {.status.progress.itemsBackedUp}/{.status.progress.totalItems}{"\n"}'
```

Two things this does **not** cover. CRDs themselves are not in the list above,
because a restore is into a cluster where Hearthrack is installed and the chart owns
the schema — restoring a stale CRD over a newer one would be a downgrade, not a
recovery. And `status` is restored as recorded (only with `restoreStatus`, as
above), so an object mid-operation comes back describing a world that has moved on; the controllers correct it on
the next reconcile, but a `FrameInstall` restored mid-install deserves a look
before you trust its status.

## Logs and metrics

```bash
kubectl logs -n frame-system deploy/frame-controller-manager -f
kubectl logs -n frame-system deploy/frame-controller-manager --previous   # after a crash
```

Metrics are served on `:8443` over TLS and require a bearer token with
`get` on `/metrics` — the `frame-metrics-reader` ClusterRole exists for this.
Health and readiness are plain HTTP on `:8081` (`/healthz`, `/readyz`).

Log lines carry `controller`, `controllerKind`, the object's
namespace/name, and a `reconcileID` that ties every line of one reconcile
together — grep that, not the object name, when two reconciles interleave.

## A node no longer advertises its GPU (`FrameNodeGPUNotAdvertised`)

The node stays `Ready`, GPU pods stay `Pending` with `Insufficient nvidia.com/gpu`. Read, in order:
`kubectl get pods -n gpu-operator -o wide`, then, if the driver pod is `Ready` and the other pods of
the node wait in `Init`, whether it left its ready signal:

```
kubectl exec -n gpu-operator <driver pod> -c nvidia-driver-ctr -- ls -a /run/nvidia/validations
```

Seen once after a power cut: `.driver-ctr-ready` was missing under a `Ready` driver pod, and running
the startup probe by hand recreated it (a write on the node, so decide it first):
`kubectl exec -n gpu-operator <driver pod> -c nvidia-driver-ctr -- sh /usr/local/bin/startup-probe.sh`.
Why the file went missing is not known.

If instead the driver pod is in `ImagePullBackOff`, the running kernel has no precompiled image
(`driver:580-<kernel>-ubuntu24.04`): boot the previous kernel. To keep it from happening, hold the
kernel on GPU nodes and upgrade it on purpose, after checking the tag:
`apt-mark hold linux-generic linux-image-generic linux-headers-generic`.

## Alerts that stay open in the registry

Alertmanager's webhook tells the manager each resolution once. One it withholds (the alert was
silenced or inhibited at that moment) or loses in a restart never comes again. Every 5 minutes the
leader therefore asks Alertmanager which alerts it holds and closes the FrameAlerts it does not.
Point-in-time events (Falco) close the same way, once Alertmanager's `resolve_timeout` has passed.
Subscribers get the resolution like any other.

An alert is closed only when all of this holds:

- two passes in a row, every Alertmanager replica answered a complete list, silenced and inhibited
  alerts included, without this one;
- each has been up for 15 minutes: a fresh one holds nothing until its sources send again;
- the manager has not received the alert for 15 minutes, nor while it was asking;
- the alert came from Alertmanager. Those Hearthrack raises itself (disks) are closed by their own reads.

A resolved FrameAlert that Alertmanager holds as active is opened again: after a gap in Prometheus,
Alertmanager says nothing about an alert that comes back before `repeat_interval`.

**When Alertmanager, or one of its replicas, cannot be reached, nothing is closed or reopened.** The
manager logs `Left the FrameAlerts unchecked` with the reason, and counts
`frame_alert_stale_checks_total{result="skipped"}`. `frame_alerts_stale_resolved_total` counts the
alerts closed; one that keeps rising means resolutions keep getting lost.
`frame_alerts_reopened_total` counts those opened again.

`--alertmanager-url` (chart: `alerting.alertmanagerURL`) defaults to
`http://alertmanager-operated.monitoring.svc:9093`, the headless Service the Prometheus Operator
creates. Set it for another address, or empty to turn the check off. It must be the Alertmanager that
calls the webhook: another one would not hold these alerts. With several replicas it must be a
headless Service; behind a single address the manager sees replicas it did not ask and changes
nothing. A NetworkPolicy on Alertmanager must let the manager in on port 9093.

## Updating a GPU node (kernel, driver, operator)

The kernel is held on GPU nodes, so nothing moves by itself. To move it, one node at a time:

1. `deploy/scripts/gpu-kernel-check.sh` lists the newest kernels that have a driver image. Choose one,
   `<k>` (for example `6.8.0-155-generic`). A kernel missing from the list must wait.
2. On the node: `apt-get update && apt-get install linux-image-<k> linux-headers-<k> linux-modules-extra-<k>`.
   The held meta packages stay held.
3. Check what will boot: `deploy/scripts/gpu-kernel-check.sh $(ls -v /boot/vmlinuz-* | tail -1 | sed 's|.*/vmlinuz-||')`.
4. Drain GPU work, reboot, then check that the node advertises `nvidia.com/gpu` again.
   If it does not, boot the previous kernel from the GRUB menu.

The first boot on a new kernel pulls its driver image, so it needs the registry; later boots do not.

What to change for the rest:

| To update | Change | Watch out |
| --- | --- | --- |
| Driver point release (same branch) | nothing in the repo | the node keeps the image it has: `crictl rmi` it in a maintenance window to pull the current one |
| Driver branch | `version` in `deploy/kubernetes/base/nvidiadriver-580.yaml`, `BRANCH` for the check script | 580 is the last branch for Pascal (Tesla P4) |
| Ubuntu release | `nodeSelector` in the same file, `OS` for the check script | an image must exist for that release |
| GPU operator | `--version` in `deploy/scripts/hpc-bootstrap.sh`, then run it | it does not upgrade the operator's CRDs: apply them first, from NVIDIA's upgrade notes |

## Node tuning

Install and first use are in [deployment.md](deployment.md); the field
reference is in [crd-reference.md](crd-reference.md). This section is what to
do when it misbehaves.

```bash
# The one view worth having: name, phase, realization, per node.
kubectl get nodetuning <name> \
  -o jsonpath='{range .status.nodes[*]}{.name}{"\t"}{.phase}{"\t"}{.realization}{"\t"}{.message}{"\n"}{end}'

# The agent, one pod per node.
kubectl -n kube-system get ds frame-node-tuning-agent
kubectl -n kube-system logs ds/frame-node-tuning-agent --tail=50
```

| Symptom | Cause |
|---|---|
| Every node stuck `Drifted`, status never moves | No agent. It is not in the Helm chart — run `deploy/scripts/node-tuning-install.sh --apply` |
| One node `Failed`, message names `tuned-adm` | `tuned` is not installed on that node. It cannot ship in the agent image; the install script does it |
| Node stuck `RebootPending` forever | Working as designed. It waits for `frame.plume-labs.io/tuning-approved=<generation>` on the node, and the value must equal the **current** generation — approving generation 4 does nothing for generation 5 |
| Rollout stopped, one node cordoned | A failure halts the whole campaign on purpose. Read that node's `message`, fix, then uncordon by hand |
| A node is refused with a message about two NodeTunings | Two objects' selectors both match it. The agent will not pick a winner — narrow one selector |
| `phase: InSync` but `realization: Effective` | The live knobs took; the restart-gated ones have not. Approve the restart, or accept that only newly-created containers get the setting |

**Do not diagnose a restart by watching the node go `NotReady`.** `k3s-agent`
comes back in seconds while a node only reports `NotReady` after roughly forty
seconds of missed lease, so a healthy restart usually never flaps the node at
all. The evidence is the unit's `ActiveEnterTimestamp` moving, which is what
the controller waits on.

**Expect your own reads to fail mid-rollout.** Restarting k3s on the server
node takes the apiserver down for seconds. That is not the rollout failing.

### Rolling back

There is no undo verb. Edit or delete the `NodeTuning`; the agent converges the
live knobs on its next 30 s tick. Anything restart-gated needs another approved
restart to actually revert — a drop-in removed from disk is no more in effect
than a drop-in added to it.

## FrameMachine (hardware over Redfish)

Lot 1, 2026-09-10. **Nothing below has been exercised against a live BMC** —
see [deployment.md](deployment.md), "The check that has never once been run
end to end", for what would prove it. What follows is measured against the
controller's and the console's own logic (`internal/controller/frame/framemachine_controller.go`,
`internal/redfish/client.go`, `src/lib/machines.ts`) and against 26 HTTP
responses captured from a real HP ProLiant ML350 Gen9 (iLO 4 v2.77) in
`internal/redfish/testdata/ilo4-real/`.

### `Reachable=False`, by reason

`status.conditions[].reason` where `type: Reachable`:

| Reason | Meaning | What to do |
|---|---|---|
| `TLSError` | Certificate verification failed. **Expected on a fresh iLO4** — it ships a self-signed certificate, and `spec.bmc.tls` has no permissive default. | Set `tls.insecureSkipVerify: true` if you accept that exposure, or point `tls.caBundleRef` at a ConfigMap holding the CA that signed the BMC's certificate. |
| `AuthFailed` | The BMC answered `401`/`403` to a *read*. | Check `credentialsRef`'s Secret holds the right `username`/`password` for this BMC. |
| `Timeout` | The BMC did not answer inside the client's 20-second budget, or the request otherwise timed out. | Check layer-3 reachability from wherever the controller runs — see [deployment.md](deployment.md), "Registering a machine's BMC", for the two prerequisites. |
| `ConnectionRefused` | The address is routed and something answered, but it refused the TCP connection on the Redfish port: the BMC's web service is down, its management port is disabled, or the BMC is mid-reset — or a firewall on the path rejects rather than drops (Linux reports both as `ECONNREFUSED`). Distinct from `Timeout` (nothing answered in time) and from `ProbeFailed` (it answered, Hearthrack could not read it). "No route to host" and a reset connection still land in `ProbeFailed`. | Check the BMC itself first: open its web console on the same address and port, or reset the BMC from the host (`ipmitool mc reset cold`). A reset BMC refuses connections for a minute or two before answering again. |
| `Unsupported` | The address answered, but what's there does not look like a Redfish service: `/redfish/v1/` returned `404`, or it decoded with no `Systems` collection at all (`Probe` in `internal/redfish/client.go`). | Confirm `spec.bmc.address` is actually the BMC's management port, not the host OS or something else that happens to answer HTTPS on that IP; retrying will not help — this is a diagnosis, not a transient gap. |
| `CredentialsUnavailable` | The controller could not even build a client: `credentialsRef` names a Secret that does not exist, or is missing a key. | Check the Secret exists in the `FrameMachine`'s own namespace and holds both `username` and `password`. |
| `ProbeFailed` | Anything else — a malformed response, an unexpected HTTP status, a decode failure. | Read `status.conditions[].message`, then `kubectl logs -n frame-system deploy/frame-controller-manager` for the underlying error. |
| `Probed` | Success. Not a failure — this is what `Reachable=True` carries. | — |

(`probeFailureReason` in `internal/controller/frame/framemachine_controller.go`.)

**A power action can fail while `Reachable` stays `True`.** The failure of a
`spec.powerRequest` — including the `403 Base.0.10.InsufficientPrivilege` an
account holding only `LoginPriv` gets on `ComputerSystem.Reset` — lands in
`status.lastPowerActionError` and a `PowerActionFailed` Warning Event, never
in the `Reachable` condition: `Reachable` answers "does the BMC answer at
all", and a power action can fail for an unrelated reason (usually a
privilege gap — see [deployment.md](deployment.md)'s "Registering a
machine's BMC" for why the account needs `VirtualPowerAndResetPriv`, not
just `LoginPriv`, to act rather than just read) while it does.

**"Graceful shutdown" in the console is not a Redfish `ResetType` on this
hardware.** The captured iLO4's `Actions.#ComputerSystem.Reset` lists `On`,
`ForceOff`, `ForceRestart`, `Nmi` and `PushPowerButton` — no
`GracefulShutdown`. The CRD keeps that name because it is what a person
means; `resolveResetType` (`internal/redfish/client.go`) substitutes
`PushPowerButton` — the ACPI power-button signal an installed operating
system chooses whether to honour — when `GracefulShutdown` itself is not
listed, and returns `ErrUnsupported` if neither is. **That particular
`ErrUnsupported` never reaches the `Reachable` condition** — it comes out of
`Reset()`, not `Probe()`, so it lands in `status.lastPowerActionError` like
any other power-action failure (see above); the `Reachable=Unsupported` row
in the table above is a different failure entirely, diagnosed at probe time
against the service root, not against a reset request. `ForceOff` is never
substituted automatically: it is a hard cut, not a graceful one. A machine
with a hung kernel, or no operating system at all, will not act on
`PushPowerButton`, and the console has no way to tell that apart from a slow
but working shutdown — the only currently-verified signal is
`status.powerState` eventually reporting `Off`.

### Why a machine can show no sensors and be perfectly healthy

A real iLO4 replays its last cached Thermal/Power reading as a live one: the
captured ML350 Gen9 reported CPU1 at 40°C, `Status.State: Enabled`, 46
sensors online — powered off, mid-POST, and finished alike, twenty minutes
after being unplugged in a 20°C room
(`internal/redfish/testdata/ilo4-real/PROVENANCE.md`). Nothing in the
reading, its reported health, or the sensor count tells a measurement from a
memory. So the controller only ever stores a reading it can vouch for
(`applySnapshot` in `internal/controller/frame/framemachine_controller.go`),
clearing `status.sensors` to nil in every other case — the console's
`sensorAvailability` (`src/lib/machines.ts`) distinguishes six states, and a
missing sensor block is the *normal* rendering for five of them:

| State | Meaning |
|---|---|
| `never-read` | No probe, ever, has found this machine in a state where its sensors meant anything. |
| `powered-off` | `status.powerState !== 'On'`. |
| `in-post` | Powered on, but `status.postState` is `PowerOff` or `InPost` — the two POST states this hardware is known to still serve stale readings under. |
| `unreachable` | The BMC isn't answering now, and no earlier trustworthy reading survives to show instead. |
| `last-known` | The BMC isn't answering now, but a trustworthy reading from an earlier probe survives. |
| `available` | Powered on, past the two known-stale POST states, and the BMC just answered. |

A stale reading is shown **deliberately, not hidden**: `last-known` still
renders the retained sensors, with their age (`sensorsValidAt`) displayed
beside them (`src/components/hardware/SensorsTab.tsx`) — a temperature with
no age attached is a claim about the present, and this is exactly the panel
someone reads during an incident. The rest of the machine's panel greys on a
separate clock: `MachineDetail` fades its body once `status.lastProbeAt` —
the machine's own liveness, not the sensors' — is more than 150 seconds old,
two polling intervals plus a half (`src/lib/machines.ts`'s `STALE_AFTER_MS`).
`sensorsValidAt` and `lastProbeAt` diverge on purpose: a probe against a
powered-off machine still advances `lastProbeAt`, but does not touch
`sensorsValidAt`, because it did not take a trustworthy sensor reading.

**What is still unproven.** The captured ML350 has no operating system
installed, so POST never advances past `InPostDiscoveryComplete` — no
`PostState` a *booted* machine reports has ever been observed. The
controller treats an unrecognised `PostState` on a powered-on machine as
trustworthy for exactly this reason: refusing every unknown value would make
sensors permanently unavailable on the first machine that actually boots.
Whether that assumption holds is unproven until one does.

## Workload placement on the test cluster

Two incidents, one rule: **nothing heavy runs on the control plane, and
everything states what it needs.**

TEI (the embedding server) shipped with no placement constraint, landed on the
control-plane node, and ran at ~99% CPU: 24–32 s of inference plus 34–67 s of
queueing per batch. The same batch elsewhere takes 1.7 s with 0.6 ms of queue —
35×, the difference between a ~20 h document indexing run and a ~1 h one.

The fix (`deploy/samples/test-cluster/tei.yaml`) is **anti-affinity on the
control-plane role, not a `nodeSelector` naming a node**: a pinned node does not
survive being replaced, and the scheduler picks the freest worker better than a
human does. Its CPU request went to `2500m` — a request is what the scheduler
reserves, so it is also what stops the pod landing on a node with nothing left
to give. Moved by hand onto the database node earlier, it helped kill the
Postgres process mid-indexing (286 documents failing `ECONNREFUSED`).

Both halves matter. Anti-affinity alone keeps it off the control plane and
still lets it crush whatever worker it lands on.

## Containing the control-plane UI (RBAC + NetworkPolicy)

Prepared 2026-08-10, **not applied**. Two changes that shrink what the
`cluster-control` namespace can do and who can reach it, written in response
to findings C1 and C2 of
`docs/superpowers/reviews/2026-08-09-security-review.md`. The threat those
findings described has changed since: at the time, the UI had no
authentication in front of it at all, and its `kubectl proxy` sidecar
carried a cluster-wide ServiceAccount directly, so anyone who could reach it
was that SA. Per-user identity (2026-09-08, per-user identity and tasks lot
— see [deployment.md](deployment.md)'s RBAC section) closed that specific
hole: `frame-uiproxy` now validates authd's token before doing anything at
all, and the pod ServiceAccount itself carries only `impersonate` plus its
own direct write access to `frametasks` — not the write actions on Hearthrack's
other resources directly. (The `frametasks` grant is deliberate, not a
leftover: it is what lets a viewer's refused write still leave the trace of
its own 403, since a viewer's own impersonated identity cannot create a
`FrameTask`.)

That does not make this section obsolete; it changes what it is for.
Per-user auth and containment answer different questions. Impersonation
narrows **who the caller is** — a real person, evaluated under their own
RBAC tier, once they've presented a valid token. Containment narrows
**what the pod can reach**, regardless of who it is currently acting as. A
compromised `frame-uiproxy` — a container escape, a bug in the proxy
itself, anything that does not require stealing someone's token — still
holds the ServiceAccount's `impersonate` grant on `users` (unbounded) and
the three `frame:` groups; per-user auth does not touch that risk at all,
because from the apiserver's point of view a compromised proxy impersonating
correctly *is* a legitimate request. The NetworkPolicy half of this section
is what stops that compromise being reachable from somewhere unexpected in
the first place (`jupyterhub`, `acme-sandbox`, or the LAN via the
`cluster-control-ui-lan` NodePort, 30379); the RBAC half is what narrows the
pod's own reach into `pods/proxy` specifically, namespace by namespace
(`deploy/kubernetes/containment/rbac-integration-proxy.yaml` — every rule in
that file names `pods/proxy` and nothing else). The SA's former cluster-wide
*read* grants were never this procedure's to narrow: they were removed
outright by `deploy/kubernetes/base/rbac.yaml` as part of the per-user
identity rollout (see [deployment.md](deployment.md)'s "Rollout order"),
independently of whether this optional containment section is ever applied
at all.

Full rationale, and the list of every grant removed with the call site that
justified keeping the rest: `.superpowers/ui-containment-report.md`.

**What this does and does not do, now.** It does not add per-user
authentication — that already shipped, separately (see above). What it
still does: it removes the path from a compromised `frame-uiproxy` to node
root, and it stops a compromised pod elsewhere in the cluster from reaching
the UI, or the apiserver through it, at all. Both jobs stay necessary even
with impersonation live, for the reason above — containment is a second,
independent layer, not a stand-in for the first one.

### Pre-flight — three things to confirm, all read-only

The NetworkPolicy ships with example addresses (RFC 5737 node IPs, k3s default
podCIDRs — see its header); patch in the ones measured on your cluster first.
If any of them is wrong or has moved, applying it takes the UI offline. None of these commands
changes anything.

```bash
export KUBECONFIG=/path/to/your/kubeconfig

# 1. podCIDRs. The policy allows, per node, the flannel.1 address (the network
#    address of the podCIDR) and the cni0 address (the next one). Expected:
#    cp 10.42.0.0/24, w2 10.42.1.0/24, w1 10.42.2.0/24 -> six /32s in the file.
kubectl get nodes -o custom-columns=NAME:.metadata.name,POD_CIDR:.spec.podCIDR,IP:.status.addresses[0].address

# 2. The addresses the UI pods actually see. This is the measurement the policy
#    is built on -- browse to http://192.0.2.201:30379/ first, then:
kubectl -n cluster-control logs -l component=ui -c ui --tail=200 --prefix \
  | grep -oE '^\[[^]]+\] [0-9.]+' | sort | uniq -c
#    Every source must appear in cluster-control-allow-ui-ingress. Note that
#    /health sets `access_log off`, so kubelet probes are NOT in this output --
#    they arrive from the local node's cni0 (10.42.<n>.1), which is allowed.

# 3. NetworkPolicy is actually enforced. k3s embeds kube-router's netpol
#    controller (it is not a DaemonSet, so `kubectl get ds` will not show it);
#    it is off if the server was started with --disable-network-policy.
kubectl get netpol -A     # argocd/jupyterhub/acme-sandbox policies exist and are relied on
```

> **Not verified.** The rehearsal ran on Kind + Calico, not k3s + kube-router.
> The address measurement in step 2 is from the live cluster and is solid, but
> whether kube-router treats same-node host-to-pod traffic the way Calico does
> was not tested. Step 2 of the verification below catches it either way.

### Apply order

Do the RBAC first. It is the reversible half, it needs no address to be right,
and if the NetworkPolicy has to be rolled back the RBAC narrowing should stay.

**This now assumes the per-user identity rollout has already landed, or is
landing at the same time — not that it's still pending.** `deploy/kubernetes/base/rbac.yaml`
as committed no longer binds `cluster-control-viewer`/`cluster-control-operator`
to the SA at all; the SA's only direct grant left in that file is
`impersonate` (`cluster-control-impersonator`). Applying step 1/3 below on a
cluster that has not also picked up `frame-uiproxy` (`deployment.yaml`) and
the tier bindings (`rbac-tier-bindings.yaml`) removes the SA's ability to
act directly and gives it nothing to replace it with — the UI goes dark,
not narrowed. Do this as part of, not ahead of,
[deployment.md](deployment.md)'s "Rollout order."

```bash
cd /path/to/frame
export KUBECONFIG=/path/to/your/kubeconfig

# Keep a rollback copy of live state first.
kubectl get clusterrole cluster-control-viewer   -o yaml > /tmp/rb-viewer.yaml
kubectl get clusterrole cluster-control-operator -o yaml > /tmp/rb-operator.yaml

# 1/3 -- narrowed ClusterRoles.
#    `apply -f`, never `apply -k deploy/kubernetes/base/`: the base's
#    deployment.yaml image and service.yaml type are overlay-only placeholders,
#    and a bare base apply resets the running UI image and turns the LAN
#    NodePort back into a ClusterIP.
kubectl apply -f deploy/kubernetes/base/rbac.yaml

# 2/3 -- namespaced pod-proxy Roles (six namespaces) ONLY. Rendering the whole
#    containment target here would apply the NetworkPolicies too; keep them
#    separate so the risky half lands on its own.
./bin/kustomize build deploy/kubernetes/containment/ \
  | kubectl apply -f - --prune=false --selector app.kubernetes.io/part-of=cluster-control-containment \
    --dry-run=client -o name        # inspect first
kubectl apply -f deploy/kubernetes/containment/rbac-integration-proxy.yaml

# --- stop here and use the UI. Every screen except the Restart button on the
# --- Applications screen must still work. Then continue.

# 3/3 -- NetworkPolicies. This is the step that can black out the UI.
kubectl apply -f deploy/kubernetes/containment/networkpolicy-cluster-control.yaml
```

### What to watch, in the 60 seconds after step 3/3

```bash
# Probe failures are the loud failure mode: if the ingress ipBlock is wrong the
# kubelet cannot reach /health, every replica goes NotReady, and the Deployment
# rolls itself into an outage. Watch for READY dropping below 2/2.
kubectl -n cluster-control get pods -w

# The quiet failure mode: pods stay Ready but the sidecar cannot reach the
# apiserver, so the UI loads and every panel is empty.
kubectl -n cluster-control logs -l component=ui -c uiproxy --tail=20
curl -sS -o /dev/null -w '%{http_code}\n' http://192.0.2.201:30379/
curl -sS -o /dev/null -w '%{http_code}\n' http://192.0.2.201:30379/api/v1/nodes
```

A hang on the first curl means ingress is blocked —
`cluster-control-allow-ui-ingress` does not match.

**The second curl no longer tells you about apiserver egress**, and reading it
as if it does is how you diagnose the wrong thing. Since the per-user identity
lot it carries no bearer token, so the uiproxy answers 401 *before* it forwards
anything: `401` means "nginx and the sidecar are both alive", nothing more, and
a working and a blocked egress look identical. What discriminates is the
sidecar's own log, which is the line above — `x509`, `dial tcp ... i/o timeout`
or `context deadline exceeded` against the apiserver is the egress failure; a
`401` in the access path with nothing in the log is just an unauthenticated
probe doing its job. A `000`/hang here still means the *ingress* path died. Distinguish a policy drop from a dead endpoint by the shape of
the failure: a drop **hangs until timeout**, a missing endpoint returns
**connection refused** immediately. Reading a refusal as a drop (or the reverse)
is how a previous task drew a right conclusion from a wrong measurement.

### Rollback

Each half is independent, and the NetworkPolicy half is the one likely to need
it. Deleting a NetworkPolicy takes effect immediately; no pod restart is needed.

```bash
# NetworkPolicy only -- restores unrestricted pod networking, keeps the RBAC cuts.
kubectl delete -f deploy/kubernetes/containment/networkpolicy-cluster-control.yaml

# ...or, if the file is not to hand and the UI is dark:
kubectl -n cluster-control delete netpol -l app.kubernetes.io/part-of=cluster-control-containment

# RBAC -- restore the ClusterRoles captured in pre-flight, then drop the
# namespaced Roles (harmless if left, but they are dead weight once the
# cluster-wide pods/proxy grant is back).
kubectl apply -f /tmp/rb-viewer.yaml -f /tmp/rb-operator.yaml
kubectl delete -f deploy/kubernetes/containment/rbac-integration-proxy.yaml

# Full revert straight from git, if the working tree has moved on:
git show 82163d1:deploy/kubernetes/base/rbac.yaml | kubectl apply -f -
```

There is nothing to restart and no state to reconcile: RBAC is evaluated per
request and NetworkPolicy per packet, so both halves revert the moment the API
objects change.

### Known cost, and the two ways this can surprise you later

1. **The Restart button on the Applications screen now returns 403.** Cutting
   cluster-wide `patch` on Deployments/StatefulSets is what removes the path to
   node root, and RBAC cannot allow "patch the restartedAt annotation" without
   also allowing "patch in a privileged pod template". `kubectl rollout restart`
   still works. To trade it back deliberately, see the commented block in
   `deploy/kubernetes/base/rbac.yaml`; to earn it back safely, enforce
   PodSecurity `baseline` on every namespace first.
2. **Repointing an integration on the Settings screen can 403.** The pod-proxy
   grant is now per namespace (`monitoring`, `inference`, `gpu-operator`,
   `falco`, `tetragon`, `alluxio`). Moving, say, Alertmanager to another
   namespace in the `cluster-control-config` ConfigMap needs a matching Role and
   RoleBinding.
3. **Adding a node invalidates the ingress ipBlock** for that node — the UI goes
   dark from it and only from it. Re-run pre-flight step 1 and add the new
   node's two /32s. Likewise, flipping `cluster-control-ui-lan` to
   `externalTrafficPolicy: Local` stops the masquerade, so the real LAN client
   address arrives and no rule matches.

### Applying the containment: what actually happened

Applied to a live three-node k3s cluster. Two facts the rehearsal could not
establish, both learned here:

**NetworkPolicy is enforced on k3s.** The report could not confirm it,
because k3s embeds kube-router in its own process and nothing about it is
readable through the API. Deleting `cluster-control-allow-ui-ingress` blackholed
the UI on all three nodes within seconds, and re-applying it restored them. That
is the proof, and it is worth keeping: it means every policy here has teeth.

**kube-router's convergence lag will make you misdiagnose the ipBlock.** After
each apply, probes failed on a different node each round — first one, then
two, then none — before settling green on all three about a minute
later. The six `/32`s (flannel.1 and cni0 per node) are correct as written. A
supplementary `10.42.0.0/16` rule was added on the strength of the first failure
and removed once three consecutive clean rounds showed it unnecessary; leaving it
would have let any pod in the cluster reach the UI, which is exactly what the
`/32`s exist to prevent.

**Probe on a loop, not once, and wait a full minute before believing a failure.**

```bash
for r in 1 2 3; do
  for ip in 192.0.2.201 192.0.2.202 192.0.2.203; do
    printf "%s=%s " "${ip##*.}" "$(curl -s -o /dev/null -w '%{http_code}' http://$ip:30379/ --max-time 8)"
  done; echo; sleep 12
done
```

Also note that `kubectl auth can-i get pods/proxy` parses `proxy` as a **pod
name** and answers `yes` for anyone who can get pods. Every check of a
subresource needs `--subresource=`; without it the RBAC half of this containment
appears not to have worked when it has.
