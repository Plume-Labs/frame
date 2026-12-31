# Installing a Hearthrack node from a USB key

For a machine with no virtual media (older BMCs, no BMC): you build one
unattended Ubuntu Server 24.04 installer image for that machine, burn it on a USB
key, boot from it, and the machine installs itself and comes up on SSH. Nothing
is typed on the machine. This is the same installer `hearthrack bootstrap` and the
`HearthInstall` controller use (`internal/provision`); only the delivery differs.

What the image contains: the stock Ubuntu live-server ISO, byte for byte, plus
two edited GRUB files that tell the installer to run unattended and where to
fetch its seed. The seed (disk, network, hostname, your **public** SSH key) is
served by `hearthrack-provisiond` while the machine installs. **No private key and no
cluster token is ever written to the image or the seed**; `hack/check-iso-secrets.sh`
checks the two GRUB files and the seed (including its base64 payloads) and `hack/build-iso.sh` runs it on every build.

## What you need

- A Linux host on the machine's network with `podman` (or a `provisiond` binary,
  see `HEARTHRACK_PROVISIOND_BIN`), `curl`, `jq`, `xorriso`, and 6 GB free. Its address
  on that network is `--media-ip`.
- **DHCP on the machine's network while it installs.** The live installer fetches
  its seed before its own network section applies, so it asks DHCP once, whatever
  address the installed system ends up with (see the open point below).
- A USB key of 8 GB or more, and a monitor or console to choose the boot device
  the first time.

## 1. Find the disk (once per machine)

The image refuses to wipe anything it was not told to, by name **and** size. So
you need the disk's stable name before you build. Boot the machine from any
Ubuntu Server live USB, open a shell (Help > Enter shell), and run:

```
# read it first, then run as root; pin a tag or commit instead of main for anything serious
curl -fsSL https://raw.githubusercontent.com/hearthrack/hearthrack/main/hack/list-disks.sh | sudo bash
```

(or copy `hack/list-disks.sh` over with a second key). It prints one line per
disk, ready to paste:

```
DEVICE   SIZE      TRANSPORT      --disk argument
sda      279.4G    sas            --disk /dev/disk/by-id/scsi-3600…:300000000000
```

Note the ones you want to install on. USB sticks are skipped. Two `--disk`
arguments make a RAID 1 mirror. Also note whether the machine boots **BIOS**
(older machines: look for "Legacy" in its setup) or **UEFI**: the partition
layout differs, so you must say.

## 2. Build the image

```
hack/build-iso.sh --hostname tacos --boot bios \
    --ssh-key ~/.ssh/id_ed25519.pub --media-ip 192.0.2.210 \
    --disk /dev/disk/by-id/scsi-3600…:300000000000 \
    --dhcp                      # or: --address 192.0.2.202/24 --gateway 192.0.2.254 --dns 192.0.2.254
```

`--dhcp` or a static address only chooses the **installed** system's network. A
static address is pinned by MAC to the port that reached the gateway during the
install, so a second cable later does not take the same address. DHCP keeps the
installer's own stanza (DHCP on every cabled port): fine for a trial, but a
cluster node wants a fixed address, so prefer static or a DHCP reservation. With several cables, DHCP
may hand the node one lease and one default route per cabled port; a static address
is pinned to a single port. In DHCP mode read the lease on the router or the console.

The script prints the image path and its SHA256 and **leaves `provisiond`
running**: the machine fetches its seed from it. Keep it up until step 4.

## 3. Burn and boot

```
# check the device with lsblk first: dd overwrites it without asking
sudo dd if=iso-out/tacos.iso of=/dev/sdX bs=4M status=progress conv=fsync
```

Boot the machine from the key. It installs, reboots into the new system and
disappears from the installer. The image has **no timeout menu to answer**: the
whole thing is unattended.

**Remove the key at the first reboot** if the machine boots the key before its
disk, or it will install again (the second run wipes the same disk again, and
loops). If the machine's boot order cannot be changed, pull the key when the
screen shows the first reboot.

## 4. Check, then stop provisiond

```
ssh hearthrack@<address>            # key only; the account has no password
cat /etc/hearthrack-install-uid     # must equal the "install UID" the build printed
hack/build-iso.sh --stop
```

`hearthrack` has passwordless `sudo`. (A machine installed before the rename has the account `frame`
instead: use `frame@` there.) The node is a plain Ubuntu 24.04 host: it is
**not** in any cluster yet.

## 5. Join it to a cluster (a separate, deliberate step)

Nothing in the image joins a cluster, by design: the join token would have to be
on the key. Join by hand, typing the token yourself and never saving it in a file
that is committed or copied:

- As a k3s agent (worker, Ceph host): the `k3s agent` install line from the k3s
  documentation, with `K3S_URL=https://<server>:6443` and `K3S_TOKEN` read from
  the server (`sudo cat /var/lib/rancher/k3s/server/node-token`). Pin the same
  `K3S_VERSION` as the cluster. `internal/provision/join.go` shows the checks the
  controller makes after a join, and what labels and taints it expects.
- As a control-plane server with etcd: follow the cluster's own runbook; it also
  changes the etcd membership and is not a step to take from this page.

## Optional: YubiKey login on the local console

By default the `hearthrack` account has no password, so the machine's own keyboard and
screen cannot log in at all: SSH (your key) is the only way in. If you want to log in at
the console too, without a password, enrol a FIDO2 key (a YubiKey) **before building**:

```
ykman fido access change-pin                 # once per key: the console asks key + PIN
hack/enroll-yubikey.sh -o u2f-keys.txt 2     # touch each key; the second is a spare: use a DIFFERENT physical key each round, the script cannot tell
hack/build-iso.sh ... --u2f-keys u2f-keys.txt
```

What the installed machine gets: `libpam-u2f` (installed from the Ubuntu archive during
the install, so the machine needs internet then; if it has none the install fails rather than
finishing without the login), your credentials in `/etc/Yubico/u2f_keys`, and one line in
`/etc/pam.d/login`. **Only the console login changes**: SSH stays key-only, sudo as before.

- The file holds a key handle and a public key per key: nothing that opens a door without the
  physical key and its PIN. Keep it, but it is not a secret in the way a private key is.
- The PIN is mandatory (`pinverification=1`): a key found on a desk does not open a console.
- **Break-glass**: your SSH key, and the spare key. There is deliberately no password fallback.
- Credentials are bound to the fixed origin `pam://hearthrack`, so one key works on every node.
- Up to four keys.

Proven in QEMU: the package, the file, the PAM line, sshd and sudo untouched
(`U2F=1 hack/qemu-iso-test.sh uefi`). **Not proven: a real login with a real key**: that needs a
physical YubiKey on a real console. Try it on one node, keeping an SSH session open, before
relying on it.

## What is proven, and what is not

| Claim | Status |
|---|---|
| The image refuses to build without both a BIOS and a UEFI boot record | tested |
| Unattended autoinstall renders for single disk and mirror, BIOS and UEFI | tested |
| No private key or token in the image or the seed | tested on every build |
| Installs by itself in QEMU, **BIOS** and **UEFI** (`hack/qemu-iso-test.sh`, static address; `DHCP=1` for the DHCP mode) | run by hand, no CI job (needs ~30 min per mode without KVM) |
| Boots from a USB key on a real 2009-era server, with a BMC VGA console | **not tried** |
| Installs on a machine whose network has no DHCP | **not possible today**: the live installer needs one lease |

The last row is the open point: for a network without DHCP the seed would have to
travel on the key itself and the live system would need a static address on the
kernel command line, which needs the port's name. Not built; say so if you need
it.

## Guided installer (in progress)

A second image, built by `hack/build-installer-iso.sh`, replaces the hand-written spec of
`hack/build-iso.sh`: the Ubuntu live-server ISO plus the assistant (`cmd/installer`) and a
cloud-init seed read from the ISO itself (`ds=nocloud;s=/cdrom/server/`). Nothing secret is on
the medium and no provisiond is involved.

    hack/build-kiosk.sh --out kiosk          # the browser for the machine's own screen
    hack/build-installer-iso.sh --base ubuntu-24.04.5-live-server-amd64.iso --out hearthrack-installer.iso --kiosk kiosk

At boot the assistant starts, prints `installer: open http://127.0.0.1:8099/#<token>` on the
console (the token is made at boot; every write needs it), and offers two faces on the same
rules: a page on the live system's loopback, shown **full screen on the machine's own display**
(tty9, see "The page on the machine's screen"), and a **text assistant on its own terminal
(tty8)** that takes the screen when the page cannot be shown. It detects the hardware (disks only by `by-id`; USB, SD
and mounted disks cannot be chosen: proven by unit tests, the benches have one virtio disk), asks keyboard layout (first, so the rest is typed as it looks), name, role, disk(s), network, SSH key and up to four security-key credentials, shows what
the erase destroys, needs the disk's serial retyped (and `ERASE` typed in text mode), then
writes `/autoinstall.yaml` and restarts subiquity (spike S0). Joining an existing cluster stays
the separate step above, so a join token never enters the live system.

