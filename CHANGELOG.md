# Changelog

All notable changes to Hearthrack (formerly Frame) are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the chart and
release tags follow [Semantic Versioning](https://semver.org/).

## [Unreleased]

### Changed (breaking) — everything is named Hearthrack

- API groups are `hearthrack.com` and `services.hearthrack.com` (they were `frame.plume-labs.io` and
  `services.plume-labs.io`), kinds are `Hearth*` (they were `Frame*`), the operator's namespace is
  `hearthrack-system` and its objects `hearthrack-*`. Labels, annotations, groups
  (`hearthrack:admins`), metrics (`hearthrack_*`), the `X-Hearthrack-Action` header, the
  `HEARTHRACK_*` variables and the SDK (`HearthrackClient`) follow.
- `v1alpha1` and the CRD conversion webhook are gone: `v1beta1` is the only version.
- **Action needed** on a cluster installed before this version: it does not upgrade in place, and the
  one-click updater cannot cross it. `hack/migrate-from-frame` moves it without recreating a workload
  or a volume: see `docs/upgrading.md`, "Coming from Frame".

### Changed (breaking) — the chart is named `hearthrack`, and the `frame-<name>` images stop

- The Helm chart `frame` is now `hearthrack`: `charts/hearthrack` in the repository,
  `oci://ghcr.io/hearthrack/charts/hearthrack` once published.
- Images are published as `ghcr.io/hearthrack/hearthrack-<name>` only. **Action needed** if a manifest
  or a values file still pulls `ghcr.io/hearthrack/frame-<name>`: published tags stay, new versions
  are not pushed there.
- Settings: the namespace field "Frame CRs" is labelled "Hearthrack". Installer refusals on the
  machine's screen, `hearthrack bootstrap` output and `kubectl explain` say Hearthrack too.

### Changed (breaking) — installed machines get the account `hearthrack`

- The installer creates the account `hearthrack` instead of `frame` (same SSH key, passwordless sudo,
  no password). **Action needed** for scripts that log into newly installed machines: use
  `ssh hearthrack@<node>`. Machines already installed keep `frame`, and Hearthrack still logs into
  them: it tries `hearthrack`, then `frame`. No reinstallation is needed.

### Changed — the Security screen counts what needs a look, and says who acted

- Falco detections are grouped by rule and workload (by rule, namespace and user for audit events),
  with counts and, when Prometheus scrapes Falcosidekick, first and last seen over 24 hours. The
  headline counts groups to look at, not events.
- Expected activity (GPU operator roles, CI runners, platform controllers) is set apart with its
  reason, never dropped. The list is on the Settings screen, in the new ConfigMap
  `cluster-control-security` that only admins may write. No critical detection is set apart unless
  the site names its exact rule and namespace; credential theft, container escape, takeover and
  impersonated requests never are.
- **Action needed** where Falcosidekick is not at its default namespace, selector or port: they moved
  to that same ConfigMap, so an admin enters them again on the Settings screen.
- Detections sort worst first: the screen read Falcosidekick's priority number the wrong way round.
- Exec sessions and role changes show the user or service account, once Falcosidekick exports it:
  re-run `deploy/scripts/security-up.sh`, or see `docs/deployment.md`.

### Changed (breaking) — the project moves to the `hearthrack` organisation

- The repository is now `github.com/hearthrack/hearthrack`, and so is the Go module path. A
  program that imports the API types replaces `github.com/Plume-Labs/frame` with
  `github.com/hearthrack/hearthrack` in its imports and `go.mod`.
- Images, the chart and the release artefact are published under `ghcr.io/hearthrack/`
  (`hearthrack-<name>` and `oci://ghcr.io/hearthrack/charts/hearthrack`).
  Packages already pushed under `ghcr.io/plume-labs/` stay there and receive nothing new.
- release-sync now defaults to `--repository=ghcr.io/hearthrack/hearthrack-release` and
  `--signer-repository=hearthrack/hearthrack`: releases are signed by the build workflow of the
  new repository. A site that set either flag changes both together.

### Fixed — alerts that stayed open in the registry for ever

- The manager now asks every Alertmanager replica, every 5 minutes, which alerts it holds. It closes
  the FrameAlerts missing twice in a row, whose resolution never came, and reopens a closed one that
  Alertmanager still holds. Nothing changes while a replica cannot be reached. Shortly after an
  upgrade, subscribers receive the resolutions they had missed. New flag `--alertmanager-url`, in the
  chart `alerting.alertmanagerURL`; see "Alerts that stay open in the registry" in `docs/runbook.md`.
- An alert without an `alertname` label is recorded under its `rule` label.

### Added — the guided installer's page on the machine's own screen

- `hack/build-kiosk.sh` and `hack/build-installer-iso.sh --kiosk`: the installer ISO shows its page
  full screen on the machine's display (keyboard and mouse, 800x600 and up), with nothing offered to
  the network; the text assistant takes the screen back when graphics fail. The page asks the
  keyboard layout first. Adds about 182 MiB to the ISO.

### Added — optional sign-in throttling in authd

- `TRUSTED_PROXY_HOPS`, off (`0`) by default and as shipped: when set, the sign-in routes (bootstrap,
  passkey login, enrolment, invitation acceptance) answer 429 with `Retry-After` past 20 calls in a
  burst from one client address, then one every 3 seconds, and the console says how long to wait.
  Session renewal (`/auth/token`) is never throttled. The client address is the `X-Forwarded-For`
  entry that many places from the right, so a forged header changes nothing; a request without that
  entry is not throttled. Turn it on only when the ingress keeps client addresses
  (`externalTrafficPolicy: Local`) and nothing reaches the console without crossing it: see
  `docs/api.md`.
- A failed `/auth/login/begin` is now logged.

### Added — a name and HTTPS for a new cluster's console

- The guided installer asks an optional console name when it starts a new cluster. With one, the
  console answers over HTTPS under that name with a private CA (cert-manager, constrained to the
  name), so passkeys work. It stays on the machine's loopback unless the network box is ticked.

### Added — `cpuRequest` on an inference FrameService

- `parameters.cpuRequest` sets the CPU the pod asks the scheduler for, below its limit, on llama.cpp,
  Strata (its MTP init container too) and CPU-placed models alike. The limit, threads, memory and the
  card do not change, nor what Frame's admission and quota count (the limit). Without it, pods render
  exactly as before, so upgrading the operator restarts no server; removing it puts the request back
  to the limit (`100m` for `placement: cpu`).

### Changed — the console menu: twenty entries become eight

- The side menu now has eight destinations, each opening onto its screens: **Home**, **Machines**
  (List, Installs), **Storage** (Health, Volumes, Disks, Backups, Maintenance), **Services**
  (Inference, Databases, Caches and queues), **Applications** (Applications, All workloads, Jobs),
  **Activity** (Alerts, Operations, Events), **Advanced** (fleet-wide tools, below) and **System**
  (Updates, Accounts and access, Security, Settings). One destination is open at a time; the menu is a rail of icons below
  1024 px and a sheet on a phone, and works from the keyboard.
- Moved: Alerts and Events from Security to Activity; Tasks is Activity › Operations; Resilience
  (backups) from Capacity to Storage › Backups; Ceph actions to Storage › Maintenance; Disks and
  Replace OSD to Storage › Disks; Volumes and Entries to Storage › Volumes. Nodes and Hardware,
  which showed the same machine list, are one entry, Machines › List.
- Fleet-wide tools are under Advanced: Scheduling, Node tuning, Burst buffer, Racks,
  Placement, Lineage, Network, GPU, Node classes and Capacity. An entry the cluster definitely does
  not use (its integration or CRD absent, or nothing declared) is listed as "Not used on this
  cluster" instead; one with a finding, or whose use cannot be read, always shows. This is checked
  once per page load, for Scheduling, Lineage and Node classes only; the other entries always show.
- Passkeys moved from a dialog to System › Accounts and access, open to every user; the user menu
  goes there. The Accounts panel stays admin-only.
- Every old link (`#/screen` or `#/screen/tab`) still opens the same panel.

### Added — a FrameService type `objects`: one S3 bucket through an ObjectBucketClaim

- `spec.type: objects` asks for one Rook `ObjectBucketClaim` on `ceph-bucket`. Like `postgres`, the
  claim is data: never owned, never deleted by Hearthrack, adopted only by `adoptUID`, created only
  with `create: "true"` and never again once it served. The binding carries the claim's own keys.
  `claimName` names the claim when it differs from the FrameService, which the default binding Secret
  name requires: with both defaults the instance degrades with `BindingNameClash`.
  A claim seen Bound counts as served, `claimName` and `binding` are immutable, a claim is not
  created over an existing ConfigMap or Secret of its name, and incomplete claim data degrades.
  See docs/crd-reference.md. The bucket-claim code `postgres` used moved to a shared package.

### Added — a pinned model added beside the others is downloaded slowly, before it starts

- An added model (`parameters.placement: cpu`) may use an InferenceModel with `hfRevision` and
  `hfFile`: a Job fetches the files before its server is made or changed, at
  `parameters.downloadMiBps` (15 MiB/s by default), and checks their size and SHA-256. A failed
  download is tried again only on approval. See "Pinning a model's files" in docs/crd-reference.md.
- One download at a time writes an instance's volume. A failed one is kept in the new
  `status.rollout.failedDownload`, so deleting its Job does not try it again. The volume of a pinned
  added model has room for a second commit; an existing claim is only ever grown.
- `--cache-reuse` is admitted in `extraArgs`.
- Nothing changes for a model without `hfRevision`. For an adopted server, approving a download now
  first deletes its other unfinished one.

### Changed — authd says why it refused a sign-in

- A refused passkey sign-in or session cookie is logged (`Sign-in refused`, with the step and the
  reason), ten lines at once then one per second. It was at debug level, so nothing showed in production.

### Changed — GPU nodes come back from a reboot without compiling the driver

- `deploy/kubernetes/base/nvidiadriver-580.yaml` uses the precompiled driver images (branch 580), so a
  reboot needs neither a build nor an apt mirror. The image follows the running kernel: check that
  `driver:580-<kernel>-ubuntu24.04` exists before a kernel upgrade, and hold the kernel against automatic
  updates. The point release is no longer pinned to 580.178.04. **On an existing cluster the field
  is immutable**: delete the `gpu-580` NVIDIADriver and apply again, in a maintenance window, then reboot the node.
- Chart alert `FrameNodeGPUNotAdvertised`, with its runbook entry.
- `deploy/scripts/gpu-kernel-check.sh` and the runbook procedure to update a GPU node.
  `hpc-bootstrap.sh` now pins the GPU operator to v26.3.3.

### Added — decision models (Laya, Kev) in the inference provider

- `decision: true` on an InferenceModel: the instance is tried on `/v1/systemone`, which a decision
  model answers, and not on `/completion`, which it refuses (500, checked on llama.cpp b11382).
  Nothing changes for a model that does not set it. Needs llama.cpp b11382 or later: the image pinned
  by default (b11277) predates `/v1/systemone`, so the model names its own `image`.
  Sample: `config/samples/services_v1beta1_inferencemodel_laya.yaml`.

### Added — Strata: its load in the status of the FrameService (#242)

- `status.metrics` of a FrameService: GPU use and memory, requests queued and running, tokens per second,
  read by the manager from Strata's `/metrics` every 30 seconds (the key never leaves the manager), and the
  condition `MetricsAvailable` when it cannot. `Ready` is not affected. The console's Inference page reads it.

### Added — the PCI devices a machine's BMC lists

- `status.inventory.pciDevices[]` on a FrameMachine: `name`, `deviceType`, `vendorId`, `deviceId` (the PCI
  numbers as integers, as the BMC gives them: 4318 is 0x10DE, NVIDIA) and `path`. Read from the
  system's `PCIDevices`, so a GPU the BMC names generically (a "Video Controller") shows up; match it
  on the identifiers. A BMC without the collection leaves the list empty. Nothing changes for anything
  that does not read the field. Frame#247.

### Added — Strata: a limit on thinking

- `reasoningBudget` on a Strata model or instance, for the requests that do not set their own.
  Nothing changes for a model that does not set it.

### Added — Strata: several requests at once, MTP, and the image's own engine

- `parallel` on a Strata model or instance, up to 8, and `mtp`, `prefill` and `conversationCacheMiB`
  in its `strata` block. With any of them the engine of the pinned image runs, where Strata's own
  launcher downloads the newest. See "Several requests at once" in docs/crd-reference.md.
- Nothing changes for a Strata model that sets none of them, nor for llama.cpp.

### Added — model files pinned to a version

- `hfRevision` and `hfFile` on an InferenceModel: an adopted server loads that Hugging Face commit
  from its volume, so a restart no longer downloads whatever was published since. Another commit is
  fetched by a Job once approved, if there is room for it, then loaded on a second approval, with
  the usual return to what worked. See "Pinning a model's files" in docs/crd-reference.md.
- Nothing changes for a model that does not set them.

### Added — Strata, a second inference engine

- An InferenceModel with a `strata` block runs on Strata; every other one stays on llama.cpp,
  with the pods it had. See "Strata" in docs/crd-reference.md for switching, and back.
- The API key of an inference instance may be a Secret of yours, on which the manager needs only `get`.

### Added — a model beside those that serve

- Adding a model on the Inference screen makes an instance of its own, on the processor alone.
  It replaces another only as a choice of its own, which names it.
- `parameters.placement: cpu`: an instance with its own volume and name, no
  priority, and held at admission to what the node has left, in a namespace labelled
  `services.plume-labs.io/added-models=true`. See "Adding models" in docs/deployment.md.
- The manager may now read node and pod metrics, and, where an administrator binds
  `frame-manager-models`, create PersistentVolumeClaims.

### Added — a model manager on the Inference screen

- What each model takes of the card, the memory and the processor, against the machine's
  own readings, and the model servers as cards.
- Tuning of a model an inference FrameService runs, adopted ones included: the sliders'
  verdict is admission's own, and confirming approves that one change.
- Changing that model in three steps: from the catalog, or from a search of Hugging Face
  that the browser makes itself. An adopted llama.cpp instance only.
- Whisper and Piper servers on the Inference screen, with their state, restart and stop.
  A server that Helm or a controller manages shows its state, and why it has no button.

### Added — an inference FrameService returns to the settings that worked

- New settings that do not start, or do not answer a one-token request, within
  `parameters.startMinutes` are replaced by the last that did: once, by the controller,
  from `status.rollout`. Unset, it is 30 minutes, after a model's download at 2 MiB/s.
  The clock counts only while a manager watches, and pausing an adoption ends the trial.

### Added — an inference instance's own settings, and its estimate

- `parameters.parallel`, `threads`, `reasoningBudget` and `images` override the model's.
- A dry run of a FrameService or an InferenceModel answers with the sizing admission uses.

### Changed — only administrators choose what an inference instance runs

- **Breaking for operators:** writing an `InferenceModel`, and creating or changing the
  spec of a FrameService of type `inference`, now takes the right to update
  `inferencemodels`, which only `frame-admin` aggregates. Both choose an image, arguments
  and a file that the manager runs. Operators still restart, stop and start servers.
  The console's operators lose that right in `deploy/kubernetes/base/rbac.yaml`, which the
  chart does not hold: apply it along with the chart.

### Added — a FrameService can adopt a llama.cpp server that already runs

- `parameters.adopt` manages an existing Deployment by name without recreating it, and
  `paused`, or deleting the FrameService, hands it back running. Nothing changes the
  server until `parameters.acceptChanges` approves that change.
- `InferenceModel` gains `image`, `hfRepo`, `mmproj`, `imageMinTokens`, `specType`,
  `specDraftMax`, `batchSize`, `ubatchSize`, `threadsBatch` and `extraArgs`, whose flags
  the webhook holds to a list.
- An inference FrameService that does not adopt no longer writes a Deployment, Service or
  API-key Secret it did not make: `ForeignObject`. One pre-created, or orphaned by an
  earlier FrameService, must be deleted first.
- Adoption takes the Deployment's consent, the annotation
  `services.plume-labs.io/allow-adoption: "true"`, and never strips an API key, TLS or
  a narrower `--host` off a server.

### Added — text assistant covers the whole configuration

- installer: the text assistant now asks the keyboard layout first (switches the live
  console with `loadkeys`, and sets the installed system's layout, `Spec.Keyboard`) and
  takes up to four security-key credentials for the console login, like the page does.

### Added — guided installer on the ISO (hack/build-installer-iso.sh)

- hack: `build-installer-iso.sh` adds the assistant and a cloud-init seed to the Ubuntu
  live-server ISO (GRUB `autoinstall ds=nocloud\;s=/cdrom/server/`, BIOS and UEFI kept).
  `qemu-assistant-test.sh` proves, in QEMU, an install driven through the assistant in BIOS
  and UEFI; `qemu-console-test.sh` proves the text assistant typed on the keyboard (BIOS and UEFI).
- installer: text assistant (`--console /dev/tty8`) sharing the page's rules and its
  one-installation lock.

### Added — guided installer, first stage (assistant server)

- installer: `cmd/installer` and `internal/installer`, a local web assistant (loopback
  only, embedded page, standard library only) that detects the hardware (CPU AVX/AES-NI,
  memory, BIOS or UEFI, disks by `by-id`, ports), asks for name, role, disk(s), network
  and keys, shows what will be erased, and writes the autoinstall document that
  `internal/provision` renders. An erase needs the disk's serial retyped; a USB disk
  cannot be chosen. Spike S0 proved the document can be handed to a running live system.
- provision: `Spec.Role` records the node's role in `/etc/frame-node-role`.

### Added — YubiKey login on the local console (installer image)

- provision: `U2FKeys` in the build spec enables a FIDO2 key + PIN login on the
  console of the installed node (`libpam-u2f`, `/etc/Yubico/u2f_keys`, one line in
  `/etc/pam.d/login`). SSH and sudo are unchanged. `hack/enroll-yubikey.sh` enrols
  keys beforehand; `hack/build-iso.sh --u2f-keys FILE` puts them in the image.

### Added — USB installer image for machines without virtual media

- provision: `network.dhcp` in the build API's spec leaves the installed system's
  address to DHCP (refused by `Install`, which waits for SSH at a known address).
- hack: `build-iso.sh` builds an unattended installer image for one machine
  (BIOS or UEFI, one disk or a mirror, static or DHCP), `list-disks.sh` prints
  the `by-id` names and sizes it needs, `check-iso-secrets.sh` fails on a private
  key or join token in the image's GRUB files or its seed, and `qemu-iso-test.sh`
  installs the image in QEMU in both firmware modes. See `docs/install/`.

### Added — Updates screen (read-only)

- ui: Updates can list and prepare updates for other applications on the cluster
  (config `updates.apps`: name, namespace, steps, optional GitOps link), each in its
  own section; a namespace the console cannot read shows an error instead of
  blanking the screen. The target may be a version tag for these.

- ui: Settings gets an "Updates" card (GitOps repository link and update
  preparation steps). A site now turns the "Prepare an update" card on from the
  console, with no manifest change. The form checks the same rules the loader
  applies, so a value that would be ignored is flagged before saving.

- ui: the Updates screen gets a "Prepare an update" card. Given a target commit it
  fills in the steps your site runs (config `updates.prepareCommands`, with `{sha}`
  and `{current}`), the running images and a dated snapshot of what is in flight,
  and offers to copy it. It changes nothing and opens no pull request; the card is
  hidden until `updates.gitopsUrl` or `updates.prepareCommands` is set.

- ui: a new Updates screen under Administration shows the image version each
  component in `frame-system` runs, flags a mixed estate, and lists what an
  update would disturb right now (running jobs, node installs, Ceph disk
  replacements, unready components). It writes nothing; the latest published
  version is not read yet because no release exists.

### Added — console translation (English and French)

- ui: the console now has a translation layer (`src/i18n/`, no new dependency).
  English is the source language; French is the first translation. It opens in
  the saved choice, else the browser language, else English, and a switcher in
  the sidebar and on the sign-in screen changes it. First batch translated: the
  sign-in screen, the sidebar, screen titles and tabs, and Settings. Screens not
  listed yet still show English and move over screen by screen — see
  `docs/i18n.md`.

### Added — compute capacity in TOPS

- ui: the GPU screen and the Overview show peak compute (TOPS) per GPU and for
  the cluster, plus an upper-bound estimate of what is in use (peak ×
  utilisation). The figure is the vendor's INT8 tensor rating (dense) looked
  up by the DCGM model name, not a measurement; a model missing from the table
  shows "—" and is left out of the sums.

### Fixed — scrub request no longer written and retracted every tick (#101)

- agent: a read no scrub can start from (ZFS in `error` or `busy`, a capped
  pool list, no `ONLINE`/`DEGRADED` pool) is refused before the
  acknowledgement is written, so the Node is not patched twice every 30 s
  while the controller waits out its ten minutes.

### Fixed — ZFS scrub protocol hardening (#101)

- agent: the scrub request is acknowledged before `zpool scrub` runs, not
  after, so no `zpool scrub` runs for a request the controller already gave up on;
  if no pool could be started the acknowledgement is taken back. A request too
  old to take is logged once, not every 30 s.
- controller: a "scrub repaired … on <date>" line dated before the scrub's
  start is not taken as its end. Tests now pin the interval, timeout and
  lock boundaries.
- docs: the window bounds when a request is written (a scrub can start about
  twenty minutes after it closes); `timeZone: Local` is the container's zone;
  the `editor` role on `StorageHealthPolicy` decides heavy host I/O.

### Changed — console: React Compiler lint alerts cleared (#100)

- ui: the 21 `react-hooks` / `react-refresh` lint warnings are gone, with the
  behaviour kept: ages are judged against a `useNow` tick instead of
  `Date.now()` in render, drafts and dialogs reset while rendering instead of
  from an effect, `useLiveResource` no longer writes a ref during render, and
  `useIsMobile` reads the viewport synchronously (no first frame at desktop
  width on a phone). The screens to look at after the next Frame montée: Jobs,
  Storage Health, Network Links, Workloads, Inference, the Install dialog.

### Fixed — Terraform viewer role and Storage → Volumes reads (#108)

- deploy/terraform: the `cluster-control-viewer` ClusterRole was three rules
  long; it now carries every rule of `deploy/kubernetes/base/rbac.yaml` and the
  tier label. `test/manifests` compares the two in both directions, so the next
  rule added to the manifest cannot be forgotten in Terraform.
- rbac: the viewer tiers may read `cephfilesystems`, so a CephFS data pool's
  device class is read instead of listing every OSD.
- console: Storage → Volumes no longer marks a generic ephemeral volume's claim
  (`<pod>-<volume>`) "unused", and says so when the API refuses the
  CephBlockPool, CephFilesystem or VolumeAttachment list instead of reading the
  refusal as "pool not declared". A pool pinned to a non-default CRUSH root is
  still not modelled (the CRUSH rule shown comes from the mgr).

### Added — scrub plan blockage signal

- storage: the ZFS scrub plan now emits a `ScrubWaiting` warning event on the
  policy, while the start window is open, naming the node that holds every
  other node back with no scrub of Frame's own in flight (failing ZFS read,
  unsettled failure, or a scan shown by a stale read). Until now it stopped
  without a word (#101, point 2).

### Fixed — installer route guard

- provision: with a declared bond or VLAN, the late-command that writes the
  installed netplan now first checks that the installer's route to the gateway
  leaves by the top link (the VLAN, or the bond alone) and refuses otherwise,
  as the undeclared case already did. A bond or VLAN that did not come up used
  to leave an installed machine nobody could reach (#103, point 2). Still to
  observe on a real R730 (#103, point 4).

### Fixed — installer MAC guard

- provision: the install-time MAC guard now checks the port's permanent
  address (`ip -o link` permaddr), the one netplan matches on, instead of the
  address the kernel shows now. A firmware-imposed virtual MAC (iDRAC I/O
  identity, NPAR) used to pass the guard, wipe the disks, and leave a machine
  netplan found no member on (#103, point 1). Without `ip` it falls back to
  the current address.

### Fixed — console and BMC inventory

- authd: the session is now sliding. Each token refresh re-seals the
  `frame_session` cookie for a full `SessionTTL` (12 h), so an active user is
  no longer cut off at a fixed time; an idle one still lapses after 12 h.
- Login: a passkey prompt that timed out or was closed now says so instead of
  resetting silently; refused sign-ins are logged at debug level to diagnose
  the first-attempt failure with a YubiKey.
- redfish: BMCs without an HPE SmartStorage tree (the R320's iDRAC) now list
  their drives from the standard `Systems/{id}/Storage` tree.

### Fixed — Storage → Replace OSD (lived on 14-15/11)

- The replacement stops `rook-ceph-operator` (and waits for its pod to be
  gone) before it stops the OSD, and restarts it only after the CephCluster
  patch: Rook had brought a purged OSD back (osd.5) by reading the old
  disk's BlueStore label. A pause or cancel after the purge leaves it at 0
  and says how to restart it.
- The agent's wipe zeroes 1 MiB at 1, 10, 100 and 1000 GiB and 100 MiB at
  the tail, not only the first 100 MiB, then reads 4 KiB at 0, 1, 10, 100
  and 1000 GiB and refuses to report success if a `bluestore block device`
  label is left (a disk was recognised as osd.6).
- An OSD that is already out can be replaced: it is not counted among the
  OSDs that must be up and in, is not marked out again, and a cancel leaves
  it out.
- The replacement says plainly when the operator account was never created
  (Secret `frame-ceph-operator`), and `hack/ceph-operator-account.sh` creates
  the dashboard account and the Secret.

### Added — Storage → Ceph actions

- `FrameCephAction`: one reversible Ceph gesture per object — mark an OSD in
  or out, restart it, scrub or deep-scrub it, or set `noout`,
  `norebalance`, `nobackfill`, `norecover`, `noscrub` or `nodeep-scrub` for
  5 min to 24 h (unset by the manager at the end, or on release; a flag set
  by hand before is left set). Out and restart are refused unless every PG
  is active+clean and every OSD up and in, no blocking flag (`noup`,
  `norecover`, `nobackfill`, `norebalance`, `pause*`) is set and no other
  out or restart is under way or ended less than 10 minutes ago. While an
  OSD replacement runs, only scrubs go out. Each gesture is sent once.
  Deleting an action that holds a flag unsets it first (finalizer).
  Admin tier writes, viewer reads; a banner shows active flags on the Ceph
  screens, in red once one is overdue. docs/ceph-actions.md.
- `spec` is now required on `FrameCephAction` and `FrameOSDReplacement`: a
  null spec skipped their validation rules.

### Added — Storage → Replace OSD

- `FrameOSDReplacement` replaces one OSD's disk end to end, one OSD at a
  time: checks (health, PGs, flags, ok-to-stop, the retyped serial, every
  OSD of the host declared), drain, safe-to-destroy, approval 1 (old serial
  retyped), purge sent once, swap, exactly one new free disk, approval 2
  (new serial retyped), wipe by the node's agent, JSON patch test+replace of
  that one CephCluster entry, new OSD, backfill. Refusals pause with their
  reason; resume and cancel from the console. See docs/osd-replacement.md.
- Ceph is written through a second dashboard account held by the manager
  only (`frame-ceph-operator`), with a fixed list of routes. The console's
  read account is unchanged.
- The agent can wipe a new disk on request, after its own checks, once per
  request. Disks now report their logical sector size (`logicalSectorBytes`).

### Added — Storage → Volumes: which workload writes where

- A read-only tab lists every PersistentVolumeClaim with the workload and
  nodes using it, its fill from `kubelet_volume_stats`, its StorageClass and
  the physical path every write takes: Ceph pool → CRUSH rule → OSDs → disks
  → hosts, or the local disk of the node for local-path volumes. Each row
  shows the slowest OSD's commit latency now and the worst 5 minutes of the
  last 24 h.
- A banner names an OSD that takes part in every write of a pool (the only
  OSD of a host when the pool has as many hosts as copies) once it commits
  slower than 50 ms. Volumes at 85 % and 95 % are flagged here and on the
  Overview.
- The viewer tier gains `get`/`list` on PVCs, PVs, StorageClasses and
  VolumeAttachments; no tier may write them (pinned by a manifest test).

### Added — bond and VLAN declared at installation

- `FrameInstall.spec.network.bond` (LACP over 2 to 8 ports named by MAC) and
  `spec.network.vlan` (id, on the bond or on a port named by MAC) are rendered
  into the netplan of both the installer and the installed system, and read
  back by the tests. A declared MAC missing from the machine stops the install
  before any disk is touched. The console's install dialog asks for them.

### Added — planned ZFS scrubs, one node at a time

- `StorageHealthPolicy.spec.scrub` (node selector, interval in days, start
  window in a time zone) has Frame scrub the selected nodes' ZFS pools instead
  of the distribution's cron. One node scrubs at a time cluster-wide: nothing
  starts while any pool reports a scrub or resilver in progress.
- The node agent runs `zpool scrub <pool>` on the pools it reads itself, on a
  request timestamp the new `zfsscrub` controller writes on the Node; the
  result is the existing `ScrubErrors` check. See docs/storage.md.

### Added — a refused BMC connection has its own reason

- `FrameMachine` `Reachable=False` now says `ConnectionRefused` when the
  Redfish port refuses the TCP connection (BMC web service down, management
  port disabled, BMC mid-reset, or a firewall that rejects), instead of
  folding it into `ProbeFailed` with the responses Frame could not read.

### Added — Overview reports storage, network and service problems

- Needs attention now lists every failing storage check (degraded mirror, scrub
  errors, ZFS capacity, SSD wear) and network check (degraded bond, low link
  speed, saturated link, rising errors), one row per check naming the machines,
  linking to Storage › Health or Network › Links.
- A cache or database FrameService that is not Ready is listed too; a queue
  that lost its volume (`InstanceLost`) is destructive, anything else a warning.

### Changed — console navigation

- A new **Services** group holds what a workload binds to: Inference (moved
  from Tuning), Databases and Caches & Queues (both moved off Storage's tabs).
- Storage keeps where bytes land: Ceph, Entries, Disks, Health, and the Burst
  Buffer (the NVMe scratch tier, moved from Node Tuning).
- Node Tuning (MPS, PTP, KSM) moves into Compute; the Tuning group is gone.
- Tabs say what they show: Storage › Ceph, Network › Throughput.
- Operations keeps Capacity and Security; Tasks, Accounts and Settings move to
  a new **Administration** group.
- Placement becomes a tab of Nodes instead of a one-tab screen.
- Inference drops its Speculative and Pipeline PP tabs, which only said that
  Frame does not set those up.

### Added — `cache` FrameService provider

- `spec.type: cache` runs one Valkey server. `profile: cache` evicts with LRU and
  persists nothing; `profile: queue` keeps an AOF on a volume and never evicts,
  for BullMQ. The binding Secret carries `host`, `port`, `password` and `url`.
- Frame runs it as a single-replica StatefulSet rather than through an operator;
  the reasons are in `docs/superpowers/specs/2026-11-07-frameservice-cache-valkey-design.md`.
  There is no automatic failover.
- The manager gains `get`, `list`, `watch`, `create`, `update` on `statefulsets`
  and `patch` on `persistentvolumeclaims`, with no `delete` on either: a queue's
  volume survives its FrameService whatever `deletionPolicy` says.
- A queue whose volume is replaced degrades with `InstanceLost`, until
  `restoredVolumeUID` names the new one.
- The console gains Storage → Caches, with `maxMemory` and `volumeSize` editable.

### Added — link load and bottlenecks

- The agent works out each link's traffic from the kernel's counters over a sliding
  window, into `status.network`: rates, utilisation against the speed, a 15-minute
  peak, errors and drops a minute. Files only, no new command.
- `LinkSaturated` and `LinkErrorsRising`, with `linkSaturatedPercent` (80) and
  `linkErrorsPerMinute` (1) in NetworkHealthPolicy. A link that gives no speed makes
  the first `Unknown`.
- The manager publishes `frame_link_utilization_percent`,
  `frame_link_bytes_per_second` and `frame_link_errors_per_minute`.
- The console gains Network → Bottlenecks: links by peak, and the pods moving the
  most from Prometheus. It measures: no bandwidth limit is set anywhere.

### Added — `InferenceModel`: the inference catalog leaves the code

- The cluster-scoped `InferenceModel` replaces the three models compiled into the
  `inference` provider. It holds the sizing figures and llama.cpp's options:
  `contextLength`, `parallel`, `kvCacheType`, `cpuMoELayers`, `threads`,
  `reasoningBudget`.
  `spec.parameters.model` of a FrameService names one.
- The manager writes the three defaults into a cluster with no model at all, and
  any default an instance names into one that lacks it. They set no option, which
  adds no flag, so an instance keeps its arguments and sizing.
- The llama.cpp image is pinned to `server-cuda-b11277`, by digest: the tag it used
  moves, and an older build refuses flags a model can set. This changes the pod
  template, so upgrading restarts every inference instance once.
- Editing a model's flags or resources restarts the instances serving it within
  ten minutes.
  Deleting one an instance serves is refused.
- Inference Deployments move to the `Recreate` strategy: on one card the surge pod
  waited for the GPU forever while the instance read Ready on its old settings.
  Readiness now waits for the rollout, and a pod that fits no node reports
  `Unschedulable`. A healthy pod is not restarted by the move, though its instance
  reads `RolloutInProgress` for a moment; a rollout already stuck goes through.
- A FrameService refused for its size is now retried every two minutes, because
  the catalog can move under it.
- The manager gains `get`, `list`, `create` on `inferencemodels`.
- The console gains Inference → Models: add, edit, delete.

### Added — SMART reading of solid-state disks

- The agent reads wear and health from SSD and NVMe disks with `smartctl`, every
  six hours and when it starts, into `status.storage.observed[].smart`.
  `DiskWearHigh` uses it where the BMC gives no figure, and a failing
  self-assessment raises `StorageDegraded`. A read that fails or gives no
  self-assessment makes `StorageDegraded` `Unknown`.
  Options are fixed at compile time and no self-test is ever started; see
  SECURITY.md. The agent image now carries smartmontools, and the agent mounts
  the host's `/dev`: its own copy goes stale when a disk is swapped.

### Added — link health

- The node agent reports each physical port (state, speed, duplex, MTU, error
  and drop counters) and each bond (mode, members, LACP aggregator and partner)
  in `FrameMachine.status.network`, read from sysfs alone: no new command.
- New conditions and alerts `NetworkDegraded` (bond down, member out or outside
  the LACP aggregator, required link down or absent) and `LinkSpeedLow`, under
  the same rule as storage: only a read that mentions a device changes anything.
- New cluster-scoped singleton `NetworkHealthPolicy` (`default`): a minimum speed,
  1000 Mb/s unless set, and named links with their speed and bond members.
- Network → Links tab in the console.

### Added — `postgres` FrameService provider

- `spec.type: postgres` creates a Zalando postgres-operator cluster with its
  WAL-G archive when told to, or adopts an existing one by UID without moving
  its spec. A cluster is never recreated, parameters that disagree with the live cluster
  write nothing, and `deletionPolicy` never reaches the data.
- The manager gains `get`, `create`, `patch` on `postgresqls` and
  `objectbucketclaims`, and no `delete`.
- Storage → Databases tab in the console: state and the settings that can move
  (instances, volume size, nodes), traced by FrameTask. Console tiers read
  FrameServices, and the operator tier may patch them.

### Added — storage health alerts

- The FrameMachine controller now judges what the agent and the BMC report:
  four conditions (`StorageDegraded`, `ScrubErrors`, `StorageCapacityHigh`,
  `DiskWearHigh`) and one FrameAlert per device, delivered by the existing
  relay to every subscription whose filter takes them. A stack in `error` or
  `busy`, a silent agent or a stale inventory neither raises nor clears
  anything: an open alert stays, otherwise the condition is `Unknown`. A device
  missing from a read keeps its alert too, until it reads healthy or an admin
  declares it removed on purpose (`spec.alertRelease`), which sends subscribers
  a real resolution.
- New cluster-scoped singleton `StorageHealthPolicy` (`default`) holds the
  thresholds, 80 % for ZFS capacity and SSD wear unless set, with the three
  RBAC tiers. **Upgrade:** the CRD and the manager's role ship with the chart;
  without either, the controller logs an error each pass and writes no storage
  condition. The probe and power actions are unaffected.
- Storage → Health tab in the console: state per machine and per mirror,
  threshold editing traced by FrameTask.

### Security — dependencies and base image

- Go 1.26.10 (`go.mod`), `golang.org/x/net` 0.62.0, `google.golang.org/grpc`
  1.83.2, `go-jose/v4` 4.1.6 and OpenTelemetry 1.45.0 clear the findings
  `make vuln` and the image scan blocked on (GO-2026-6505, -6599 to -6617,
  -6809; CVE-2026-78661, -78669, -84445, -116587).
- The UI image moves to the 2026-11-06 rebuild of `nginx:1.31.8-alpine`
  (brotli-libs 1.2.1-r0, CVE-2026-111497).

### Fixed — CI

- The chart's manager memory (limit 512Mi, request 128Mi) matches
  `config/manager/manager.yaml` again, which `make helm-parity` refused. A
  chart install kept the 128Mi limit that OOMKills the manager on a cluster
  with thousands of FrameAlerts.
- The kind integration job deploys what the UI pod needs today: the uiproxy
  image, authd's Service and a throwaway `frame-auth-tls` CA.
- The e2e inference spec binds `frame-manager-secret-writer` in its
  namespace, the grant `docs/deployment.md` asks of an operator.
### Fixed — Redfish inventory on iDRAC 7

- `MemorySummary.TotalSystemMemoryGiB` is decoded as a number and rounded.
  iDRAC 7 (firmware 2.65) reports a fraction such as `59.6046720`; the integer
  field made the whole system document fail to decode, so the FrameMachine
  stayed `Reachable=False`. No migration: `status` keeps its integer field.

### Removed — authd password sign-in (breaking)

- `POST /auth/login/password` is no longer served: it answers the same 404
  as a path authd never had. Nothing ever wrote `status.passwordHash`, so no
  account could sign in with it, and a password alone would have been the
  console's one single-factor door. It comes back only with a second factor
  (TOTP), as will any "set a password" route
  (`TestPasswordLoginIsNotServed`). The console's login screen is
  passkey-only and `loginWithPassword` is gone from `src/lib/auth.ts`. The
  `passwordAuth` field and `status.passwordHash` stay in the CRD and grant
  nothing.
- `DELETE /auth/credentials/{id}` now refuses to remove an account's last
  key whatever `passwordAuth` says (it used to allow it for
  `passwordAuth: enabled`), and its 409 text no longer mentions a password.

### Added — WebAuthn user verification setting for authd

- `WEBAUTHN_USER_VERIFICATION` (`log` | `required`, default `log`, set
  explicitly in `deploy/kubernetes/authd/deployment.yaml`). `log` keeps
  passkey ceremonies as they were (UV preferred: a key without a PIN still
  works) and logs `Signed in with passkey` with `userVerified=` on every
  sign-in. `required` asks for user verification at login and enrolment and
  refuses any assertion or attestation without it. An unknown value stops
  authd at start-up. **Upgrade note:** nothing changes until you set
  `required`; before that, check the log for `userVerified=false` and give
  those keys a PIN. docs/api.md, "Authentication", has the procedure. The
  switch does not end sessions already open (up to 12 hours), and the
  same section covers going back to `log` if `required` locks someone out.

### Known issue — synced passkeys cannot sign in

- authd does not store a credential's backup-eligible (BE) flag, and
  go-webauthn 0.17.4 refuses an assertion whose BE flag differs from the
  stored credential's. Synced passkeys (iCloud Keychain, Google Password
  Manager) set it: they enrol, then fail every sign-in. Use hardware
  security keys, with a PIN if you plan to switch
  `WEBAUTHN_USER_VERIFICATION` to `required`.

### Changed — Go module path (breaking for importers)

- The Go module is now `github.com/Plume-Labs/frame` (was the module path of
  the maintainer's former personal repository, which did not resolve to this
  repository).
  Every package path changes with it, including the API types
  (`github.com/Plume-Labs/frame/api/frame/v1beta1`, …) and the kubebuilder
  `PROJECT` file. Container images, CRDs, the chart and the on-cluster API
  group are unchanged. **Upgrade note:** code that imports Frame packages
  must replace the prefix. With `OLD` set to the Frame module path your
  `go.mod` currently requires:
  `go mod edit -droprequire "$OLD" && go get github.com/Plume-Labs/frame@<version>`
  then `find . -name '*.go' -exec sed -i "s#$OLD#github.com/Plume-Labs/frame#g" {} +`
  and `gofmt -w`.

### Changed — frame-provisiond's media listener closed by default

- The `frame-provisiond-media` Service is now **`ClusterIP`** in
  `config/provisiond` (so `config/default` and
  `config/overlays/production`) and in the chart. It was a `NodePort` fixed
  at 30581, which opened that port on every node of every cluster that
  installed Frame, provisioning or not. Exposing it is now an explicit
  choice, with the port the operator picks:
  - chart: `provisiond.media.service.type` (`ClusterIP` | `NodePort` |
    `LoadBalancer`), `.nodePort`, `.externalTrafficPolicy` (`Local`
    recommended, so a NetworkPolicy can admit the BMC network by source
    address), `.loadBalancerSourceRanges`;
  - kustomize: a commented example patch in
    `config/overlays/production/kustomization.yaml`.
  docs/deployment.md, "Exposing the media listener", covers the choice,
  restricting it to the BMCs' network, and what is exposed (plain HTTP,
  per-image tokens in the URL).
- A `FrameInstall` on a cluster whose media listener is not configured
  (unset media URL, or the shipped `.invalid` placeholder) still fails at
  once in `Pending`, before the BMC is touched, and its message now says to
  expose `frame-provisiond-media` and set the URL. The manager also logs it
  at start-up when the flag holds the placeholder.

**Upgrade note — if BMCs reached the media listener on NodePort 30581.**
Upgrading closes it: every `FrameInstall` would then wait for media its BMC
cannot fetch until the `MediaAttached` deadline. Open it explicitly before
or with the upgrade:

- Helm: `--set provisiond.media.service.type=NodePort
  --set provisiond.media.service.nodePort=30581` (your media URL keeps
  working unchanged). The chart key `provisiond.media.nodePort` is
  **removed**: a values file still setting it fails the render with this
  migration in the message — and so does every `--reuse-values` upgrade
  from the previous chart, whose own defaults carried the key: upgrade with
  `--reset-then-reuse-values --set provisiond.media.nodePort=null` (with
  `--reuse-values`, the null is dropped if you had set the key yourself). A plain `helm upgrade` with neither flag
  nor values file (this chart's defaults plus the values you had set) closes
  the port without failing, unless you had set the old key yourself.
- Kustomize: add the example patch from
  `config/overlays/production/kustomization.yaml` to your overlay, with
  `nodePort: 30581`.

Consider choosing a different port while you are at it: 30581 was the same
on every Frame install, so a second Frame cluster on the same management
network (or anything else holding 30581) collided with it — the risk the
audit of the site-independent install flagged. A new port means updating
the media URL (`provisiond.media.url`, or the manager's
`--provisiond-media-url` and provisiond's `MEDIA_URL`) to match.
See docs/upgrading.md, "2026-10-20 — frame-provisiond's media listener
closed by default".

### Changed

- **Installation independent of any one site.** `config/overlays/production`
  is now a generic recommended install: it **keeps frame-provisiond**
  (previously deleted from the render) and documents leaving it out as an
  option (the three delete patches, commented out in its
  `kustomization.yaml`). Its comments, `secret-access.yaml`, the Makefile,
  the samples, the UI's "not enabled" panels, the `--inference-gpu-memory-mib`
  help text, the docs and the deploy scripts no longer describe one
  maintainer cluster or its hardware as if it were yours.
  **Upgrade note:** `make deploy-production` and `make diff-production` now
  require `IMG_PROVISIOND=<registry>/frame-provisiond:<tag>` (no `:latest`),
  and on a cluster that used this overlay they now create the
  `frame-provisiond` Deployment and Services (both `ClusterIP`: the media
  listener is closed by default, see below). Run `make diff-production`
  first; to keep the previous
  behaviour, uncomment the delete patches in your copy of the overlay.
  `hack/render-overlay.sh` takes the provisiond image as an optional third
  argument.
- The manager's `--inference-gpu-memory-mib` (default `7680`, an 8 GB-class
  card) is now set explicitly in `config/manager/manager.yaml` and exposed
  in the chart as `inference.gpuMemoryMiB`, and documented in
  `docs/deployment.md`. Set it to your GPUs' usable memory; the rendered
  default is unchanged.
- `deploy/scripts/inference-up.sh` states that its defaults are examples
  tuned on one 8 GB Pascal node, each overridden by its environment
  variable.
- The `Installing` phase budget of `FrameInstall` and `frame bootstrap` is
  now **90 minutes** (was a provisional 45). The first install timed on
  hardware took 55 minutes from the live system to the installed one, plus
  a POST on each side. `frame bootstrap`'s `installTimeout` still overrides
  it. **Upgrade note:** a silent installer is now waited for up to 90 minutes
  before the install is marked `Failed`; the `InstallerResponding` condition
  still reports it early.

### Added

- `deploy/scripts/inference-up.sh`: `LLAMACPP_EXTRA_ARGS`,
  `LLAMACPP_REASONING_BUDGET_MESSAGE`, `LLAMACPP_IMAGE` and
  `INFER_RENDER_ONLY`, so a site keeps its hardware tuning in its own env
  file and can diff a run before applying it. Unset, the output is unchanged.

### Documentation

- `docs/storage.md`: disk serials behind a RAID controller in HBA mode
  (udev reports the WWN; lsblk and Frame's agent still report the serial).

### Removed — configuration of the maintainers' own site

Frame shipped values that described the cluster it was developed on: its
registry, node addresses and names, ingress hostname, application namespaces
and Argo CD application. None of it belongs to the project. It is removed or
replaced by neutral defaults and documented variables; every feature stays
configurable.

- `deploy/kubernetes/pod-security/namespaces.yaml` and
  `deploy/kubernetes/base/rbac-workload-operator.yaml` no longer declare the
  five application namespaces of that site or their RoleBindings. Frame ships
  `default` and `inference` only.
- That site's Argo CD application (under `deploy/gitops/argocd/applications/`),
  `deploy/scripts/test-cluster-up.sh` (its full-stack bring-up) and an empty
  kubeconfig stub under `.test-cluster/` are removed.
- The sample alert rules and alert subscription of
  `deploy/samples/test-cluster/`, named after that site, become
  `example-alerts.yaml` and `frame-alert-subscription-example.yaml`, both
  written for a placeholder application (`my-app`).

### Changed — neutral defaults

- **Console** — the sandbox-pods integration is now
  `integrations.sandboxPods`, default selector `app=sandbox` (1.0 stored it
  under a key and a default selector named after the maintainers' former
  downstream application). The 1.0 key is **no longer read**: see the
  upgrade note below. The Jobs screen's panel is "Sandbox jobs (pods)".
- **Console** — new runtime setting `workloads.extraOperableNamespaces`
  (Settings → Workloads): namespaces, beyond `default` and `inference`, where
  restart, scale and the manifest editor are offered. The compiled list no
  longer names any site's namespaces.
- **authd** (`deploy/kubernetes/authd`): the kustomization no longer pins a
  registry and tag (set them with `make set-image-authd` or in your overlay),
  and `frame-auth-ca` is now issued by a namespaced self-signed `Issuer`
  shipped in the same target (`frame-auth-selfsigned`) instead of a
  `ClusterIssuer` named after one site.
- **Containment** (`deploy/kubernetes/containment/networkpolicy-cluster-control.yaml`):
  node IPs are example values from RFC 5737 (`192.0.2.0/24`) and node names
  are `node-cp`/`node-w1`/`node-w2`; the header says to patch them.
- **Workflow templates** — the inference and training DAG templates, named
  after that site in 1.0, are renamed `inference-dag` / `training-dag` (files
  and `WorkflowTemplate` names), and the FrameJob webhook's known pipelines
  follow.
- **Samples and scripts** — example tenant names use `acme`, storage objects
  `frame-*` (`frame-s3`, `frame-store`…), documentation addresses
  `192.0.2.0/24`, hostnames `example.com`. Scripts no longer default to a
  maintainer's kubeconfig or registry: `node-systemctl.sh`,
  `node-tuning-install.sh` and `traefik-timeouts-up.sh` require `KUBECONFIG`;
  `node-tuning-install.sh` requires `REGISTRY`; `backup-up.sh` requires
  `BACKUP_NAMESPACES` and takes `BACKUP_S3_URL` (schedule renamed `daily`);
  `security-up.sh` takes an optional `INSECURE_REGISTRY`;
  the HPC bootstrap script, named after that site in 1.0, is renamed
  `hpc-bootstrap.sh`.
- **Test fixtures** — the captured iLO 4 responses
  (`internal/redfish/testdata/ilo4-real`) keep their shape, but serial
  numbers, MAC addresses, UUIDs, hostnames, IP addresses and the licence-key
  suffix are replaced by fictitious values (see its `PROVENANCE.md`).

### Upgrade notes — if you relied on those values

- **Application namespaces — read before syncing.** If you deployed
  `deploy/kubernetes/overlays/production` (or `base`) and the five
  application Namespaces it declared in 1.0 exist on your cluster, they were rendered by Frame and are now
  absent from its render. **A GitOps sync with pruning deletes a Namespace
  that left the render, and everything in it**, unless the live object
  carries `argocd.argoproj.io/sync-options: Prune=false`. Before syncing this
  version: add to your own overlay the Namespaces you keep (same Pod Security
  labels) and the two RoleBindings `rbac-workload-operator.yaml` gives
  `default`, re-pointed at each; render your overlay and diff it against the
  live cluster; then list the namespaces in Settings → Workloads so the
  console offers restart, scale and the editor there. See
  docs/deployment.md, "Turning Pod Security on".
- **Sandbox pods.** The console no longer reads the 1.0 key of the
  sandbox-pods integration. If you saved the Settings screen under 1.0, your
  `config.json` (ConfigMap read by the console) holds the selector under
  `integrations.<1.0 key>`: rename that key to `sandboxPods`, or set the
  selector again in Settings → Integrations → "Jobs (sandbox pods)" and save.
  If you never saved the Settings screen and your sandbox pods still carry
  the 1.0 default label, set the selector there too: the default is now
  `app=sandbox`. Until then the Jobs screen's sandbox panel is empty; nothing
  else is affected.
- **authd issuer.** On a cluster where `frame-auth-ca` already exists, keep
  your issuer: patch `issuerRef` of the `frame-auth-ca` Certificate back to
  it in your overlay. Switching issuers re-issues the CA, and an apiserver
  started with `--oidc-ca-file` then distrusts authd until the file is
  redistributed.
- **Pipelines.** FrameJobs naming the 1.0 template names keep working
  against WorkflowTemplates of those names you already have; the webhook only warns that the pipeline is not one Frame
  ships. New jobs should use `inference-dag` / `training-dag`.
- **Containment.** Do not apply the shipped NetworkPolicy as is: patch the
  node addresses first (docs/runbook.md, pre-flight).

## [1.0.0] - 2026-09-24

First tagged release. V1 is a narrowing release: a frozen API, live status,
a packaged operator and a reviewed security posture — see
[docs/roadmap.md](docs/roadmap.md), "The V1 path", for the phases and their
exit criteria, and "Known limitations" below for what V1 does not do.

### API

- `frame.plume-labs.io` and `services.plume-labs.io` are frozen at
  **`v1beta1`**, which is the storage version and conversion hub in both
  groups. `v1alpha1` stays served and deprecated on the eight kinds that
  predate the freeze, with a per-kind deprecation warning naming what changed.
- Conversion webhook `v1alpha1` <-> `v1beta1`, tested at three layers: a fuzzed
  round-trip per kind, envtest specs writing at one version and reading at the
  other, and a Kind e2e spec through a real apiserver with a
  cert-manager-injected CA. `hack/migrate-storage-version.sh` migrates stored
  objects and narrows `status.storedVersions`.
- Written deprecation and migration policy in
  [docs/upgrading.md](docs/upgrading.md): `v1alpha1` is served for at least
  two minor chart releases after the one that introduced `v1beta1`.
- CEL / kubebuilder validation, printer columns, defaults and
  `status.observedGeneration` on every frozen kind; speculative fields
  removed before the freeze (`status.phase`, `FrameJob.spec.namespace`,
  `TalosSecretReference.namespace`, the FrameJob GPU/`serviceClass: LOW`
  constraint).
- Viewer/editor/admin RBAC tier `ClusterRole`s per kind, with explicit verb
  lists instead of `*`.
- Kinds added after the freeze, `v1beta1`-only: `NodeTuning`, `FrameTask`,
  `FrameMachine`, `FrameInstall`, `FrameStorage`, `FrameDiskClaim`,
  `FrameAlert`, `FrameAlertSubscription`.

### Real-time status

- The UI and SDK read Kubernetes watch streams straight off the apiserver
  (`src/lib/k8s-watch.ts`), with re-list on `resourceVersion` expiry,
  reconnect with backoff, and an interval fallback only when a watch cannot be
  established. Twenty-two views converted; intervals remain only for metrics
  and proxied third parties.
- The cluster simulation is gone from the default path: no fake nodes, no
  simulated MTBF or checkpoint feed.

### Packaging

- Versioned Helm chart `charts/frame` (`version`/`appVersion` 1.0.0) for the
  operator, provisiond and their CRDs, RBAC, webhooks and cert-manager
  resources. CRDs render from `templates/` so they upgrade with the chart and
  carry `helm.sh/resource-policy: keep`. Object names match
  `kustomize build config/default` exactly, so an existing kustomize install
  can be adopted with `helm install --take-ownership`;
  `hack/helm-parity.sh` guards that parity by name and by content.
- The UI and authd still deploy from the kustomize manifests under
  `deploy/kubernetes/`.

### Service catalog

- `FrameService` (`services.plume-labs.io`) with one provider, **inference**:
  a llama.cpp server declared as a resource, admitted only if it fits the
  card, scheduled through a `serviceClass` -> `PriorityClass` mapping shared
  with `FrameJob`, and bound through `status.binding` (a same-namespace
  credentials `Secret` plus a credential-free endpoint), projected into other
  namespaces only on request (`spec.binding.projectTo`).

### Security

- Containment of the 2026-08-09 security review: the UI's shared
  ServiceAccount path and its `kubectl proxy` sidecar are gone, baseline Pod
  Security is enforced on the application namespaces, and an admission
  webhook refuses any write of `FrameUser.status.passwordHash` outside the
  status subresource, at either API version.
- Five images scanned by Trivy in CI with a gate on fixed CRITICAL/HIGH
  findings; SBOM and provenance attached to the pushed image.
- Private vulnerability reporting channel in [SECURITY.md](SECURITY.md).
- Falco exception for the GPU stack Frame deploys (nvidia-mps, GPU operator
  driver build) in
  `deploy/samples/test-cluster/falco-gpu-exceptions-values.yaml`, matched on
  `k8smeta.ns.name` because `k8s.ns.name` stays empty on GPU nodes.

### Per-user identity

- authd: Argon2id passwords, an ES256 OIDC issuer with JWKS, usernameless
  WebAuthn passkeys, invitations that die at first enrolment, key listing and
  revocation, disabling a `FrameUser` without losing its keys, and a
  last-admin guard.
- `frame-uiproxy` sidecar: validates authd's token against its JWKS, strips
  caller-supplied impersonation headers and forwards every request to the
  apiserver impersonating the signed-in `FrameUser`, so RBAC tiers are
  enforced per person through `frame:` groups.

### FrameTask

- Every write made through the UI — including the refused ones and shell
  sessions, never a dry run — is recorded as a `FrameTask`, with the
  subresource, so an exec is not mistaken for a pod create. A Tasks view
  lists them.

### Also in this release

- Hardware and provisioning: `FrameMachine` over a hand-written Redfish client,
  `FrameInstall` driving a Debian netinst remastered per machine by
  `frame-provisiond`, disk inventory joined between the BMC and the node agent.
- Storage: `FrameStorage` creates or adopts a StorageClass and never deletes a
  PVC.
- Alerting: an Alertmanager receiver writing `FrameAlert`s and a relay to
  `FrameAlertSubscription`s with retries and purge.
- `NodeTuning` and its node agent for node-local kernel and service settings.

### Known limitations

- **FrameTask audit is purged after 7 days** (`TASK_RETENTION`, default
  `168h`, in `frame-uiproxy`). It is an operational trail, not a durable audit
  log.
- **Single site.** Frame manages one local cluster; `zones` and `racks` are
  failure-domain labels within it. Multi-site federation is V2.
- **No multi-team tenancy.** RBAC tiers are per kind and per person, but there
  is no team or tenant boundary: `FrameJob.spec.namespace` was removed rather
  than gated on a SubjectAccessReview, and nothing partitions resources
  between teams.
- **Pascal GPUs run llama.cpp only.** The inference provider targets
  llama.cpp; vLLM and KubeAI do not run on `sm_6.1` (Tesla P4), and
  `deploy/caching/vllm-rdma-kvcache.yaml` cannot run on that hardware.
- `get frameusers` still returns password hashes: moving the hash to `status`
  protects writes, not reads.
- The chart has no default operator image (`image.repository` is required)
  and requires `provisiond.media.url` when provisiond is enabled.
- `TalosMachineConfig` and `TalosUpgrade` remain frozen and reconciled but
  drive a mechanism the estate no longer runs since the move to Debian nodes;
  nothing upgrades a Debian node's OS yet.
- The Kind e2e suite covers the eight original controllers; `FrameMachine`,
  `FrameInstall`, `FrameStorage`, `FrameDiskClaim` and the alert relay are
  covered by envtest only.

[1.0.0]: https://github.com/Plume-Labs/frame/releases/tag/v1.0.0
