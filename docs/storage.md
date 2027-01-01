# Storage

Lot 3 (2026-09-13) gives Hearthrack two custom types for storage — `HearthStorage`
and `HearthDiskClaim` — plus a disk inventory that lives on `HearthMachine`.
Full design in
[`docs/superpowers/specs/2026-09-13-storage-design.md`](superpowers/specs/2026-09-13-storage-design.md).
This document describes what the branch actually does, not what that design
proposed; two places below are called out explicitly where implementation
took a different path than the plan.

**Nothing in this lot is deployed.** The branch ends at a local merge, like
the lots before it. Every command below assumes `config/default` (or the
Helm chart) has actually been applied — see [deployment.md](deployment.md)
for what that requires and what still isn't done.

---

## The two types

### `HearthStorage` — a declared, non-destructive entry

The equivalent of a line in `/etc/pve/storage.cfg`: it names a
`StorageClass`, says what kinds of content may live there, and is refreshed
by polling (`internal/controller/hearthrack/hearthstorage_controller.go`, every
two minutes). It creates a `StorageClass` if none exists for the name it
names, and it **never deletes a `PersistentVolume` or a `PersistentVolumeClaim`,
in any branch of the controller or the webhook.** That guarantee is not a
comment — it is the absence of the `delete` verb on both resources anywhere
in the manager's RBAC (`config/rbac/role.yaml` grants only `get`, `list`,
`watch` on `persistentvolumeclaims`, and grants nothing at all on
`persistentvolumes`), kept identical between the kustomize and Helm install
paths by `hack/helm-parity.sh`, which fails the moment one path's RBAC
diverges from the other's.

```yaml
apiVersion: hearthrack.com/v1beta1
kind: HearthStorage
metadata:
  name: ceph-rbd
spec:
  type: ceph-rbd
  content: [workload, model]
  storageClassName: ceph-rbd
  adoptExisting: true   # required: this class already exists in the park
```

- `spec.type` is one of `ceph-rbd`, `ceph-bucket`, `local-path`. NFS and
  iSCSI are not types Hearthrack knows about — nothing in the park runs either.
- `spec.adoptExisting` must be `true` to name a `StorageClass` that already
  exists. Without it, admission refuses the create outright: a `HearthStorage`
  that silently took ownership of an existing class would delete that class
  — and every volume provisioned against it — the moment the entry itself
  was deleted. An **adopted** entry (`status.adopted: true`) owns nothing
  and deletes nothing when it goes away; only an entry that created its own
  class gets an owner reference on it.
- `status.shared` is derived from `spec.type`, never written by a user:
  `ceph-rbd` and `ceph-bucket` are `true`, `local-path` is `false`. It lives
  in status specifically so nobody can declare a local disk shared.
- `status.phase` is `Ready`, `Degraded`, or `Unknown`. Only `ceph-*` entries
  ever leave `Unknown` — a `local-path` entry has no cluster-wide health to
  report, and claiming `Ready` for it would assert something nothing
  measured. A `ceph-*` entry whose health check itself fails to run also
  stays `Unknown`, with the reason in its `Healthy` condition: not knowing
  is not health, in either direction.
- `status.capacity` reports **usable space first, and raw only beside it,
  never alone**. Usable is computed as raw divided by the StorageClass's
  Ceph pool's replication factor. **When the replication factor cannot be
  resolved, no usable figure is reported at all — the field is left empty
  rather than falling back to raw.** This is the fix for the park's own
  capacity incident: OSDs were sized once on a raw number that replication
  quietly divided by three, and a silent fallback to raw here would
  reproduce exactly that read while looking like a correct answer.

  **The replication lookup rests on an assumption never checked against a
  live cluster:** it reads `spec.pool` off the `StorageClass` and looks up a
  `CephBlockPool` of that name in a hardcoded namespace
  (`readReplicationFactor`, `cmd/main.go`). If a `StorageClass` in this park
  does not carry a `pool` parameter, or names a pool that does not exist by
  that name in that namespace, this returns "unknown" rather than a wrong
  number — but the assumption itself has never been run against
  `rook-ceph`'s actual `CephBlockPool` objects.
