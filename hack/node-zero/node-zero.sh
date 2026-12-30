#!/bin/sh
# First boot of node zero, installed from the guided-installer ISO with "start a
# new cluster" chosen: starts k3s (--cluster-init), installs cert-manager, the
# operator and the console from this bundle (hack/build-node-zero-bundle.sh),
# and serves the console on this machine's loopback, port 8080. Nothing is
# published on the network beyond what any k3s server listens on (API 6443,
# kubelet 10250, etcd 2379-2380): no ingress controller, no load balancer, no
# NodePort. Reaching the
# console from another machine is `ssh -L 8080:127.0.0.1:8080 frame@<node>`
# until a hostname and TLS are chosen (docs/install/README.md).
#
# Run by hearthrack-node-zero.service, as root, until it has succeeded once.
# Idempotent: a rerun after a failure picks up where the cluster stands.
# Needs internet for the k3s binary and cert-manager's images;
# Hearthrack's own images come from the bundle.
set -eu
b=${NODE_ZERO_BUNDLE:-/opt/hearthrack/node-zero}
state=${NODE_ZERO_STATE:-/var/lib/hearthrack}
port=8080
say() { echo "hearthrack node-zero: $*"; }
k() { /usr/local/bin/k3s kubectl "$@"; }
# forget-token: run by hearthrack-console.service at each start. Removes the admin token
# once an administrator exists; does nothing if that cannot be read.
if [ "${1:-}" = forget-token ]; then
  [ -f "$state/bootstrap-token" ] || exit 0
  users=$(k get frameusers -A -o name) || exit 0
  [ -z "$users" ] || { rm -f "$state/bootstrap-token"; say "first administrator exists: bootstrap token removed"; }
  exit 0
fi
[ -f "$state/node-zero.done" ] && { say "already done"; exit 0; }
umask 077
mkdir -p "$state"

ver=$(cat "$b/k3s-version")
case "$ver" in v[0-9]*.[0-9]*.[0-9]*+k3s[0-9]*) ;; *) say "bad k3s version '$ver' in the bundle"; exit 1 ;; esac

# k3s imports every archive in this directory when it starts.
mkdir -p /var/lib/rancher/k3s/agent/images
cp "$b/images.tar" /var/lib/rancher/k3s/agent/images/hearthrack.tar
if ! [ -x /usr/local/bin/k3s ]; then
  say "installing k3s $ver"
  # traefik and servicelb off: either would publish ports 80/443 on every interface.
  # local-storage off: application data goes on Ceph, never on the system disk (as join.go).
  # The installer script is the bundle's (digest checked when the bundle was built); it
  # downloads k3s itself and checks it against the release's sha256sum file.
  INSTALL_K3S_VERSION=$ver sh "$b/k3s-install.sh" server --cluster-init \
    --disable traefik --disable servicelb --disable local-storage
fi
# retry N CMD...: the API, then each webhook, answers a little after it reports ready.
retry() { n=$1; shift; i=0; until "$@"; do i=$((i+1)); [ $i -lt "$n" ] || return 1; sleep 5; done; }
retry 60 k get --raw /readyz >/dev/null
retry 60 k wait --for=condition=Ready node --all --timeout=10s

say "installing cert-manager"
retry 12 k apply -f "$b/cert-manager.yaml"
for d in cert-manager cert-manager-cainjector cert-manager-webhook; do
  k -n cert-manager rollout status "deployment/$d" --timeout=600s
done

say "installing the operator"
retry 30 k apply --server-side --force-conflicts -f "$b/operator.yaml"
k -n frame-system rollout status deployment/frame-controller-manager --timeout=600s

say "installing authd and the console"
retry 30 k apply -f "$b/console-base.yaml"
k -n cluster-control create configmap cluster-control-config \
  --from-literal=config.json='{"frameNamespace":"frame-system"}' --dry-run=client -o yaml | k apply -f -
# authd's signing key and challenge key: made here, once, never on the medium, and kept
# only in their Secret (a rerun must not replace what authd already loaded).
keys=$(retry 12 k -n cluster-control get secret frame-auth-keys -o name --ignore-not-found)
if [ -z "$keys" ]; then
  t=$(mktemp -d "$state/keys.XXXXXX")
  openssl ecparam -genkey -name prime256v1 -noout -out "$t/signing.pem"
  openssl rand -hex 32 >"$t/challenge-hmac"
  k -n cluster-control create secret generic frame-auth-keys \
    --from-file=signing.pem="$t/signing.pem" --from-file=challenge-hmac="$t/challenge-hmac" \
    --dry-run=client -o yaml | k apply -f -
  rm -rf "$t"
fi
# The one-shot admin token: kept in $state until the first administrator exists
# (forget-token below removes it then; authd deletes its own Secret at that moment).
# A failed read is not "no administrator": retry, then stop.
users=$(retry 12 k get frameusers -A -o name)
if [ -z "$users" ]; then
  [ -s "$state/bootstrap-token" ] || openssl rand -hex 24 >"$state/bootstrap-token"
  k -n cluster-control create secret generic frame-auth-bootstrap \
    --from-file=token="$state/bootstrap-token" --dry-run=client -o yaml | k apply -f -
else
  rm -f "$state/bootstrap-token"
fi
retry 30 k apply -f "$b/authd.yaml"
k -n cluster-control wait --for=condition=Ready certificate/frame-auth-tls --timeout=600s
k -n cluster-control rollout status deployment/cluster-control-auth --timeout=600s
retry 12 k apply -f "$b/console.yaml"
k -n cluster-control rollout status deployment/cluster-control-ui --timeout=600s

systemctl enable --now hearthrack-console.service
install -d -m 755 /etc/issue.d # not under umask 077: getty reads it as an unprivileged user
cat >/etc/issue.d/hearthrack.issue <<EOF
Hearthrack console: on this machine at http://localhost:$port
From another machine: ssh -L $port:127.0.0.1:$port frame@<this machine>, then http://localhost:$port
First administrator: sudo cat $state/bootstrap-token (single use; removed at the next boot once used)
EOF
chmod 644 /etc/issue.d/hearthrack.issue
touch "$state/node-zero.done"
say "done: console on http://127.0.0.1:$port"
