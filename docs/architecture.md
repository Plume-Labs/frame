# Architecture

Hearthrack is three cooperating layers in one repo.

---

## Overview

```
┌──────────────────────────────────────────────────────────┐
│                   Hearthrack Control Plane                    │
│                                                          │
│   React UI (src/)          TypeScript SDK (hearthrack-sdk.ts) │
│        │                          │                      │
│        └──────────┬───────────────┘                      │
│                   │  fetch /apis/hearthrack.com/…   │
│                   ▼                                      │
│         kubectl proxy (dev)  /  ServiceAccount (prod)    │
└──────────────────────┬───────────────────────────────────┘
                       │
┌──────────────────────▼───────────────────────────────────┐
│                  Kubernetes API Server                   │
│                                                          │
│  hearthrack.com/v1beta1 CRDs (6)                   │
│  ┌──────────────┐ ┌───────────────┐ ┌─────────────────┐ │
│  │  HearthJob    │ │  HearthNode    │ │SchedulingPolicy │ │
│  └──────────────┘ └───────────────┘ └─────────────────┘ │
│  ┌──────────────┐                                       │
│  │HearthrackResource │                                       │
│  │    Quota     │                                       │
│  └──────────────┘                                       │
│  ┌──────────────┐ ┌───────────────┐                     │
│  │  HearthUser   │ │  NodeTuning   │ ← cluster-scoped    │
│  └──────────────┘ └───────────────┘   v1beta1 only      │
│                                                          │
│  services.hearthrack.com/v1beta1 CRDs (1)                │
│  ┌──────────────┐                                       │
│  │ HearthService │                                       │
│  └──────────────┘                                       │
└──────────────────────┬───────────────────────────────────┘
                       │  controller-runtime watches
┌──────────────────────▼───────────────────────────────────┐
│            Hearthrack Operator (internal/)                    │
│                                                          │
│  HearthJob controller  → Argo Workflow                    │
│  HearthNode controller → core v1.Node watch               │
│  SchedulingPolicy     → PriorityClass + Volcano/YuniKorn │
│  HearthResourceQuota   → namespace ResourceQuota          │
│  HearthService         → per-type provider (llama.cpp …) │
│  NodeTuning           → node agent + gated restart       │
│                                                          │
│  Webhooks: validation on 6 kinds, defaulting on 2        │
│  (NodeTuning has none)                                   │
└──────────────────────┬───────────────────────────────────┘
                       │
┌──────────────────────▼───────────────────────────────────┐
│        Node agent DaemonSet (cmd/agent) — every node     │
│  observes measured state · applies node-local settings   │
│  restarts only k3s|k3s-agent|kubelet|containerd          │
└──────────────────────┬───────────────────────────────────┘
                       │
┌──────────────────────▼───────────────────────────────────┐
│           Cluster Primitives (deploy/)                   │
│                                                          │
│  Argo Workflows · PriorityClasses · ResourceQuotas       │
│  Ceph (Rook, RGW) · Cilium · SR-IOV · RDMA               │
│  Prometheus · Grafana · Jaeger · DCGM · OpenLineage      │
└──────────────────────────────────────────────────────────┘
```

---

## Layer 1 — Control plane (`src/`)

**What it is:** the operator-facing surface. Humans and CI pipelines use it to submit jobs, manage scheduling policies, set quotas, and inspect cluster state.

**How it works:**

- The React 19 UI (`src/components/`) and the TypeScript SDK (`src/lib/hearthrack-sdk.ts`) both call the Kubernetes API directly at `/apis/hearthrack.com/v1beta1/…`.
- **Dev:** `kubectl proxy --port=8001` exposes the K8s API locally; Vite proxies `/apis/*` to it (see `vite.config.ts`).
- **Prod:** `window.__HEARTHRACK_TOKEN__` is set to a ServiceAccount Bearer token before the app mounts. The SDK picks it up via `Authorization: Bearer <token>`.
- There is **no intermediate API server**. The UI is fully K8s-native.

**Key files:**