- `status.claims` counts every PVC provisioning from this entry's class, and
  how many of those carry `hearthrack.com/usage`. See "Labelling an
  existing PVC" below — the gap this reports is normal, not a fault, on the
  day the webhook first lands.

**The Ceph cluster's own namespace and name are hardcoded**, not read from
any spec: `cephClusterNamespace = "rook-ceph"`, `cephClusterName =
"rook-ceph"` (`cmd/main.go`). A `CephCluster` under any other name or
namespace is invisible to `HearthStorage`'s health and capacity reads.

### `HearthDiskClaim` — a one-shot destructive act

```yaml
apiVersion: hearthrack.com/v1beta1
kind: HearthDiskClaim
metadata:
  name: g9-wipe-hddtst05
spec:
  machineRef: { name: g9 }
  byIDPath: /dev/disk/by-id/scsi-3600508b1001c...
  serial: HDDTST05
  destination: wipe   # or ceph-osd
```

`status.phase` is `Pending`, `Claiming`, `Ready`, or `Failed` — and once it
reaches `Ready` or `Failed` it is terminal. Re-running the same act means
creating a new object, never editing this one.

**On this build, a claim that would have succeeded never reaches a phase at
all — but a claim that is refused does.** The controller that drives the
destructive work (`internal/controller/hearthrack/hearthdiskclaim_controller.go`)
is wired in `cmd/main.go` with `unconfiguredWiper`, a stand-in whose every
method returns `"destructive backend not configured: this build ships
HearthDiskClaim's guards only"`. That is deliberate: the real implementation
— the one that actually runs `sgdisk` or `ceph-volume` against a node — is a
physical, human-supervised act against one chosen machine, and shipping it
as part of a manager rollout is exactly the mistake this lot's guards exist
to prevent.

So there are two outcomes, and they are read in two different places:

- **A refusal is a `Failed` phase, visible in `kubectl`.** The identity
  guards — an empty or unmatched or ambiguous `spec.serial`, a
  `spec.byIDPath` outside `/dev/disk/by-id/`, an unreadable
  `HearthMachine`, a machine whose agent has never reported — all run before
  the backend is ever touched. Each one writes `status.phase: Failed` with
  its reason in `status.message`:
  `kubectl get hearthdiskclaim <name> -o jsonpath='{.status.message}'`.
- **Anything past those guards is invisible on the object.** The very next
  thing the controller does is read the claim marker off the machine, and
  on this build that read is what returns the "destructive backend not
  configured" error. The reconcile requeues (R14: a destructive object must
  not turn a read failure into a permanent `Failed`), so the claim sits with
  no phase and the error repeats in the manager's log on every retry. This
  is also why the two guards that gate destruction rather than identity —
  the report's freshness and the disk's occupancy — produce nothing visible
  here either: they run *after* the marker read, deliberately, so that a
  claim which already succeeded is not refused for having occupied the disk
  it was asked to occupy.

In short: `kubectl get hearthdiskclaim` tells you why a claim was refused;
the manager's log is the only place a would-have-succeeded claim says
anything at all.

### Disks are not a type

A disk has no CRD of its own. It is observed, not declared, and lives in
`HearthMachine.status`:

- `status.inventory.drives[]` — what the BMC reports over Redfish
  (`DriveInfo`: model, size, health, serial, bay location, status reasons).
- `status.storage.observed[]` — what the node's own kernel reports, written
  by the node agent (`ObservedDisk`: `/dev/disk/by-id` path, serial, size,
  occupancy).
- `status.storage.divergences[]` — every disagreement between the two,
  computed by `internal/storage.Join` and never read from either source
  directly.

See the next section for how to read `divergences[]`.

---

## The five content types

`spec.content` is a list, not a single value — one Ceph pool can legitimately
hold both application data and model weights, and forcing a choice would
just produce a second `HearthStorage` entry on the same pool. The five values:

| Content    | What it designates                                    |
|------------|--------------------------------------------------------|
| `workload` | Application data.                                      |
| `model`    | Model weights and large read-mostly caches.             |
| `backup`   | Backup targets.                                         |
| `artifact` | Objects and registries.                                 |
| `scratch`  | Ephemeral, reconstructible data.                        |

A PVC's declared usage (see below) is checked against its class's `content`
list, not against a single type.

---

## Labelling an existing PVC

Enforcement is opt-in, per object, and nothing forces it:

```bash
kubectl label pvc <name> -n <namespace> hearthrack.com/usage=<workload|model|backup|artifact|scratch>
```

One PVC, one command, one label. **Nothing requires this.** The content-type
webhook (`internal/webhook/core/v1/pvc_webhook.go`) carries an
`objectSelector` on `hearthrack.com/usage` — a PVC that does not carry
the label is never sent to admission at all, so it is never checked, never
refused, and never touched. The nineteen PVCs already in the park carry none
of it today; the day the webhook is installed, nothing happens to any of
them — no refusal, no migration, and no window where the cluster cannot
provision a volume because a policy arrived before the labels did. The
webhook's own `failurePolicy` is `Ignore` for the same reason at the other
end: a manager that is down or rolling must not be able to stop the cluster
from provisioning storage.

Once a PVC does carry the label, a mismatch is refused with the entry's name
and its allowed list in the message — for example, labelling a PVC
`usage: model` on a class whose `HearthStorage` entry only lists `[workload]`
is refused, naming both.

`HearthStorage.status.claims` is where the gap between policy and reality is
visible: `{total, labelled}` per entry, read as a fact rather than a fault.

---

## The two disk sources, and how to read a divergence

Hearthrack keeps the BMC's list and the node's own kernel list separate on
purpose — `divergences[]` is the datum, not something to be resolved by
merging the two into one. The worked example below is the one the design
was written against.

**The machine:** an HP ProLiant ML350 Gen9 (iLO 4). The BMC's Redfish tree
lists eight disks. The node's own kernel — via `lsblk` and
`/dev/disk/by-id` — sees seven. The eighth, model `MM1000GFJTE` (a 1 TB
disk), serial `HDDTST05`, bay `2I:6:8`, is masked from the host by residual
logical-unit metadata (HPE IML entry `1832`, severity `OK` — informative,
not a fault flag).

**Read this divergence as `bmc-only`, and `bmc-only` is not a hardware
fault.** The BMC has no field that admits the disk is masked: on this
machine, all eight disks — including `HDDTST05` — report `Health: OK` and
`DiskDriveStatusReasons: ["None"]`. There is nothing to alert on in the
BMC's own view of that disk. `divergences[]` exists precisely because
neither source alone can say what the join between the two says: a disk
present in the BMC's inventory and absent from the kernel's. Do not read a
`bmc-only` entry as "this disk failed" — the operator screens and
`src/lib/storage.ts`'s `describeDivergence` deliberately avoid fault
language for this reason: pulling a healthy drive because a screen implied
it had failed is the exact mistake this section exists to prevent. The Ceph
screen lists divergences under "For information" and does not count them as
something to address; a disk the BMC or SMART reports failing has its own,
counted line.

The other two reasons:

- `os-only` — the kernel sees a disk the BMC's list does not contain, or one
  whose serial the BMC never reported at all.
- `mismatch` — both sources agree the disk exists, but disagree about it
  (today: reported size).

**The join key is the serial number.** The one exception, listed below,
only silences a divergence and never identifies a disk. A
Redfish drive name and a `/dev/disk/by-id` path are two different
namespaces; matching on either would match nothing meaningful. A disk with
an empty serial on either side is never matched — not even against another
empty serial on the other side — because two empty strings compare equal in
Go, and that equality is exactly how a disk would get identified, and
potentially claimed, with no real confirmation behind it.

Three cases are not reported as divergences, because they are not
disagreements:

- The BMC lists no drive at all. It says nothing about the node's disks, so
  there is no divergence rather than one `os-only` per disk.
