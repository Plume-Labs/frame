#!/usr/bin/env bash
# Builds the kiosk the guided-installer ISO carries (build-installer-iso.sh --kiosk DIR): the
# browser that shows the installation page full screen on the machine's own display
# (hack/kiosk/). A self-contained read-only root, not a layer over the live system.
#
#   hack/build-kiosk.sh --out DIR
#
# Env: CONTAINER_TOOL (default podman). Prints the image's size and SHA-256; DIR/packages.txt
# lists what is inside.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
tool=${CONTAINER_TOOL:-podman}
[ "${1:-}" = --out ] && [ -n "${2:-}" ] && [ $# = 2 ] || { sed -n 2,10p "$0" >&2; exit 2; }
out=$2
for t in "$tool" sqfstar; do command -v "$t" >/dev/null || { echo "$t is required" >&2; exit 1; }; done
mkdir -p "$out"
img=$("$tool" build -q --platform linux/amd64 -f "$here/hack/kiosk/Containerfile" "$here/hack/kiosk")
c=$("$tool" create "$img" /bin/true); trap '"$tool" rm "$c" >/dev/null' EXIT
rm -f "$out/kiosk.squashfs"
# dev, proc and sys stay as empty mount points.
"$tool" export "$c" | sqfstar -quiet -no-progress -comp xz -b 1M -root-mode 755 -root-uid 0 -root-gid 0 "$out/kiosk.squashfs"
"$tool" cp "$c:/packages.txt" "$out/packages.txt"
install -m 0644 "$here"/hack/kiosk/{hearthrack-kiosk.service,hearthrack-kiosk-seatd.service,hearthrack-kiosk-screen.service,apparmor} "$out/"
du -h "$out/kiosk.squashfs"; sha256sum "$out/kiosk.squashfs"