| Path | Role |
|---|---|
| `src/lib/hearthrack-sdk.ts` | `HearthrackClient` — CRUD over six of the nine kinds. HearthUser is authd's and has no SDK surface; HearthService and NodeTuning have none yet. |
| `src/components/` | React control surfaces (Jobs, Scheduler, Nodes, …) |
| `src/hooks/` | Real-time update hooks |
| `vite.config.ts` | Dev proxy: `/apis` → `localhost:8001` |

---

## Layer 2 — Operator (`api/`, `internal/`, `cmd/`)

**What it is:** a Kubebuilder v4 operator, multi-group: `hearthrack.com/v1beta1` and `services.hearthrack.com/v1beta1` (`HearthService`, `InferenceModel`) — 21 CRDs in all, listed in `config/crd/bases/`. The six oldest (HearthJob, HearthNode, HearthResourceQuota, HearthUser, SchedulingPolicy, HearthService) also serve a deprecated `v1alpha1` through a conversion webhook; the newer kinds have no `v1alpha1` to convert from. Most kinds are reconciled into real cluster effects; HearthUser is a record `authd` reads and HearthTask is a proxy-written audit trail, so neither has a controller.

**Entry points:** `cmd/main.go` — the controller-runtime manager: registers all controllers and webhooks, wires Prometheus metrics. Nine more Go binaries ship alongside it: `cmd/authd` (per-user auth, reads `HearthUser`), `cmd/agent` (the node-tuning agent, a DaemonSet), `cmd/uiproxy` (the in-pod proxy that carries the user's identity), `cmd/provisiond` (machine provisioning), `cmd/updater` (applies a `HearthUpdate` to a signed `HearthRelease`, reverts on a failed health gate), `cmd/release-sync` (copies signed releases from the registry into `HearthRelease` objects and is the only writer of `status.verified`; it ships in the updater's image, run as its own Deployment under its own ServiceAccount), `cmd/node-updates` (a read-only DaemonSet that publishes each node's pending package updates as metrics; not privileged, kept apart from the agent), `cmd/installer` (the guided installer in the live system booted from the ISO; no image) and `cmd/bootstrap` (installs node zero from a laptop; no image). Eight Dockerfiles: `Dockerfile.controller`, `Dockerfile.authd`, `Dockerfile.agent`, `Dockerfile.uiproxy`, `Dockerfile.provisiond`, `Dockerfile.updater`, `Dockerfile.node-updates`, and the unsuffixed `Dockerfile` for the React UI.

**Controllers:**

| Controller | Real effect |
|---|---|
| `HearthJob` | Creates/updates/deletes an Argo `Workflow`; syncs `spec.suspend` → `Workflow.spec.suspend`; secondary-watches Argo Workflows for event-driven `Ready`-condition updates |
| `HearthNode` | Projects role, rack, zone, service class and RDMA onto the named `v1.Node` as labels; secondary-watches core `v1.Node` (`nodeToHearthNode`) to reflect readiness and versions into status. Provisions nothing — the Talos path it once carried is removed |
| `SchedulingPolicy` | Reconciles a `PriorityClass`; when Volcano/YuniKorn CRD is present, also reconciles the scheduler-native queue. Gracefully degrades when CRD is absent |
| `HearthResourceQuota` | Projects a `corev1.ResourceQuota` into every namespace labelled with the matching service class, and aggregates their `status.used` back into `status.used`/`status.namespaces`. Scheduler queue limits are deliberately not projected — `SchedulingPolicy` owns those |
| `HearthService` | Dispatches to a registered provider (`internal/services/provider/`) by `spec.type`; the `inference` provider creates a llama.cpp (or Strata) Deployment + Service, sized from `spec.parameters`, and a credentials Secret |
| `NodeTuning` | Diffs desired against the state the node agent **measured**, and reports per node. Disruptive changes wait for a per-node, per-generation approval annotation, then roll one node at a time: cordon → evict → detached unit restart → verify `ActiveEnterTimestamp` moved → uncordon. Any failure halts the campaign with the node left cordoned |

All controllers follow the same pattern: add finalizer on create, reconcile desired → actual, sync `.status` + conditions, emit a Kubernetes Event, clean up on delete. `NodeTuning` is the exception on status: it reports a `phase` per node in `status.nodes[]` rather than writing a `Ready` condition — see [crd-reference.md](crd-reference.md).

**Node agent** (`cmd/agent`, DaemonSet in `deploy/kubernetes/base/node-tuning-agent/`): the other half of NodeTuning. Runs on every node — tainted ones and the control-plane server included — privileged with `hostPID`, so its host commands are `nsenter`ed into PID 1's namespaces, `smartctl` from its own image being the one exception. It observes every 30 s and publishes what the node *measures* (`systemctl show -p MemoryKSM`, the KSM sysfs counters, tuned's active profile), never what it wrote. Because privileged + `hostPID` is host-root-equivalent, the units it may restart are a compile-time allowlist — `k3s`, `k3s-agent`, `kubelet`, `containerd`, exact match — and that allowlist, with the fixed `smartctl` command of `internal/agent/smart.go`, is its security boundary. It supersedes the old `ksm-tuner` DaemonSet, which could only report what it had written.

