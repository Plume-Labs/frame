# Names

The project, the product and everything it creates are named **Hearthrack**.

| What | Name |
|---|---|
| API groups | `hearthrack.com` and `services.hearthrack.com`, version `v1beta1` |
| Kinds | `Hearth*` (`HearthNode`, `HearthJob`, `HearthService`, …), plus `NodeTuning`, `SchedulingPolicy`, `StorageHealthPolicy`, `NetworkHealthPolicy` and `InferenceModel` |
| Labels and annotations | under `hearthrack.com/`, `services.hearthrack.com/` and `rbac.hearthrack.com/` |
| Namespaces | `hearthrack-system` (operator), `cluster-control` (console and sign-in) |
| Objects | `hearthrack-*` |
| Groups of people | `hearthrack:admins`, `hearthrack:operators`, `hearthrack:viewers` |
| Metrics | `hearthrack_*` |
| Images | `ghcr.io/hearthrack/hearthrack-{controller,ui,authd,uiproxy,provisiond,agent,updater,node-updates}` |
| Chart | `oci://ghcr.io/hearthrack/charts/hearthrack` |
| Account on installed machines | `hearthrack` |

## The former name

Until 2026-12-31 the code used the project's first name, **Frame**: groups
`frame.plume-labs.io` and `services.plume-labs.io`, kinds `Frame*`, namespace
`frame-system`, objects `frame-*`. Nothing in the product reads those names any more, with
one exception: Hearthrack logs into a machine installed under the old name with the account
`frame` when `hearthrack` is refused.

A cluster installed under the old names does not upgrade in place: a Kubernetes API group
cannot be renamed. `hack/migrate-from-frame` moves one; see
[upgrading.md](upgrading.md), "Coming from Frame".

Design notes under `docs/superpowers/` and `docs/specs/`, the release records and the older
entries of `CHANGELOG.md` keep the names that were true when they were written. Images and
charts already published under the old names stay where they are and receive nothing new.