- A BMC drive with no serial, and the one node disk the BMC does not list
  that has the same model and size, each being the other's only candidate.
  Both divergences are dropped; with two identical candidates on either
  side, both stay. A BMC drive whose health is not `OK` (or not reported), or
  that carries a status reason other than `None`, is never silenced this way.
  This only silences the divergence: it names no disk, and
  claims and OSD replacement still select disks from `observed[]` by exact
  serial.
- Sizes within 1 GB or 1% of each other: both sources truncate to decimal
  GB from differently rounded figures.

Disks outside the BMC's controller (NVMe, onboard SATA) show as `os-only`
once the BMC lists at least one drive, unless the model-and-size exception
above pairs one of them.

This example comes from a field log outside this repository, not from a
live run of this code against that machine. **Guard 1 below exists
precisely because that log is not a substitute for reading the serial off
the actual machine before any destructive act.**

### Serials behind a RAID controller in HBA mode

Behind some RAID controllers switched to HBA mode — observed on an HPE Smart
Array P440ar — udev's `ID_SERIAL` and `ID_SERIAL_SHORT` do **not** carry the
disk's serial number but the controller-assigned WWN (`ID_SERIAL_SHORT`
equals `ID_WWN` without its `0x`). The real serial survives in
`ID_SCSI_SERIAL` and in the `/dev/disk/by-id/scsi-SATA_<model>_<serial>`
link name.

Hearthrack is not affected, and should stay that way:

- The node agent reads lsblk's `SERIAL` column, which reports the SCSI
  serial (`ID_SCSI_SERIAL`, VPD page 0x80) when there is one, before
  falling back to `ID_SERIAL_SHORT`. On that machine `observed[].serialNumber` holds
  the label's serial and matches the BMC's `drives[].serialNumber`, so
  `Join` pairs the disks and a `HearthDiskClaim` takes the serial printed on
  the drive. Do not switch the agent to `ID_SERIAL_SHORT` (or to
  `udevadm info` without `ID_SCSI_SERIAL`): every disk behind such a
  controller would turn into one `bmc-only` plus one `os-only` divergence,
  and guard 1 would refuse every claim.
- Installation never matches on a serial. `HearthInstall` and `hearthrack
  bootstrap` name their disks by `/dev/disk/by-id` path
  (`layout.disks[].byID`), resolved on the machine with `readlink -f`
  (`internal/provision/autoinstall.go`, `diskPlaceholders`). Subiquity's own
  `match: {serial: …}` reads `ID_SERIAL` and would not find these disks by
  their label serial; that is one more reason the layout takes by-id paths.

When checking a disk by hand on such a machine, read
`lsblk -d -o NAME,SERIAL,WWN,MODEL`, not `udevadm info | grep ID_SERIAL`.

---

## Claiming a disk: procedure and the five refusals

1. Read the target disk's serial number and `by-id` path off the machine —
   the BMC's inventory or `lsblk -d -o NAME,SIZE,MODEL,SERIAL` on the node,
   confirmed against the physical bay label, not off a log or a screen from
   an earlier session.
2. Create the `HearthDiskClaim` (see the spec above) with `destination: wipe`
   or `destination: ceph-osd`.
3. Watch `status.phase`. A refusal by one of the identity guards lands as
   `Failed` with its reason in `status.message` — read it with `kubectl get
   hearthdiskclaim`. A claim that gets past them reaches no phase at all on
   this build (see above): watch the manager's log for the "destructive
   backend not configured" error instead, repeating on every retry.

Before any of that ever reaches the (unconfigured) destructive step, the
controller runs five refusals, each closing a real defect found while
building the previous lot:

1. **Serial mismatch or missing.** `spec.serial` must match exactly one
   entry in `HearthMachine.status.storage.observed[]`. An empty serial on
   either side is a refusal, not a match — two empty strings are equal, and
   that is how a disk gets wiped with no real confirmation. **Two disks
   answering to the same non-empty serial is also a refusal**, not a pick of
   either: the claim cannot say which one it means to destroy, and an
   ambiguous match is refused exactly as a missing one is.
