# Security Policy

Hearthrack is a Kubernetes operator and control plane. A vulnerability in it is a
vulnerability in whatever cluster runs it, so reports are welcome and taken
seriously.

## Supported versions

Hearthrack's first tagged release is `v1.0.0`. Fixes land on `main` and ship in
the next release of the current minor series; there is no backport branch
for older series.

| Version  | Supported |
| -------- | --------- |
| `1.0.x`  | ✅        |
| `main`   | ✅        |
| Anything built from an older commit | ❌ — rebuild from `main` |

## Reporting a vulnerability

**Please do not report security vulnerabilities through public GitHub issues,
discussions, or pull requests.** A public issue tells everyone about the hole
before there is a fix.

Report privately through GitHub's Private Vulnerability Reporting:

> **<https://github.com/hearthrack/hearthrack/security/advisories/new>**

That form is the only supported reporting channel. It opens a draft advisory
visible to the maintainers and to you, and it is where the fix, the CVE
request, and the disclosure are coordinated. If you cannot use it — for
example because the repository's advisory form is unavailable to you — open a
public issue containing **no technical detail**, asking a maintainer to make
contact, and wait to be reached.

### What to include

Please include as much of the following as you can. The first three are what
make a report triageable at all:

- The type of issue (e.g. privilege escalation, RBAC over-grant, SSRF,
  container escape, credential exposure)
- Full paths of the source file(s) involved
- The location of the affected code (branch, commit, or a direct URL)
- Any special configuration required to reproduce it — in particular, whether
  it needs a specific Kubernetes distribution, CNI, or admission configuration
- Step-by-step instructions to reproduce
- Proof-of-concept or exploit code, if you have it
- The impact: what an attacker gains, and what they need already to get there

Hearthrack runs with real cluster authority, so it is especially useful to say
**which principal** the attack starts from — an unauthenticated network
position, a namespaced user, a compromised workload — and what it reaches.

## What to expect

| Stage | Target |
| ----- | ------ |
| Acknowledgement of your report | 5 working days |
| Initial assessment and severity | 10 working days |
| Fix or documented mitigation for Critical/High | 30 days where practical |

Hearthrack is maintained by a small team; these are honest targets, not a
contractual SLA. If a report goes unacknowledged past the first target, please
comment on the draft advisory to nudge it.

## Disclosure

Fixes are disclosed through a GitHub Security Advisory on this repository once
a fix is available, or after 90 days from the report, whichever comes first.
Reporters are credited by name or handle unless they ask not to be.

## Scope

In scope: anything in this repository — the operator (`Dockerfile.controller`),
the control plane UI (`Dockerfile`), `authd` (`Dockerfile.authd`), the
node-tuning agent (`Dockerfile.agent`), the generated RBAC in `config/rbac/`,
the admission webhooks, the Helm chart, and the deployment manifests under
`deploy/`.

**The node-tuning agent deserves particular attention.** It runs on every node
as a privileged DaemonSet with `hostPID`, and its host commands are `nsenter`ed
into PID 1's namespaces — which is host-root-equivalent by construction, and
`smartctl`, below, is the one exception. Its security boundary is that command and
one compile-time allowlist of restartable systemd units (`k3s`, `k3s-agent`, `kubelet`, `containerd`, exact
match, in `internal/agent/apply.go`). **Any path by which a CRD field, an
annotation, or any other attacker-influenced input reaches a unit name, a
command argument, or a file path outside that allowlist is a vulnerability**,
and is exactly the kind of report this policy wants. So is any way to make the
controller perform a restart without the per-node, per-generation approval
annotation.

The agent also runs one command from its own image, without `nsenter`:
`smartctl`, in read-only form, under `timeout`. Its options are a compile-time constant, and the
one variable is a device path that came from the node's own `lsblk` and matches
a strict pattern, in `internal/agent/smart.go`. No CRD field or annotation reaches
it. **A way to make the agent run `smartctl` with another option, on another path,
or to start a self-test, is a vulnerability.** `smartctl` parses what a disk's
firmware answers, as root and unconfined: a memory bug in it, reachable from a
hostile disk, would give the node.

