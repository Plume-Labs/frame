#!/usr/bin/env bash
# Builds the guided-installer ISO: the Ubuntu live-server ISO, unchanged except
# for a few additions, with no extraction of the 3-4 GB tree:
#   /hearthrack/installer       the assistant (cmd/installer): page on loopback + text mode on tty8
#   /hearthrack/kiosk           with --kiosk: the browser that shows the page on the machine's own screen
#   /server/user-data,meta-data   a cloud-init seed read from the ISO itself
#                                 (ds=nocloud;s=/cdrom/server/) that starts it
#   the GRUB kernel lines  `autoinstall ds=nocloud\;s=/cdrom/server/`
# Without an autoinstall document the installer waits; the assistant writes one
# (spike S0) from the person's answers. No network seed, no provisiond, and
# NOTHING secret on the medium: the assistant makes a one-time token at boot and
# prints it on the console.
#
#   hack/build-installer-iso.sh --base ubuntu-24.04.5-live-server-amd64.iso --out hearthrack-installer.iso
#       [--installer BIN]       default: go build ./cmd/installer
#       [--node-zero DIR]       hack/build-node-zero-bundle.sh output, as /hearthrack/node-zero: lets the
#                               assistant offer "start a new cluster" (k3s + console on first boot)
#       [--kiosk DIR]           hack/build-kiosk.sh output, as /hearthrack/kiosk: shows the page full screen
#                               on the machine's own display; without it, text mode only
#       [--test-ssh-key PUB --serial-console]  TEST BUILDS ONLY, together: the QEMU bench's way into the
#                               live system and token. The image is marked (/hearthrack/TEST-BUILD).
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
base=; out=; bin=; sshkey=; serial=0; nodezero=; kiosk=
while [ $# -gt 0 ]; do
  case $1 in
    --base) base=$2; shift 2;; --out) out=$2; shift 2;; --installer) bin=$2; shift 2;; --node-zero) nodezero=$2; shift 2;; --kiosk) kiosk=$2; shift 2;;
    --test-ssh-key) sshkey=$2; shift 2;; --serial-console) serial=1; shift;;
    *) echo "unknown argument $1" >&2; exit 2;;
  esac
done
[ -f "$base" ] && [ -n "$out" ] || { sed -n 2,21p "$0" >&2; exit 2; }
# Never write over the base image, however the path is spelled (symlink, hard link).
[ "$out" -ef "$base" ] && { echo "--out is the same file as --base" >&2; exit 2; }
# The test options come as a pair and make a different, marked image: a way into a live system that can erase disks.
if [ -n "$sshkey" ] || [ $serial = 1 ]; then
  [ -n "$sshkey" ] && [ $serial = 1 ] || { echo "--test-ssh-key and --serial-console are used together, for test builds only" >&2; exit 2; }
  [ "$(wc -l <"$sshkey")" -le 1 ] && grep -qE '^(ssh-(ed25519|rsa)|ecdsa-sha2-[a-z0-9]+|sk-[a-z0-9@.-]+) [A-Za-z0-9+/=]+( [^[:cntrl:]]*)?$' "$sshkey" \
    || { echo "--test-ssh-key must be one public key line" >&2; exit 2; }
  printf '\033[31m*** TEST BUILD: SSH key and serial console enabled. NEVER burn or publish this image. ***\033[0m\n' >&2
fi
if [ -n "$kiosk" ]; then
  for f in kiosk.squashfs hearthrack-kiosk.service hearthrack-kiosk-seatd.service hearthrack-kiosk-screen.service apparmor; do
    [ -f "$kiosk/$f" ] || { echo "--kiosk: $kiosk is not a kiosk build (no $f)" >&2; exit 1; }
  done
fi
for t in xorriso sed; do command -v $t >/dev/null || { echo "$t is required" >&2; exit 1; }; done
w=$(mktemp -d); trap 'rm -rf "$w"' EXIT
if [ -z "$bin" ]; then bin=$w/installer; (cd "$here" && CGO_ENABLED=0 go build -o "$bin" ./cmd/installer); fi

