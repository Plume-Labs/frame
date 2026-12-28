# Hearthrack and the `frame` names

The project is named **Hearthrack**. It was called **Frame** until November 2026,
and the old name still appears in the places below. They stay on purpose: renaming
them would break clusters that are already running, and none of them is shown to a
person as the product name.

## What changed

- README, documentation, `SECURITY.md`, and the product name in the texts the console shows to people (a few comments and API-side labels still say Frame).
- The container images are published under their new names,
  `ghcr.io/hearthrack/hearthrack-{controller,ui,authd,uiproxy,provisiond,agent,updater,node-updates}`.
  Each image is **also** pushed under its former name, `ghcr.io/hearthrack/frame-<name>`
  (same tags, same digest), so a manifest that changes only the owner keeps working.
  The old names are kept for the transition; when they stop being pushed is not decided yet.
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
| Helm chart name `frame` (`charts/frame`, `oci://ghcr.io/hearthrack/charts/frame`) | The chart name is part of every resource name it renders; a different name is a different Helm release, not an upgrade. |
| The `frame-sdk` module in `src/lib` and the `FrameClient` class | Import paths. |
| Request header `X-Frame-Action`, labels and annotations under `frame.plume-labs.io/` | Part of the wire format. |
| The `Frame CRs` label in Settings | It counts the `Frame*` objects. |

A future major version may introduce a new API group alongside the old one; that
needs its own migration plan and is not part of this change.

## Not done in the repository

Transferring and renaming the GitHub repository, the organisation settings, and reserving
domains are done by an owner by hand. GitHub redirects the old repository URL for as long as no
new repository takes the old name.