**Webhooks** (`internal/webhook/hearthrack/v1beta1/` and `internal/webhook/services/v1beta1/`): validation on six of the seven kinds — `NodeTuning` has none, its bounds being carried by CRD schema markers alone; defaulting on HearthNode and HearthJob only. Cert-manager manages TLS; see `config/certmanager/`.

There is one API version, `v1beta1`, and so no conversion webhook. A second version needs one, served by the manager.

---

## Layer 3 — Infrastructure as code (`deploy/`)

Everything needed to stand up the bare-metal cluster the operator runs on.

| Directory | What it provisions |
|---|---|
| `deploy/ceph/` | Rook-Ceph operator + cluster CRs (block + file storage) |
| `deploy/networking/` | Cilium, SR-IOV device plugin, DPDK, RDMA device plugin |
| `deploy/monitoring/` | Prometheus + Grafana + Jaeger + DCGM Exporter |
| `deploy/jobs/` | Argo Workflows templates and DAG manifests |
| `deploy/storage/` | Ceph RGW (S3), DataHub, data fabric namespace |
| `deploy/gitops/` | Flux CD / ArgoCD bootstrap configs |
| `deploy/kubernetes/` | Kustomize base + overlays (development, production) for the UI, plus the node-tuning agent DaemonSet and its RBAC |
| `deploy/caching/` | Alluxio, NVMe burst buffer, Redis cluster, vLLM RDMA KV-cache |
| `deploy/resilience/` | Velero backups, checkpoint controller |
| `deploy/certmanager/` | ClusterIssuer |
| `deploy/terraform/` | Terraform entry point for the bare-metal substrate |
| `deploy/samples/` | Sample workloads for the test cluster |
| `deploy/docker/` | nginx config baked into the UI image |
| `deploy/scripts/` | Bootstrap, health-check, hot-add, and per-component `*-up.sh` installers — including `node-tuning-install.sh` |

---

## Cluster topology constraints

Hearthrack is designed for a **single physical location**:

- One or more racks in the same building (same L2 network segment for RDMA)
- RDMA fabric (InfiniBand or RoCE) is a **local interconnect** — it does not traverse WAN or internet links
- `zones` and `racks` in Hearthrack are **failure-domain labels within the same site**, not geographic regions
- Multi-site / multi-region federation is explicitly **out of scope** for this version

---

## Data flow — job submission

```
User clicks "Submit" in UI
        │
        ▼
HearthrackClient.jobs.submit() — POST /apis/hearthrack.com/v1beta1/namespaces/<ns>/hearthjobs
        │
        ▼
K8s API server validates (webhook: HearthJob defaulting + validation)
        │
        ▼
HearthJob CR stored in etcd
        │
        ▼
HearthJob controller reconciles — creates Argo Workflow CR with:
  - spec.suspend from job.spec.suspended
  - priorityClassName from job.spec.priority
  - gpu-count parameter from job.spec.gpuCount
        │
        ▼
Argo Workflow controller runs the DAG on the cluster
        │
        ▼
HearthJob controller secondary-watch detects Workflow phase change
  → updates the HearthJob's Ready condition (status + reason) + emits K8s Event
        │
        ▼
UI's watch stream fires → re-reads the HearthJob → reflects live status
```
