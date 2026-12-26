#!/usr/bin/env bash
# Runs internal/nodeupdates' TestRealApt with the real apt-get of the node-updates
# image's base (ubuntu:24.04), under the constraints of the DaemonSet: read-only
# root and fixture tree, no network, every capability dropped, uid 65534, a
# tmpfs /tmp. It proves the simulation needs no lock, no write and no download.
#
# Not part of `make test`: it needs podman or docker and pulls ubuntu:24.04.
# Usage: hack/node-updates-apt-check.sh   (CONTAINER_TOOL=docker to use docker)
set -euo pipefail
cd "$(dirname "$0")/.."

tool=${CONTAINER_TOOL:-podman}
base=$(sed -n 's/^FROM \(ubuntu:[^ ]*\).*/\1/p' Dockerfile.node-updates | head -n1)
[ -n "$base" ] || { echo "no ubuntu base in Dockerfile.node-updates" >&2; exit 1; }
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -o "$out/nodeupdates.test" ./internal/nodeupdates

"$tool" run --rm --read-only --cap-drop=ALL --user 65534:65534 --network=none \
  --security-opt no-new-privileges --tmpfs /tmp:rw,size=64m \
  -v "$PWD/internal/nodeupdates:/src:ro,z" -v "$out/nodeupdates.test:/nodeupdates.test:ro,z" \
  -w /src -e NODE_UPDATES_REAL_APT=1 \
  "docker.io/library/$base" /nodeupdates.test -test.run 'TestRealApt' -test.v