2. **A non-`by-id` path.** `spec.byIDPath` must be under
   `/dev/disk/by-id/`. An `sdX` path is refused outright — on the machine
   this was built against, `sdX` ordering changed across all three reboots
   tried.
3. **No report, a stale report, or an occupied disk.** A machine whose agent
   has never reported disks authorises nothing — not knowing is not an
   authorisation — and it names nothing either, so that half runs with the
   identity guards and lands as `Failed`. The other two halves, a report
   older than five minutes and a disk whose `Occupancy` is anything but
   `free` (mounted, a partition table, an LVM PV, an existing Ceph OSD),
   run immediately before the destructive call and *after* the marker is
   read: a claim that already succeeded leaves the disk occupied, and
   reading that as a refusal would turn a success into a `Failed` that
   blames the disk. On this build they are therefore never reached — see
   the note above. **What the operator does about it:** check the agent's
   own health on that node (the report age is in the refusal message) or
   inspect the disk directly with `lsblk`/`wipefs -n` before creating a
   claim on it again.
4. **An ambiguous or unconfirmed prior claim on the same disk.** The claim
   marker lives on the machine itself, not in the controller's memory — a
   manager restart previously replayed an entire destructive sequence
   because the only record it had already run was process-local. Reading
   that marker back can land in one of two states, both refusals if the
   claim isn't the same one already recorded:
   - A different claim's marker is already there → refused, naming the
     existing claim.
   - **This claim's own marker exists but was never confirmed complete** —
     the manager may have restarted mid-gesture, or a previous attempt's
     cleanup failed. **What the operator does about it:** the disk must be
     inspected by hand before any retry. Nothing here resumes automatically
     — a claim that started and cannot confirm it finished is treated as
     unsafe, not as a claim to pick back up.
5. **A failure in the destructive call itself.** The phase does not become
   `Ready` because the failure happened after the useful (destructive) work
   already ran; the error from the destructive backend is surfaced and the
   claim requeues, never silently swallowed. (A *separate*, non-terminal
   detail worth knowing: if the destructive work itself succeeds but the
   completion marker fails to write afterward, the claim **does** still
   become `Ready` — that failure says something about bookkeeping, not
   about the disk, and refusing `Ready` there would force every future
   resume to fail closed forever on a disk that was actually fine.)

---

## Storage health alerts

The node agent reads md, ZFS and LVM into `status.storage.local`, and the BMC
reports endurance in `status.inventory.drives`. On each pass the HearthMachine
controller turns that into four conditions and, for each thing wrong, a
HearthAlert. The relay then delivers it to subscriptions like any Alertmanager
alert; the console's Storage → Health → Per machine tab shows it per machine and per mirror.

| Condition and alert | Severity | True when |
|---|---|---|
| `StorageDegraded` | critical | an md array is degraded (missing or failed member, inactive), any level; a pool's health is not `ONLINE`; a vdev is `DEGRADED`, `FAULTED`, `OFFLINE`, `UNAVAIL` or `REMOVED`, or has read, write or checksum errors; a solid-state disk fails its SMART self-assessment |
| `ScrubErrors` | critical | the last completed scrub of a pool found errors |
| `StorageCapacityHigh` | warning | a pool's capacity reaches `zfsCapacityPercent`; clears two points below |
| `DiskWearHigh` | warning | a drive's endurance use, from its BMC or else from the disk, reaches `ssdWearPercent` |

There is one alert per device: `StorageDegraded` on `md0` and on `tank` are two
alerts, and an alert stays one object from firing to resolution and through a
relapse. A vdev's error counters only go back to zero with `zpool clear`, so
the alert stays until someone does it. An array in resync stays degraded, and
the alert open, until the resync ends. LVM is not assessed.

**Only a complete read changes anything.** A stack in `error` or `busy`, an
agent silent for ten minutes, or a BMC that missed the last probe neither
raises an alert nor clears one, whatever the last lists said:

- an alert already open stays open, and its condition stays `True` with reason
  `LastReadHeld`;