# GRUB: add the arguments to every kernel line (the ISO's own, before ---).
args='autoinstall ds=nocloud\\;s=/cdrom/server/'; # two backslashes: sed turns them into the one GRUB needs
[ $serial = 1 ] && args="$args console=tty0 console=ttyS0,115200"
maps=()
for f in /boot/grub/grub.cfg /boot/grub/loopback.cfg; do
  l=$w/$(basename "$f")
  xorriso -osirrox on -indev "$base" -extract "$f" "$l" >/dev/null 2>&1 || { [ "$f" = /boot/grub/grub.cfg ] && { echo "no $f in $base" >&2; exit 1; }; continue; }
  chmod 644 "$l"
  grep -qE '^\s*linux\s+/casper/' "$l" || { echo "$f has no casper kernel line: not a live-server ISO" >&2; exit 1; }
  sed -i -E "/^\s*linux\s+\/casper\//s# +---\s*\$# $args ---#" "$l"
  # Every casper kernel line must have been patched, not just one.
  [ "$(grep -cE '^\s*linux\s+/casper/' "$l")" = "$(grep -cE '^\s*linux\s+/casper/.*ds=nocloud' "$l")" ] \
    || { echo "$f: a casper kernel line was not patched (no trailing --- on it?)" >&2; exit 1; }
  maps+=(-map "$l" "$f")
done

mkdir -p "$w/server"
printf 'instance-id: hearthrack-installer\n' >"$w/server/meta-data"
{
  echo '#cloud-config'
  if [ -n "$sshkey" ]; then printf 'ssh_authorized_keys:\n  - %s\n' "$(cat "$sshkey")"; fi
  cat <<YAML
write_files:
  - path: /etc/systemd/system/hearthrack-installer.service
    permissions: "0644"
    content: |
      [Unit]
      Description=Hearthrack guided installer
      Conflicts=getty@tty8.service
      # Once a document is written the installation is under way: never start a second assistant.
      ConditionPathExists=!/autoinstall.yaml
      [Service]
      # The page on 127.0.0.1, and the text assistant on its own terminal (tty8: logind starts a login on tty1-6 when they are switched to;
      # the assistant switches to it itself once it has opened it),
      # for a screen that cannot show a page. tty1 stays the installer's own.
      ExecStart=/usr/local/bin/hearthrack-installer --console /dev/tty8${kiosk:+ --kiosk hearthrack-kiosk.service}
      Restart=on-failure
      StandardOutput=journal+console
      StandardError=journal+console
runcmd:
${kiosk:+  - [ sh, -c, "install -m 0644 /cdrom/hearthrack/kiosk/*.service /etc/systemd/system/; echo u hearthrack-kiosk 59990 | systemd-sysusers -; apparmor_parser -r /cdrom/hearthrack/kiosk/apparmor" ]}
  - [ sh, -c, "install -m 0755 /cdrom/hearthrack/installer /usr/local/bin/hearthrack-installer && systemctl daemon-reload && systemctl start --no-block hearthrack-installer" ]
YAML
} >"$w/server/user-data"
if grep -q 'PRIVATE KEY' "$w/server/user-data"; then echo "refusing: private key material in the seed" >&2; exit 1; fi
if [ -n "$nodezero" ]; then
  [ -f "$nodezero/node-zero.sh" ] && [ -f "$nodezero/images.tar" ] || { echo "--node-zero: $nodezero is not a node-zero bundle" >&2; exit 1; }
  maps+=(-map "$nodezero" /hearthrack/node-zero)
fi
[ -z "$kiosk" ] || maps+=(-map "$kiosk" /hearthrack/kiosk)
if [ -n "$sshkey" ]; then printf 'test build\n' >"$w/TEST-BUILD"; maps+=(-map "$w/TEST-BUILD" /hearthrack/TEST-BUILD); fi
chmod 755 "$bin"

rm -f "$out.tmp"
xorriso -indev "$base" -outdev "$out.tmp" -map "$bin" /hearthrack/installer \
  -map "$w/server/user-data" /server/user-data -map "$w/server/meta-data" /server/meta-data \
  "${maps[@]}" -boot_image any replay >/dev/null 2>"$w/xorriso.log" || { cat "$w/xorriso.log" >&2; rm -f "$out.tmp"; exit 1; }
mv "$out.tmp" "$out"
# A release image carries none of the test additions.
if [ -z "$sshkey" ]; then
  xorriso -indev "$out" -find /hearthrack/TEST-BUILD 2>/dev/null | grep -q TEST-BUILD && { echo "release image carries the test marker" >&2; exit 1; }
  grep -qE 'ssh_authorized_keys|ttyS0' "$w/server/user-data" "$w/grub.cfg" && { echo "release image carries a test addition" >&2; exit 1; }
fi
sha256sum "$out"
# casper's "Check disk integrity" menu entry will report this image as modified (md5sum.txt is not regenerated).
