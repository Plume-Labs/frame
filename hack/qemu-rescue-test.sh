#!/usr/bin/env bash
# Bench for the "Secours Hearthrack" boot entry (R1, R2): builds the installer ISO
# (build-installer-iso.sh, test flags), boots it in QEMU UEFI WITH SECURE BOOT (OVMF
# with the Microsoft keys, which is what the servers' firmware trusts), picks the
# rescue entry in GRUB, then checks, over the test build's SSH:
#   - Secure Boot is on, and the kernel line has hearthrack.mode=rescue and no autoinstall
#   - the rescue service runs, the installer service does not, nothing listens on 8099
#   - the menu's inventory shows the test disk and writes nothing
#   - a repair with a wrong serial, and a reinstall with a wrong serial, are refused
#   - the journal has the actions, and the test disk is byte for byte what it was
# No hardware and no cluster. Without /dev/kvm it takes several minutes: TIMEOUT (seconds,
# default 1800). Work files: WORK (default ./qemu-out).
#
#   BASE_ISO=ubuntu-24.04.5-live-server-amd64.iso [INSTALLER_BIN=prebuilt-installer] hack/qemu-rescue-test.sh
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
WORK=${WORK:-$PWD/qemu-out}; TIMEOUT=${TIMEOUT:-1800}; SSH_PORT=${SSH_PORT:-2227}
: "${BASE_ISO:?set BASE_ISO to the Ubuntu 24.04.5 live-server ISO}"
w=$WORK/rescue; rm -rf "$w"; mkdir -p "$w"
die() { echo "qemu-rescue-test: $*" >&2; exit 1; }
cleanup() { [ -f "$w/qemu.pid" ] && kill "$(cat "$w/qemu.pid")" 2>/dev/null || true; }
trap cleanup EXIT
code=/usr/share/OVMF/OVMF_CODE_4M.ms.fd; vars=/usr/share/OVMF/OVMF_VARS_4M.ms.fd
[ -f "$code" ] && [ -f "$vars" ] || die "OVMF with Secure Boot keys not found (apt install ovmf)"
cp "$vars" "$w/vars.fd"
ssh-keygen -q -t ed25519 -N '' -C qemu-bench -f "$w/key"
"$here/hack/build-installer-iso.sh" ${INSTALLER_BIN:+--installer "$INSTALLER_BIN"} --base "$BASE_ISO" --out "$w/rescue.iso" --test-ssh-key "$w/key.pub" --serial-console >/dev/null

# A disk with data on it and no filesystem, so that "unchanged" means something.
head -c 64M /dev/urandom >"$w/disk.raw"
before=$(sha256sum <"$w/disk.raw")
accel=(-cpu max); [ -w /dev/kvm ] && accel=(-enable-kvm -cpu host)
qemu-system-x86_64 "${accel[@]}" -machine q35,smm=on -global driver=cfi.pflash01,property=secure,value=on \
  -m 4096 -smp 2 \
  -drive "if=pflash,format=raw,readonly=on,file=$code" -drive "if=pflash,format=raw,file=$w/vars.fd" \
  -drive "file=$w/disk.raw,if=none,id=d0,format=raw" -device virtio-blk-pci,drive=d0,serial=frametest \
  -cdrom "$w/rescue.iso" -boot order=d \
  -netdev "user,id=n0,hostfwd=tcp:127.0.0.1:$SSH_PORT-:22" -device virtio-net-pci,netdev=n0 \
  -display none -serial "file:$w/serial.log" -monitor "unix:$w/mon.sock,server,nowait" -pidfile "$w/qemu.pid" -daemonize
key() { printf 'sendkey %s\n' "$1" | nc -U -N "$w/mon.sock" >/dev/null; }

