# Hearthrack and the `frame` names

The project is named **Hearthrack**. It was called **Frame** until November 2026,
and the old name still appears in the places below. They stay on purpose: renaming
them would break clusters that are already running, and none of them is shown to a
person as the product name.

## What changed

- README, documentation, `SECURITY.md`, and the product name in the texts the console shows to people and `kubectl explain` prints (code comments may still say Frame).
- The container images are published under their new names,
  `ghcr.io/hearthrack/hearthrack-{controller,ui,authd,uiproxy,provisiond,agent,updater,node-updates}`.
  The former names, `ghcr.io/hearthrack/frame-<name>`, are no longer pushed: tags already
  published stay, nothing new is added. A manifest that still pulls `frame-<name>` changes
  to `hearthrack-<name>`.
- The Helm chart is named `hearthrack` (`charts/hearthrack`,
  `oci://ghcr.io/hearthrack/charts/hearthrack`); it was `frame`. The objects it renders keep
  their names, namespaces and selectors: only the informational label `helm.sh/chart` changes.
  An existing release upgrades in place, under the release name it already has:
  `helm upgrade frame oci://ghcr.io/hearthrack/charts/hearthrack …`.
- Machines are installed with the account `hearthrack`; it was `frame`. A machine that is
  already installed keeps `frame`: nothing renames it. Hearthrack logs in as `hearthrack` and
  tries `frame` when the machine refuses it, with the same key and the same host key.
- The namespace field for the `Frame*` objects in Settings is labelled `Hearthrack`.
- The repository moved to `github.com/hearthrack/hearthrack`, and the Go module path with it.
  Images, the chart and the release artefact are published under `ghcr.io/hearthrack/`.
  Packages pushed earlier under `ghcr.io/plume-labs/` stay there and receive nothing new:
  container packages belong to an account and do not move with a repository.

- The console now carries the Hearthrack visual identity (charter, track D · hybrid):
  inline logo (`src/components/HearthrackMark.tsx`), ink-navy and ember palette in
  `src/index.css`, Inter and JetBrains Mono, favicon set and web manifest in `public/`.
  The console is dark-only; `--accent` stays green because it means "healthy".

## What stays `frame` (compatibility aliases)

| Name | Why it stays |
|---|---|
| API group `frame.plume-labs.io`, versions `v1alpha1` / `v1beta1`, and the `Frame*` kinds (`FrameJob`, `FrameNode`, `FrameUser`, …) | Stored objects, RBAC, Terraform and SDK users all reference them. Changing a group means a new CRD set and a data migration, not a rename. |
| Namespaces `cluster-control` and `frame-system`, and resource names such as `frame-uiproxy`, `frame-auth-tls` | Renaming a namespace or a Secret recreates it. |
| Label `app.kubernetes.io/name: frame` and the `frame-` name prefix in the chart | Fixed in the chart, not derived from its name. A Deployment selector is immutable, and `helm upgrade` must find the same objects. |
| The `frame-sdk` module in `src/lib` and the `FrameClient` class | Import paths. |
| Request header `X-Frame-Action`, labels and annotations under `frame.plume-labs.io/` | Part of the wire format. |

A future major version may introduce a new API group alongside the old one; that
needs its own migration plan and is not part of this change.

## Not done in the repository

Transferring and renaming the GitHub repository, the organisation settings, and reserving
domains are done by an owner by hand. GitHub redirects the old repository URL for as long as no
new repository takes the old name.