- with nothing open the condition is `Unknown`, reason `ReadUnavailable`. It is
  never `False`, which would claim a read nobody made. `DiskWearHigh` rests on
  the BMC where it gives figures, so a silent agent alone does not touch those.

**A read that says nothing about a device clears nothing.** A pool a reboot did
not import reads the same as a pool destroyed on purpose, and a disk the BMC
failed to return the same as one pulled. So an alert stays open, `LastReadHeld`,
when its device is missing from the list (a stack gone `absent` included), when
the field it rests on is empty, or when a new scrub leaves no error count.
Deleting the machine resolves its alerts, even if the manager was down at the
time.

To close the alert of a device removed on purpose, an admin uses "Removed on
purpose" in Storage → Health → Per machine, after a confirmation. That writes
`spec.alertRelease` on the HearthMachine, the admin-only patch that carries power
actions, and leaves a HearthTask. The controller acts on it once, sends subscribers
a real resolution, and records the outcome in `status.lastAlertRelease`. It closes
only what a read is holding: an alert the current read confirms stays open.

A list known to be partial gives `Unknown`, reason `ReadUnavailable`, when nothing
is wrong in what it shows: the agent's lists past their limit, its 64 disks, a vdev tree cut, a
BMC inventory at its 32 drives. Drives past that limit are not assessed.

**Wear comes from the BMC, then from the disk.** Where the BMC gives no figure
(iLO 4 sends `SSDEnduranceUtilizationPercentage: null` for third-party SSDs), the
agent reads the disk's own SMART data, in `status.storage.observed[].smart`,
every disk not known to spin, every six hours, when the agent starts and, for a
disk whose read gave no self-assessment, every thirty minutes, with `smartctl`
from its image. An NVMe gives `percentage_used`, a SAS disk its solid state media
log page. A SATA disk gives the standard
"Percentage Used Endurance Indicator" of its device statistics, or failing that
the normalized value of a life attribute, chosen by the name smartctl gives it
(`Media_Wearout_Indicator`, `SSD_Life_Left`, `Percent_Lifetime_Remain`,
`Remaining_Lifetime_Perc`, `Perc_Rated_Life_Remain`, `Percent_Life_Remaining`,
`Wear_Leveling_Count`): an ID means something else from one model to the next. A
figure from the disk settles an open `DiskWearHigh`, raised or cleared, even while
the BMC stays at `null`. An SSD with no figure from either makes the condition
`Unknown`, reason `WearNotReported`.

A failing SMART self-assessment raises `StorageDegraded` on the disk's serial. An
NVMe whose only critical warning is its temperature does not. A disk not known
to spin, not read yet or whose read fails or gives no self-assessment, makes
`StorageDegraded` `Unknown`, reason `ReadUnavailable`, naming the disk, and keeps
what that disk had open. So does one `smartctl` cannot reach, such as a logical
volume behind a RAID controller if the kernel does not call it rotational, and one
that is not `/dev/sdX` or `/dev/nvmeXnY`, which is refused: such a machine stays
`Unknown` on this condition, and a real fault still raises it. So does a disk the
kernel calls rotational and the BMC an SSD: it is not read. A drive only the BMC
lists is not presented to the node and owes no read. A new disk waits up
to thirty minutes for its first read. So the conditions also go `Unknown` for a
moment when the agent restarts, without touching what is open. Wear does not need the agent where the BMC gives a figure:
with the agent silent, `DiskWearHigh` stays what the BMC says, and `Unknown` if a
solid-state disk depends on the agent. A BMC that lists no drive leaves `DiskWearHigh` `Unknown`, though a figure
from a disk still raises its alert. A disk replaced after a SMART alert stays
`LastReadHeld` until "Removed on purpose" closes it.

The assessment runs with the BMC probe, every minute, including when the BMC
does not answer. A BMC that stays down stretches the probe's backoff, so a
storage alert can then take up to 30 minutes.

### Thresholds