# GRUB draws on the framebuffer, not the serial line: wait for the firmware to hand over, then pick the second entry.
echo "==> choosing the rescue entry"
# `up` on the first entry changes nothing but stops GRUB's countdown, so it can be sent before GRUB is up.
for _ in $(seq 1 40); do key up; sleep 3; done
key down; sleep 1; key ret
end=$((SECONDS+TIMEOUT))
until grep -q 'Command line:' "$w/serial.log" 2>/dev/null; do
  [ $SECONDS -lt $end ] || die "FAIL: the kernel never started (see $w/serial.log)"; sleep 5
done
cmdline=$(tr -d '\r' <"$w/serial.log" | grep 'Command line:' | tail -1)
grep -q 'hearthrack.mode=rescue' <<<"$cmdline" || die "FAIL: the rescue entry was not the one booted: $cmdline"
! grep -q 'autoinstall' <<<"$cmdline" || die "FAIL: the rescue entry carries autoinstall: $cmdline"
echo "ok: booted with hearthrack.mode=rescue and no autoinstall"

SSH=(ssh -i "$w/key" -p "$SSH_PORT" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=8 -o LogLevel=ERROR)
user=
while [ $SECONDS -lt $end ] && [ -z "$user" ]; do
  for u in root; do "${SSH[@]}" "$u@127.0.0.1" true 2>/dev/null && { user=$u; break; }; done
  [ -n "$user" ] || sleep 10
done
[ -n "$user" ] || die "FAIL: cannot ssh into the live system (see $w/serial.log)"
live() { "${SSH[@]}" "$user@127.0.0.1" "$@"; }

sb=$(live 'od -An -tu1 /sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c | awk "{print \$NF}"')
[ "$sb" = 1 ] || die "FAIL: Secure Boot is not on in the live system (SecureBoot=$sb)"
echo "ok: Secure Boot on"
for i in $(seq 1 30); do [ "$(live 'systemctl is-active frame-rescue' || true)" = active ] && break; sleep 5; done
[ "$(live 'systemctl is-active frame-rescue' || true)" = active ] || die "FAIL: frame-rescue is not running"
[ "$(live 'systemctl is-active frame-installer' || true)" != active ] || die "FAIL: the installer service runs in the rescue entry"
live 'ss -ltn' | awk 'NR>1{print $4}' | grep -q ':8099$' && die "FAIL: something listens on 8099 in rescue mode"
echo "ok: rescue service up, installer service down, no assistant listener"

# Drive the menu on a pty, the way a person at the console would.
run() { printf '%b' "$1" | live 'script -qec "/usr/local/bin/frame-installer --mode rescue --console /dev/tty --journal /run/hearthrack-rescue-test.log" /dev/null' | tr -d '\r'; }
out=$(run 'Tester\n1\n2\n1\nwrong-serial\n0\n')
grep -q 'serial frametest' <<<"$out" || die "FAIL: the inventory does not show the test disk: $out"
grep -q 'refused: the serial retyped .* does not match' <<<"$out" || die "FAIL: a repair with a wrong serial was not refused: $out"
echo "ok: inventory shown, repair refused on a wrong serial"
out=$(run 'Tester\n3\nus\nbench\n0\n1\nwrong-serial\ndhcp\n\n\n')
grep -q 'does not match the disk' <<<"$out" || die "FAIL: a reinstall with a wrong serial was not refused: $out"
echo "ok: reinstall refused on a wrong serial"
j=$(live 'cat /run/hearthrack-rescue-test.log')
for want in '"action":"inventory"' '"action":"repair-boot".*"result":"refused"' '"action":"reinstall"'; do
  grep -q "$want" <<<"$j" || die "FAIL: journal lacks $want: $j"
done
grep -qiE 'PRIVATE KEY|token' <<<"$j" && die "FAIL: the journal carries secret-shaped content"
echo "ok: journal complete and without secrets"

live 'poweroff' || true; sleep 15; cleanup; sleep 2
[ "$(sha256sum <"$w/disk.raw")" = "$before" ] || die "FAIL: the test disk changed"
echo "PASS: the rescue entry boots under Secure Boot, shows the inventory, refuses unconfirmed writes, and the disk is untouched"
