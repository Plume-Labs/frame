#!/usr/bin/env bash
# Builds the node-zero bundle the guided-installer ISO carries (build-installer-iso.sh
# --node-zero DIR): what a machine installed with "start a new cluster" needs on its
# first boot to come up with k3s, the operator and the console (hack/node-zero/).
#
#   hack/build-node-zero-bundle.sh --out DIR [--k3s-version v1.36.2+k3s1] [--tag TAG]
#
# The five Hearthrack images (controller, ui, uiproxy, authd, provisiond) are built
# here from this tree and saved into images.tar: they are not pulled, so the node
# needs no registry account. k3s and cert-manager's images still come from the
# internet on first boot. Nothing secret is written: authd's keys and the admin
# token are made on the node itself. Env: CONTAINER_TOOL (default podman), KUSTOMIZE.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
out=; k3s=v1.36.2+k3s1; tag=; port=8080
CERT_MANAGER_VERSION=${CERT_MANAGER_VERSION:-v1.20.2} # keep in step with hack/demo.sh
tool=${CONTAINER_TOOL:-podman}
while [ $# -gt 0 ]; do
  case $1 in
    --out) out=$2; shift 2;; --k3s-version) k3s=$2; shift 2;; --tag) tag=$2; shift 2;;
    *) echo "unknown argument $1" >&2; exit 2;;
  esac
done
[ -n "$out" ] || { sed -n 2,12p "$0" >&2; exit 2; }
[[ $k3s =~ ^v[0-9]+\.[0-9]+\.[0-9]+\+k3s[0-9]+$ ]] || { echo "--k3s-version must look like v1.36.2+k3s1" >&2; exit 2; }
tag=${tag:-$(git -C "$here" rev-parse --short HEAD)}
[[ $tag =~ ^[A-Za-z0-9_.-]+$ ]] || { echo "--tag: letters, digits, . _ - only" >&2; exit 2; }
for t in "$tool" curl sed; do command -v "$t" >/dev/null || { echo "$t is required" >&2; exit 1; }; done
kustomize=${KUSTOMIZE:-$here/bin/kustomize}; [ -x "$kustomize" ] || (cd "$here" && make -s kustomize >/dev/null)

img() { echo "localhost/hearthrack-$1:$tag"; }
mkdir -p "$out"
w=$(mktemp -d); trap 'rm -rf "$w"' EXIT
cd "$here"
for p in "controller Dockerfile.controller" "ui Dockerfile" "uiproxy Dockerfile.uiproxy" "authd Dockerfile.authd" "provisiond Dockerfile.provisiond"; do
  set -- $p
  # A tag names a commit: reuse its image only when the tree is that commit.
  [ -z "$(git status --porcelain)" ] && "$tool" image exists "$(img "$1")" 2>/dev/null || "$tool" build -q -f "$2" -t "$(img "$1")" . >/dev/null
done
"$tool" save -q --multi-image-archive -o "$out/images.tar" \
  "$(img controller)" "$(img ui)" "$(img uiproxy)" "$(img authd)" "$(img provisiond)"

# The production overlay, as `make deploy-production` renders it.
KUSTOMIZE=$kustomize hack/render-overlay.sh overlays/production "$(img controller)" "$(img provisiond)" >"$out/operator.yaml"

# The console and authd as hack/demo.sh installs them: one replica, the local
# images, and localhost as the passkey origin. Choosing a real hostname and TLS
# is a separate decision (docs/specs/2026-12-29-iso-graphique.md).
render() {
  sed -e "s#image: cluster-control:latest#image: $(img ui)#" \
    -e "s#image: frame-uiproxy:latest#image: $(img uiproxy)#" \
    -e "s#image: cluster-control-auth:latest#image: $(img authd)#" \
    -e 's#value: REPLACE_HOSTNAME#value: localhost#' \
    -e "s#value: https://REPLACE_HOSTNAME#value: http://localhost:$port#" \
    -e 's#^  replicas: [0-9]*#  replicas: 1#' "$1"
}
for f in namespace rbac rbac-tier-bindings service; do cat deploy/kubernetes/base/$f.yaml; echo ---; done >"$out/console-base.yaml"
render deploy/kubernetes/base/deployment.yaml >"$out/console.yaml"
cp -r deploy/kubernetes/authd "$w/authd"; render deploy/kubernetes/authd/deployment.yaml >"$w/authd/deployment.yaml"
"$kustomize" build "$w/authd" >"$out/authd.yaml"
for f in "$out"/console.yaml "$out"/authd.yaml "$out"/operator.yaml; do
  ! grep -qE 'REPLACE_HOSTNAME|image: [a-z-]+:latest' "$f" || { echo "$f still carries a placeholder" >&2; exit 1; }
done

curl -fsSL -o "$out/cert-manager.yaml" "https://github.com/cert-manager/cert-manager/releases/download/$CERT_MANAGER_VERSION/cert-manager.yaml"
echo "$k3s" >"$out/k3s-version"
install -m 0755 hack/node-zero/node-zero.sh "$out/node-zero.sh"
install -m 0644 hack/node-zero/hearthrack-node-zero.service hack/node-zero/hearthrack-console.service "$out/"
if grep -rlqE 'PRIVATE KEY|frame-auth-bootstrap.*token:' "$out"/*.yaml; then echo "refusing: secret material in the bundle" >&2; exit 1; fi
du -sh "$out"