The agent's one storage command that writes is `zpool scrub <pool>`, run
through `nsenter` under the host's `timeout` (`internal/agent/zfsscrub.go`).
The argv is exactly that, with no option; the pool name comes from the agent's
own `zpool list` read of its node and must match ZFS's pool name grammar; the
controller's request (a Node annotation) is a timestamp and names no pool.
**A way to make the agent run another `zpool` verb or option, on a pool it did
not read itself, is a vulnerability.**
Known limit: the agent's ClusterRole already allows `patch` on every Node, so
a compromised agent can write the request annotation on all of them and have
every node scrub its own pools at once. It is still only `zpool scrub` on
local pools; the one-node-at-a-time rule holds against a faulty controller,
not against a compromised agent.
Whoever may write a `StorageHealthPolicy` (the `editor` role) also decides when
and how often every selected node reads all its disks for hours: treat that
right as the right to load the hosts' storage.

The agent's one destructive command set is the wipe of a new disk for an OSD
replacement (`internal/agent/diskwipe.go`): `wipefs -a`, `dd` of zeros at the
head, the tail and the BlueStore label offsets (1, 10, 100, 1000 GiB), `sgdisk
--zap-all`, then `dd` reads of those offsets to check that no BlueStore label
is left (plus the read-only `blockdev --getsize64`), fixed argv, on a `/dev/disk/by-id/wwn-…` or
`nvme-…` path, through `nsenter` under the host's `timeout`. The request is a
Node annotation naming a path, a serial and an id; the agent acts only when
its own `lsblk` of the same pass shows exactly one whole, free disk (no
signature, partition, mount, membership or holder) at that path with that
serial, and only once per id (recorded on the host before acting). **A way to
make the agent wipe a disk that carries data, a partition or a mount, a disk
it did not see itself, or the same request twice, is a vulnerability.** Known
limit: a compromised agent, or anyone who can patch Nodes, can ask any node to
wipe its free disks.

**Ceph.** The manager holds a second dashboard account, used only by the OSD
replacement (`hearthrack-ceph-operator` Secret, docs/osd-replacement.md), with
`read`, `update` and `create` on the dashboard's `osd` scope and `read` on
`pool`. The routes it sends are fixed in `internal/cephmgr/operator.go`: out,
in, purge of one OSD, and reads. What a stolen copy of that account allows is
what the role allows: mark OSDs out or in, purge, destroy or reweight them,
set cluster OSD flags, scrub — enough to lose data if two hosts' OSDs are
purged. It is kept in a Secret only the manager reads; no console tier can
read Secrets of the manager's namespace. A purge needs the old disk's serial
typed at creation and retyped by an admin once the replacement waits for
approval no. 1, plus Ceph's `safe-to-destroy`; a wipe needs the new disk's
serial, which the console never shows before approval no. 2, retyped from the
label. An approval written before its step is cleared when the step starts
and does not count. **A path by which the manager purges an OSD, or the agent
wipes a disk, without the matching serial retyped at its step is a
vulnerability.** The same account sends the everyday gestures of
`HearthCephAction` (in, out, restart, scrub, a flag for a while): out and
restart only when every PG is active+clean and every OSD up and in, and a
flag is unset at the end of its duration; **an out or a restart sent while
that check fails, or a flag left set past its end by Hearthrack, is a bug to
report.**

Note also that **enabling KSM is a security trade-off, not just a performance
one**: merged pages make writes take a measurable copy-on-write fault, which
lets one container probe whether another holds a given page. That is why
`ksm.enabled` defaults to off. Reports about KSM side channels on a cluster
that deliberately turned it on are a documented trade-off rather than a
vulnerability; reports that Hearthrack enables it without the operator asking are
not.

Out of scope, because they are not Hearthrack's to fix — report these upstream:

- Vulnerabilities in Kubernetes itself, in k3s, or in Argo Workflows
- Vulnerabilities in base images (`nginx`, `golang`, `distroless`,
  `ghcr.io/ggml-org/llama.cpp`, `ghcr.io/niko1221/strata`) that Hearthrack merely consumes, unless Hearthrack's use
  of them is what makes the issue exploitable
- Findings that require cluster-admin to begin with, since cluster-admin can
  already do anything Hearthrack can

There is no bug bounty. Hearthrack is not part of any bounty programme, and reports
here are not eligible for rewards from GitHub or anyone else.