The two thresholds live in the cluster-scoped singleton
[`StorageHealthPolicy`](crd-reference.md#storagehealthpolicy), edited from the
Health tab: the write goes through `hearthrack-uiproxy` and leaves a HearthTask like
any console mutation. Without the object, both thresholds are 80 %. A change
reaches each machine at its next pass.

## Planned ZFS scrubs

`StorageHealthPolicy.spec.scrub` has Hearthrack start the ZFS scrubs, one node at a
time, instead of the distribution's cron. The result lands where T-1 already
judges it: the pool's scan line and `ScrubErrors` on the node's HearthMachine,
and the Storage → Health → Per machine tab.

```yaml
apiVersion: hearthrack.com/v1beta1
kind: StorageHealthPolicy
metadata:
  name: default
spec:
  scrub:
    nodeSelector:
      matchLabels:
        hearthrack.com/zfs: "true"
    intervalDays: 30      # between two completed scrubs of a node
    windowStart: "02:00"  # a scrub may start from here…
    windowHours: 4        # …for four hours
    timeZone: Europe/Paris
```

- **One at a time, whoever started it.** No node is asked to scrub while any
  pool of any node reports a scrub or a resilver in progress (a cron's
  included), while a node's ZFS read is in `error` (its lists are empty, so a
  resilver there would not show), or while a failed request is unsettled
  (below). The window bounds when a request is written, not how long the
  scrub runs: the agent takes a request for up to twenty minutes, so a scrub
  can start up to about twenty minutes after the window closes.
- **`timeZone`** is an IANA name (`Europe/Paris`, `UTC`). Do not write
  `Local`: Go reads it as the zone of the controller's container, which is
  `UTC` in the shipped image and not what a host's cron would call local.
- **Who can start heavy host I/O.** A scrub reads every disk of a pool for
  hours. Whoever may edit a `StorageHealthPolicy` (the `editor` role) decides
  when and how often that happens on every selected node; grant it as you
  would a right to run `zpool scrub` there.
- **Disable the distribution's cron** on the selected nodes (Ubuntu:
  `/etc/cron.d/zfsutils-linux`): Hearthrack never starts beside it, but cannot stop
  it from starting beside Hearthrack.
- **The order**: a node Hearthrack never scrubbed, then the oldest completed scrub,
  then by name. A node is eligible when its HearthMachine reports ZFS present
  with an `ONLINE` or `DEGRADED` pool; a suspended or faulted pool is skipped.
  The read must be under 10 minutes old (the agent reads every 30 s) and
  complete (`poolsOmitted` 0): a node that stopped reporting, powered off or
  with its agent down, is never asked, since its failure would hold the lock
  until it came back. An agent clock more than 10 minutes behind the
  controller's makes its node look silent too.
- **The protocol lives on the Node** (annotations `hearthrack.com/zfs-scrub-*`).
  The controller writes `requested`; the agent writes back `acknowledged` and
  `started-at`, then runs `zpool scrub <pool>` on the pools it reads itself; the
  controller records `completed` once a storage read dated after the start
  shows every pool's scrub finished ("scrub repaired … on <date>", the date
  after the start, with 13 hours of margin for the host's zone: a line left by an
  earlier scrub does not count). The agent writes `acknowledged` *before* it
  runs `zpool scrub`, so a request re-issued meanwhile is seen as new; when no
  pool could be started it takes the acknowledgement back, and the controller
  fails the request after ten minutes. The agent ignores a request more than
  twenty minutes old, so a leftover never fires later (it logs that once, not
  every thirty seconds).
- **Failures** (event `ScrubFailed` on the policy, node left alone for a day):
  the agent did not take the request in ten minutes, no read came in the
  forty minutes after the request, or the scrub ended without completing
  (stopped, paused). A failure does not restart the interval. It does not
  release the lock either: a scrub may be running all the same, so
  `zfs-scrub-unsettled` holds every other node until that node publishes a
  newer complete read with nothing scanning (event `ScrubSettled`). An agent
  that stays silent therefore stops the plan — on purpose. To release it by
  hand, once you have checked `zpool status` on the node, remove that
  annotation. While the start window is open, a node holding the plan back
  with no scrub of Hearthrack's own in flight — its ZFS read fails, an unsettled
  failure, or a scan shown only by a read too old to be one still running —
  is named by a warning event `ScrubWaiting` on the policy, repeated on every
  pass (the event recorder folds the repeats into one with a count). A pool
  really scanning on a recent read is progress and says nothing.
