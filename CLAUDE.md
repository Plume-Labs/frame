@AGENTS.md

# Claude-specific rules

`AGENTS.md` is the canonical guide. This file only adds what is specific to Claude sessions.
Where `AGENTS.md` still carries generic kubebuilder text (multi-group conversion steps, example
`create api` commands), the tree wins: check the code and `PROJECT` before following it.

## Real pitfalls of this repository

- Generated, never hand-edited: `config/crd/bases/*`, `config/rbac/role.yaml`,
  `config/webhook/manifests.yaml`, `**/zz_generated.*.go`, `PROJECT`. Change the types or the
  `+kubebuilder:` markers, then run `make manifests generate`.
- The Helm chart carries verbatim copies of the CRDs. After `make manifests`, run
  `make helm-sync-crds`; CI runs `make helm-crds-check` and fails on drift.
- Counts of CRDs, Go binaries and Dockerfiles in the headline docs are checked by
  `./hack/check-doc-scope.sh` (run by the lint and docs workflows). Adding a CRD, a `cmd/<name>/`
  or a `Dockerfile*` means updating the numbers in `README.md`, `AGENTS.md`, `docs/*.md`.
- Nine binaries, not one: kubebuilder commands apply to the manager only. `cmd/agent` is a
  privileged DaemonSet; `internal/agent/` (restartable-unit allowlist in `apply.go`, fixed
  `smartctl` command in `smart.go`) is security-critical. Widening either needs a human decision.
- `v1beta1` API types are frozen: read `docs/upgrading.md` before touching them. A change to a
  CRD, RBAC or the webhook calls for `make test-upgrade` (needs Kind, not run by default).
- `status.verified` of a FrameRelease is written only by `cmd/release-sync`. Do not add a second writer.
- Never delete `// +kubebuilder:scaffold:*` markers; do not move files the CLI expects in place.
- e2e, demo and upgrade tests run on a throwaway Kind cluster, never a real one.

## Before pushing

Go (run what the change touches):
- `make manifests generate` after any `*_types.go` or marker change
- `make lint` (CI: `make lint-config`, `make lint`, `make helm-lint`, `make helm-parity`)
- `make test` (envtest, downloads its binaries on first run)

UI (`src/`): `npm ci`, then `npm run lint`, `npm run typecheck`, `npm test`, `npm run build`.

Verified in a clean checkout: `make help`, `go build ./...`. The other targets above are taken from
the Makefile and the CI workflows and were not run when this file was written.

## Commits and pull requests

- Conventional Commits (`feat(ui): ...`, `fix(operator): ...`), one change per pull request,
  a description that says why.
- Every commit needs a `Signed-off-by` line: `git commit -s`. The DCO check fails otherwise.
  Do not add a `Co-Authored-By` trailer.
- Work on a `claude/<topic>` branch cut from `main`. Never push to `main`, never merge a pull
  request: the owner reviews and merges.
- Stage files by name; never `git add -A` or `git add .`.

## Safety

- This repository is public. Never commit secrets, tokens, kubeconfigs, or anything specific to a
  site or an environment (addresses, host or domain names, node inventories, personal data).
  Samples under `config/samples/` use placeholders only.
- Nothing irreversible on a cluster (apply, delete, upgrade, drain, BMC or firmware action,
  image push) without the owner's explicit approval. Reading is fine; writing to production is not
  delegated.
- Do not write change-detector tests (counts, catalogs, version strings that fail whenever
  data is updated). Assert invariants and relationships; a test that reads like a snapshot of
  current data should not be written.

## Models and delegation

Subagents live in `.claude/agents/`. Their models are fixed in their frontmatter.

- Main agent (Opus): leads, decides, integrates. Never delegates a trade-off, a write
  with production risk, or a deployment.
- Advisor (Fable): second opinion on a design or a doubtful diagnosis, not an executor.
- `codeur` (Sonnet): writes code and tests on a branch, with a precise brief and a file scope.
- `relecteur` (Opus, read-only): a fresh agent reviews the whole branch, never the author's context.
- `fouilleur` (Haiku, read-only): searches, inventories, log reading, simple lookups.
- Brief every subagent with the goal, the files in scope and what is already ruled out; it sees
  nothing of this conversation. Verify its claims before relaying them.