### The page on the machine's screen

`--kiosk` adds one file system image (about 182 MiB, `hack/kiosk/`) to the medium: a Debian root
holding a one-window compositor (cage), its seat daemon and Chromium. The base image is pinned by
digest and every package by a snapshot.debian.org date. It is mounted read-only beside the live
system, whose own files do not change, and none of it reaches the installed machine. Nothing is
offered to the network: the page still listens on `127.0.0.1` only.

- **Keyboard and mouse both work**, from 800x600 up. Choose the keyboard layout first and press
  *Appliquer*: the page restarts with it.
- **Ctrl+Alt+F8** shows the text assistant, **Ctrl+Alt+F9** comes back to the page.
- If the browser does not show the page within two minutes, or crashes repeatedly, the screen goes
  back to the text assistant by itself; without a graphics driver it never leaves it. The display needs a kernel (DRM) driver; it needs no 3D.

What the browser can do is bounded outside of it (`hack/kiosk/hearthrack-kiosk.service`): an account of
its own with no capability, no access to any disk device or to the live system's files, and
`IPAddressDeny=any` except `127.0.0.1` (so no name resolution either). Chromium's own sandbox stays on. Inside, a managed policy
refuses every other address, developer tools, downloads and file dialogs, and the page swallows the
browser's shortcuts. The token reaches it in a file only its account can read, not on a command
line. To take a browser update, change `SNAPSHOT` (and the base digest) in
`hack/kiosk/Containerfile` and rebuild: nothing updates it on the medium.

### The first node: a new cluster with its console

Built with a node-zero bundle, the image also offers, for a `control-plane` role, to **start a
new cluster** (a check box on the page, a yes/no question on tty8; first node only):

    hack/build-node-zero-bundle.sh --out node-zero            # builds the five images from this tree
    hack/build-installer-iso.sh --base ubuntu-24.04.5-live-server-amd64.iso --out hearthrack-installer.iso --node-zero node-zero

The installed machine then runs `hearthrack-node-zero.service` at its first boot
(`hack/node-zero/node-zero.sh`): k3s `--cluster-init` at the bundle's pinned version, cert-manager,
the operator (production overlay), authd and the console, from images carried on the medium
(they are not pulled: nothing needs a registry account). the k3s binary and cert-manager's images
**do** come from the internet (the k3s install script and cert-manager's manifest travel in the bundle,
checked against pinned SHA-256 digests when it is built). The images are built locally and unsigned: they are outside the
signed-release chain the updater trusts (a release-built bundle is still to do).

Without a console name (see below), the console listens on the node's **loopback only**, `127.0.0.1:8080` (no ingress controller, no
load balancer, no NodePort: k3s's traefik and servicelb are disabled). From your machine:

    ssh -L 8080:127.0.0.1:8080 hearthrack@<node>      # then http://localhost:8080
    ssh hearthrack@<node> sudo cat /var/lib/hearthrack/bootstrap-token     # single use: the first administrator

The token file is removed at the first boot after the first administrator exists (authd drops its
own copy at once); `sudo rm` it sooner if you like. authd's keys live only in their Secret.

Proven in QEMU (UEFI, KVM, test build, 30/12): installed through the page's API with "new
cluster"; on the first boot the unit ran (no ordering cycle, bundle owned by root), every pod was
Running about 3 minutes later, `127.0.0.1:8080` answered, the one-shot token made the first
administrator (`/auth/bootstrap` 204) and a HearthNode list was read through the console (200;
empty: the node is not classified as a HearthNode by itself). The same port on the node's LAN
address was refused. After a reboot the console answered again (`/health` 200). Not proven: real hardware, a site without internet, a passkey sign-in in a browser.

#### A name and HTTPS for the console

With a new cluster, both faces of the assistant also ask for an optional **console name**, a full
DNS name such as `console.example.com`. Passkeys are tied to that name (a key registered on
`localhost` does not carry over), so choose it before the first administrator registers one. With a
name, cert-manager makes a private CA on the node and the console answers over HTTPS under that name
only; any other name, or the bare address, gets no certificate.

| Choice | Console | On your computer |
|---|---|---|
| no name | `http://localhost:8080` | `ssh -L 8080:127.0.0.1:8080 hearthrack@<node>` |
| name, network box **not** ticked (default) | `https://<name>:8443`, on the node's loopback | `127.0.0.1 <name>` in the hosts file, `ssh -L 8443:127.0.0.1:8443 hearthrack@<node>`, the CA |
| name, network box ticked | `https://<name>`, port 443 on **every address of the node**, storage networks included | a DNS record for `<name>` pointing at the node, the CA |

