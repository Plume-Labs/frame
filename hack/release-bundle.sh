#!/usr/bin/env bash
# Renders the install bundle of a release: every Hearthrack workload the
# updater knows, plus the updater and release-sync, with each image set to the
# reference release.json names, byte for byte. The updater recognises the
# running version by comparing those strings (internal/updater.DetectCurrent):
# an install from this file is a known version from its first minute, not an
# UnknownCurrentVersion that the console cannot update.
#
# Usage: hack/release-bundle.sh <release.json> > hearthrack-<version>.yaml
# Env: KUSTOMIZE (default bin/kustomize).
#
# Rendered from a throwaway copy (mktemp), like hack/render-overlay.sh:
# `kustomize edit set image` in place would write registry references into
# tracked kustomization files. The registry and owner come from release.json
# only; nothing site-specific is added here.
set -euo pipefail

manifest="${1:?usage: $0 <release.json>}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
kustomize="${KUSTOMIZE:-$root/bin/kustomize}"

image() {
  local ref
  ref="$(jq -r --arg n "$1" '.images[$n] // ""' "$manifest")"
  [[ "$ref" =~ ^[a-z0-9][a-z0-9./_:-]*@sha256:[0-9a-f]{64}$ ]] || { echo "$0: release.json has no pinned image for $1: '$ref'" >&2; exit 1; }
  printf '%s' "$ref"
}

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
cp -r "$root/config" "$root/deploy" "$tmp/"

# dir placeholder=component...
set_images() {
  local dir="$1"; shift
  local pair ref
  for pair in "$@"; do
    ref="$(image "${pair#*=}")" # an assignment, so a missing image stops the script
    (cd "$tmp/$dir" && "$kustomize" edit set image "${pair%%=*}=$ref")
  done
}
set_images config/manager controller=controller
set_images config/provisiond hearthrack-provisiond=provisiond
set_images deploy/kubernetes/overlays/production \
  cluster-control=ui hearthrack-uiproxy=uiproxy hearthrack-agent=agent hearthrack-node-updates=node-updates
set_images deploy/kubernetes/authd cluster-control-auth=authd
set_images deploy/kubernetes/updater hearthrack-updater=updater
set_images deploy/kubernetes/release-sync hearthrack-updater=updater

# CRDs and the operator first: the rest names their kinds.
first=1
for dir in config/overlays/production deploy/kubernetes/overlays/production \
  deploy/kubernetes/authd deploy/kubernetes/updater deploy/kubernetes/release-sync; do
  [[ $first == 1 ]] || echo '---'
  first=0
  "$kustomize" build "$tmp/$dir"
done
