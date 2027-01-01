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
# The two files fetched here are checked against these digests. Another version needs its
# digest given (K3S_INSTALL_SHA256, CERT_MANAGER_SHA256), read from a copy you trust.
pin_k3s=46177d4c99440b4c0311b67233823a8e8a2fc09693f6c89af1a7161e152fbfad      # install.sh at v1.36.2+k3s1
pin_cm=1ce11cae912adecc69e6bb623435fafc9ed21505f9efff98bd71d7b80f01db1f       # cert-manager.yaml v1.20.2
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
# images, and localhost as the passkey origin: node-zero.sh replaces it when a console
# name was given, and then also applies console-tls.yaml.
render() {
  sed -e "s#image: cluster-control:latest#image: $(img ui)#" \
    -e "s#image: hearthrack-uiproxy:latest#image: $(img uiproxy)#" \
    -e "s#image: cluster-control-auth:latest#image: $(img authd)#" \
    -e 's#value: REPLACE_HOSTNAME#value: localhost#' \
    -e "s#value: https://REPLACE_HOSTNAME#value: http://localhost:$port#" \
    -e 's#^  replicas: [0-9]*#  replicas: 1#' "$1"
}
for f in namespace rbac rbac-tier-bindings service; do cat deploy/kubernetes/base/$f.yaml; echo ---; done >"$out/console-base.yaml"
render deploy/kubernetes/base/deployment.yaml >"$out/console.yaml"
render hack/node-zero/console-tls.yaml >"$out/console-tls.yaml"
cp -r deploy/kubernetes/authd "$w/authd"; render deploy/kubernetes/authd/deployment.yaml >"$w/authd/deployment.yaml"
"$kustomize" build "$w/authd" >"$out/authd.yaml"
for f in "$out"/console.yaml "$out"/console-tls.yaml "$out"/authd.yaml "$out"/operator.yaml; do
  ! grep -qE 'REPLACE_HOSTNAME|image: [a-z-]+:latest' "$f" || { echo "$f still carries a placeholder" >&2; exit 1; }
done

[ "$k3s" = v1.36.2+k3s1 ] || [ -n "${K3S_INSTALL_SHA256:-}" ] || { echo "k3s $k3s: set K3S_INSTALL_SHA256" >&2; exit 2; }
[ "$CERT_MANAGER_VERSION" = v1.20.2 ] || [ -n "${CERT_MANAGER_SHA256:-}" ] || { echo "cert-manager $CERT_MANAGER_VERSION: set CERT_MANAGER_SHA256" >&2; exit 2; }
fetch() { # fetch URL FILE SHA256: refuses (and removes) a file that is not the pinned one
  curl -fsSL -o "$2" "$1"
  echo "$3  $2" | sha256sum -c --quiet - || { rm -f "$2"; echo "$1: digest is not the pinned one" >&2; exit 1; }
}
# The k3s installer travels in the bundle, at the release's own tag: the node runs this copy, not get.k3s.io.
fetch "https://raw.githubusercontent.com/k3s-io/k3s/${k3s/+/%2B}/install.sh" "$out/k3s-install.sh" "${K3S_INSTALL_SHA256:-$pin_k3s}"
fetch "https://github.com/cert-manager/cert-manager/releases/download/$CERT_MANAGER_VERSION/cert-manager.yaml" "$out/cert-manager.yaml" "${CERT_MANAGER_SHA256:-$pin_cm}"
echo "$k3s" >"$out/k3s-version"
install -m 0755 hack/node-zero/node-zero.sh "$out/node-zero.sh"
install -m 0644 hack/node-zero/hearthrack-node-zero.service hack/node-zero/hearthrack-console.service "$out/"
if grep -rlqE 'PRIVATE KEY|hearthrack-auth-bootstrap.*token:' "$out"/*.yaml; then echo "refusing: secret material in the bundle" >&2; exit 1; fi
du -sh "$out"