**Trust the CA** once per computer. Fetch it over SSH, never from a page that asks you to ignore a
warning:

    scp hearthrack@<node>:/etc/hearthrack/console-ca.crt .
    openssl x509 -in console-ca.crt -noout -fingerprint -sha256     # the login screen of the node shows the same

then import it as a certificate authority: in the browser's certificate settings (Firefox, and Chrome
on Linux), in the system keychain (macOS), or in "Trusted Root Certification Authorities" (Windows).
The CA certificate is constrained to the console's name, without its subdomains or any IP address, so a program that
enforces name constraints refuses anything else it signs (OpenSSL does; browsers were not tested).

**The first administrator.** The one-shot token stays on the node, readable by root only:

    ssh hearthrack@<node> sudo cat /var/lib/hearthrack/bootstrap-token

Open the console, and in the browser's developer tools (F12, Console), on that page:

    await fetch('/auth/bootstrap', {method: 'POST', headers: {'Content-Type': 'application/json'},
      body: JSON.stringify({token: '<the token>', email: 'you@example.com'})})      // status 204

Reload: you are signed in for 12 hours. **Register a passkey at once** (user menu, Passkeys): it is
the only way back in, and the token works once.

To open to the network later a console installed with a name, on the node:
`sudo /opt/hearthrack/node-zero/node-zero.sh publish` (`unpublish` closes it again). It changes the
console's address and nothing else: components updated since the installation keep their version.
Passkeys keep working: they are tied to the name, not to the port. Changing the name itself is another matter: docs/console-host-move.md.

Proven in QEMU (UEFI, KVM, 31/12), installed twice from the assistant with a name, with
the network box ticked and then not:

| Check | Result |
|---|---|
| first boot ends with `https://<name>` answering on port 443, verified against the CA | yes |
| without the CA the browser refuses; the bare address and any other name get no certificate | yes |
| network box off: port 443 refused, `https://<name>:8443` answers through `ssh -L` | yes  |
| one-shot token accepted once, then a passkey registered and used to sign in (Chromium, virtual key, CA trusted, no warning) | yes |
| published afterwards: the same passkey signs in on `https://<name>`; images changed since the install are kept, and the HTTPS front stays on this node with a second server present | yes |
| unpublished again: port 443 is refused | yes |
| after a reboot the console answers and the token file is gone | yes |

Not proven: a physical security key, a real DNS record, importing the CA on Windows, macOS or in
Firefox, the certificate's renewal after 60 days.

Proven in QEMU (software-emulated CPU, no KVM), by `hack/qemu-assistant-test.sh` and
`hack/qemu-console-test.sh`:

| Check | BIOS | UEFI |
|---|---|---|
| ISO boots, assistant up, token on the console | yes | yes |
| install driven through the assistant's API, SSH on the right UID, role recorded | yes | yes |
| wrong serial answered with an error (that nothing is written is proven by unit tests, not by QEMU) | yes | yes |
| answers typed on the emulated keyboard on tty8, installation started | yes (first build) | yes (final build) |

The page on the machine's screen was driven by hand in QEMU (KVM, 800x600, 31/12), on the emulated
keyboard and mouse:

| Check | Result |
|---|---|
| release image (no SSH key, no serial console), BIOS: every step on a French layout, a wrong serial refused, then installed; the new system has the typed name, key and layout, and nothing of the kiosk | yes |
| page shown in UEFI mode, keyboard layout switched from the page | yes |
| same listening ports with and without the kiosk; from the kiosk's cgroup, loopback answers, another address and the disks do not | yes |
| new window, new tab, open, print, developer tools, close, task manager shortcuts do nothing | yes |
| no graphics driver at all, and a browser that hangs: the text assistant has the screen | yes |
| ISO size | 4 090 MB without, 4 281 MB with |

**Not proven**: live progress, the rendering on a
real VGA or BMC console, real hardware, a real keyboard layout other than US in text mode (the console switch with `loadkeys` is only unit-tested with a stub: the bench types keys that are identical on gb and US, and only checks the installed layout). The bench builds
its ISO with `--test-ssh-key` and `--serial-console` (only together): that image is marked
(`/hearthrack/TEST-BUILD`), prints a red warning, and the builder refuses a release image that
carries either. casper's "Check disk integrity" entry will call the image modified
(`md5sum.txt` is not regenerated).

Dry run of the assistant on any Linux machine, nothing is written to a disk:

    go run ./cmd/installer --autoinstall /tmp/autoinstall.yaml --restart-subiquity=false
