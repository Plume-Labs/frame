# Hearthrack Documentation

Engineering documentation for the Hearthrack operator and control plane. For the product overview and quick start, see the top-level [README](../README.md).

## Contents

| Doc | What it covers |
|---|---|
| [getting-started.md](getting-started.md) | Prerequisites, local dev loop, first deploy — start here |
| [architecture.md](architecture.md) | Three layers (control plane, operator, IaC) and how they fit together |
| [api.md](api.md) | CRD API, TypeScript SDK (`HearthrackClient`), authentication |
| [crd-reference.md](crd-reference.md) | All 21 CRDs across two API groups (`hearthrack.com`, `services.hearthrack.com`) — fields, controllers, webhooks |
| [development.md](development.md) | Build, test, lint, run — Go operator and React UI |
| [deployment.md](deployment.md) | Build image, kustomize overlays, in-cluster auth, cert-manager, installing the operator via Helm, [provisioning a machine with Ubuntu](deployment.md#provisioning-a-machine-with-ubuntu) |
| [upgrading.md](upgrading.md) | Migrating a kustomize install to Helm, chart-to-chart upgrades, what schema stability to expect pre-Phase B |
| [roadmap.md](roadmap.md) | Path from the `v1beta1` beta to stable V1, plus the new API groups building alongside it |
| [provisioning.md](provisioning.md) | How a machine becomes a node: the 2026-09-10 decision to drop Talos, what it invalidated, and the three pieces of work that followed (piece 2, provisioning — on Debian first, on Ubuntu 24.04 since 2026-09-29 — is designed and implemented; runbook in [deployment.md](deployment.md#provisioning-a-machine-with-ubuntu); the Talos code itself was removed on 2026-09-27) |
| [runbook.md](runbook.md) | Operating the live cluster: health, failover, certificates, storage migration, backup/restore, control-plane containment |
| [console-host-move.md](console-host-move.md) | Moving the console to a new host name without locking the owner out: passkeys, the spare admin, rollback |

## 30-second model

```
Operator / CI / UI (TypeScript SDK)
        │  reads/writes Kubernetes CRs directly
        ▼
Hearthrack CRDs (hearthrack.com/v1beta1, services.hearthrack.com/v1beta1)
        │
        ▼
Hearthrack operator (controllers + webhooks)   ← api/, internal/, cmd/
        │  reconciles into
        ▼
Cluster primitives (ArgoWorkflows, PriorityClasses, node labels, llama.cpp, …)
        │
        ▼
Bare-metal IaC (deploy/)
```

- **Control plane** (`src/`) — React UI + TypeScript SDK. Both talk **directly to the Kubernetes API** — no intermediate server. Dev: `kubectl proxy`. Prod: ServiceAccount Bearer token.
- **Operator** (`internal/`) — Kubebuilder v4 controllers (`internal/controller/`, plus `internal/alerting/`) for the CRDs that need reconciling, across two API groups. Not every kind is reconciled: HearthUser is a record `authd` reads and HearthTask is a proxy-written audit trail. More Go binaries ship with it, among them: `cmd/authd` (per-user auth), `cmd/agent` (the node-tuning agent DaemonSet), `cmd/uiproxy` (the in-pod proxy that carries the user's identity), `cmd/provisiond` (machine provisioning), `cmd/updater` (the in-cluster one-click update, which applies a `HearthUpdate` to a signed `HearthRelease`), `cmd/node-updates` (each node's pending package updates, read only) and `cmd/bootstrap` (installs node zero from a laptop).
- **IaC** (`deploy/`) — Ceph (RGW) storage, Cilium RDMA networking, caching (Alluxio, NVMe burst buffer), resilience (Velero), GitOps, and Argo Workflows manifests.

## Scope

Hearthrack manages a **single local cluster** — one physical location, one or more racks sharing an L2 segment for RDMA. Multi-site / multi-region federation is out of scope for this version.