- **To stop**: remove `zfs-scrub-requested` from the node before the agent
  takes it; a scrub already running is stopped on the node with
  `zpool scrub -s <pool>`, which Hearthrack records as failed. Removing
  `spec.scrub` starts nothing new; a request in flight is still concluded.

---

## Storage → Volumes: the physical path of each claim

Read-only. One row per PersistentVolumeClaim, fullest first:

- **Used by**: the controller of each pod mounting the claim (a Deployment is
  found through its ReplicaSet), and the nodes they run on. A claim no pod
  mounts (finished Job pods do not count) shows "unused" and, for a CSI volume, the node its VolumeAttachment
  names.
- **Used / size**: `kubelet_volume_stats_used_bytes` over
  `kubelet_volume_stats_capacity_bytes`. A claim the kubelet does not report
  is shown `?`, never 0 %. At 85 % it is flagged, at 95 % it is critical; both
  also appear in the Overview's "Needs attention".
- **Physical path**: for ceph-csi, the pool the PV was created in
  (`volumeAttributes.pool`, else the StorageClass's `pool`), its CRUSH rule
  from the ceph-mgr read, and the OSDs it may place copies on: those of the
  CephBlockPool's `deviceClass` (every class when unset) that are up and in.
  A pool no CephBlockPool declares (a CephFilesystem data pool) lists every
  OSD and says so. An RBD image on an erasure-coded pool is followed to its
  `dataPool`, where its data is written. The pool size is the one the mgr
  reports, else the CephBlockPool's. Until the Ceph diagnostic answers, the
  path says "OSDs not collected" rather than showing an empty set. For
  local-path, the node the PV is pinned to and its directory.
- **Write**: the slowest commit latency (`ceph_osd_commit_latency_ms`) among
  those OSDs now, and the worst 5-minute average of any of them over 24 h.
  It is the worst copy, not an average: a replicated write is acknowledged
  only once every copy is committed.

The banner names an OSD that is **on every write** of a pool: the pool's
failure domain is `host`, it has as many eligible hosts as copies (so each
placement group has one copy per host), and the OSD is its host's only
eligible one. Above 50 ms, every write of every volume in that pool waits for
it. On the cluster this was written for, that is the zvol OSD on cp.

Nothing on this screen writes. The viewer tier reads PVCs, PVs,
StorageClasses and VolumeAttachments; no tier may create, change or delete
them (`TestVolumeGraphIsReadableAndNeverWritable`).

## What is not delivered

- **The real `Wiper`.** This build ships `HearthDiskClaim`'s guards only; the
  implementation that runs `sgdisk`/`ceph-volume` against a real disk is a
  separate, human-supervised step against one chosen machine, and is not
  part of this lot.
- **NFS, iSCSI.** Neither is a `HearthStorage` type. Nothing in the park
  needs either, and a backend nobody runs is a backend nobody tests.
- **LVM, manual partitioning.** Not `HearthDiskClaim` destinations. `wipe`
  and `ceph-osd` are the two the park actually needs; each other option is a
  distinct destructive operation with its own failure modes this lot does
  not take on.
- **Volume resize.**
- **Snapshots and backup.** A distinct lot.
- **The replication-factor lookup, unverified against a live cluster.** It
  assumes every Ceph-backed `StorageClass` carries a `pool` parameter naming
  a `CephBlockPool` that exists by that name in a hardcoded namespace — see
  "The two types" above.
- **The Ceph cluster's namespace and name, hardcoded in `cmd/main.go`** —
  `rook-ceph`/`rook-ceph` — rather than read from any spec.
- **Deployment.** Nothing in this lot has been applied to a cluster; see
  [deployment.md](deployment.md).
