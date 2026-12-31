#!/bin/sh
# First boot of node zero, installed from the guided-installer ISO with "start a
# new cluster" chosen: starts k3s (--cluster-init), installs cert-manager, the
# operator and the console from this bundle (hack/build-node-zero-bundle.sh),
# and serves the console on this machine's loopback. Nothing is published on the
# network beyond what any k3s server listens on (API 6443, kubelet 10250, etcd
# 2379-2380): no ingress controller, no load balancer, no NodePort. The one
# exception was asked for during the installation: console.conf (name=, publish=)
# gives the console a name and HTTPS, and with publish=true port 443 of this
# machine (docs/install/README.md).
#
# Run by hearthrack-node-zero.service, as root, until it has succeeded once.
# Idempotent: a rerun after a failure picks up where the cluster stands.
# Needs internet for the k3s binary and cert-manager's images;
# Hearthrack's own images come from the bundle.
set -eu
b=${NODE_ZERO_BUNDLE:-/opt/hearthrack/node-zero}
state=${NODE_ZERO_STATE:-/var/lib/hearthrack}
say() { echo "hearthrack node-zero: $*"; }
k() { /usr/local/bin/k3s kubectl "$@"; }
# forget-token: run by hearthrack-console.service at each start. Removes the admin token
# once an administrator exists; does nothing if that cannot be read.
if [ "${1:-}" = forget-token ]; then
  [ -f "$state/bootstrap-token" ] || exit 0
  users=$(k get hearthusers -A -o name) || exit 0
  [ -z "$users" ] || { rm -f "$state/bootstrap-token"; say "first administrator exists: bootstrap token removed"; }
  exit 0
fi
# retry N CMD...: the API, then each webhook, answers a little after it reports ready.
retry() { n=$1; shift; i=0; until "$@"; do i=$((i+1)); [ $i -lt "$n" ] || return 1; sleep 5; done; }

# read_conf: the console's name, if one was given. Checked again: it goes into manifests below.
read_conf() {
  name=; publish=false; port=8080; origin=http://localhost:8080
  if [ -f "$b/console.conf" ]; then
    name=$(sed -n 's/^name=//p' "$b/console.conf"); publish=$(sed -n 's/^publish=//p' "$b/console.conf")
    case "$name" in ''|*[!a-z0-9.-]*) say "bad console name '$name'"; exit 1 ;; esac
    # Published: the ordinary HTTPS port. Otherwise the loopback port ssh -L forwards.
    port=8443; origin=https://$name:$port
    if [ "$publish" = true ]; then origin=https://$name; fi
  fi
}

# serve_console: the HTTPS front if there is a name, the loopback forward, and the login screen.
serve_console() {
  if [ -n "$name" ]; then
    say "HTTPS for $name"
    # This machine: the console's name points at it, whatever other servers join.
    node=$(hostname); k get node "$node" -o name >/dev/null
    # Once installed, the image is the updater's to choose: keep the one that runs.
    img=$(k -n cluster-control get deployment hearthrack-console-tls -o 'jsonpath={.spec.template.spec.containers[0].image}' --ignore-not-found)
    [ "$publish" = true ] && pub='s/#PUBLISH //' || pub='/#PUBLISH /d'
    sed -e "s/CONSOLE_NAME/$name/" -e "s/NODE_NAME/$node/" -e "$pub" ${img:+-e "s#image: .*#image: $img#"} "$b/console-tls.yaml" >"$state/console-tls.yaml"
    retry 12 k apply -f "$state/console-tls.yaml"
    k -n cluster-control wait --for=condition=Ready certificate/hearthrack-console-tls --timeout=600s
    # When something changed: nginx would otherwise keep the configuration it started with.
    k -n cluster-control rollout restart deployment/hearthrack-console-tls
    k -n cluster-control rollout status deployment/hearthrack-console-tls --timeout=600s
    # The CA's certificate, for people's computers. Public: fetched over ssh so that it is the right one.
    install -d -m 755 /etc/hearthrack
    k -n cluster-control get secret hearthrack-console-ca -o jsonpath='{.data.tls\.crt}' | base64 -d >"$state/console-ca.crt"
    install -m 644 "$state/console-ca.crt" /etc/hearthrack/console-ca.crt
    echo "FORWARD=svc/hearthrack-console-tls $port:443" >"$state/console-forward"
  fi
  systemctl enable hearthrack-console.service
  systemctl restart hearthrack-console.service
  account=hearthrack; id -u "$account" >/dev/null 2>&1 || account=frame # nodes installed before the rename
  install -d -m 755 /etc/issue.d # not under umask 077: getty reads it as an unprivileged user
  {
    if [ -z "$name" ]; then
      echo "Hearthrack console: on this machine at $origin"
      echo "From another machine: ssh -L $port:127.0.0.1:$port $account@<this machine>, then $origin"
    else
      echo "Hearthrack console: $origin"
      if [ "$publish" = true ]; then
        echo "  1. DNS: $name must point at this machine"
      else
        echo "  1. on your computer: '127.0.0.1 $name' in its hosts file, then ssh -L $port:127.0.0.1:$port $account@<this machine>"
      fi
      echo "  2. trust its CA: scp $account@<this machine>:/etc/hearthrack/console-ca.crt . and import it as an authority"
      echo "     SHA-256 $(openssl x509 -in /etc/hearthrack/console-ca.crt -noout -fingerprint -sha256 | cut -d= -f2)"
    fi
    echo "First administrator: sudo cat $state/bootstrap-token (single use; removed at the next boot once used)"
  } >/etc/issue.d/hearthrack.issue
  chmod 644 /etc/issue.d/hearthrack.issue
}

# publish, unpublish: open the console to the network, or close it again, on an installed
# node. Touches the console's address only: never the operator, authd's image or the console,
# which may have been updated since.
case "${1:-}" in publish|unpublish)
  [ -f "$state/node-zero.done" ] || { say "the first boot has not finished"; exit 1; }
  [ -f "$b/console.conf" ] || { say "this console has no name: it cannot be published"; exit 1; }
  umask 077
  [ "$1" = publish ] && v=true || v=false
  sed -i "s/^publish=.*/publish=$v/" "$b/console.conf"
  read_conf
  serve_console
  k -n cluster-control set env deployment/cluster-control-auth "RP_ORIGIN=$origin"
  k -n cluster-control rollout status deployment/cluster-control-auth --timeout=600s
  say "done: console on $origin"
  exit 0 ;;
esac
[ -f "$state/node-zero.done" ] && { say "already done"; exit 0; }
umask 077
mkdir -p "$state"
read_conf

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
retry 60 k get --raw /readyz >/dev/null
retry 60 k wait --for=condition=Ready node --all --timeout=10s

say "installing cert-manager"
retry 12 k apply -f "$b/cert-manager.yaml"
for d in cert-manager cert-manager-cainjector cert-manager-webhook; do
  k -n cert-manager rollout status "deployment/$d" --timeout=600s
done

say "installing the operator"
retry 30 k apply --server-side --force-conflicts -f "$b/operator.yaml"
k -n hearthrack-system rollout status deployment/hearthrack-controller-manager --timeout=600s

say "installing authd and the console"
retry 30 k apply -f "$b/console-base.yaml"
k -n cluster-control create configmap cluster-control-config \
  --from-literal=config.json='{"hearthrackNamespace":"hearthrack-system"}' --dry-run=client -o yaml | k apply -f -
# authd's signing key and challenge key: made here, once, never on the medium, and kept
# only in their Secret (a rerun must not replace what authd already loaded).
keys=$(retry 12 k -n cluster-control get secret hearthrack-auth-keys -o name --ignore-not-found)
if [ -z "$keys" ]; then
  t=$(mktemp -d "$state/keys.XXXXXX")
  openssl ecparam -genkey -name prime256v1 -noout -out "$t/signing.pem"
  openssl rand -hex 32 >"$t/challenge-hmac"
  k -n cluster-control create secret generic hearthrack-auth-keys \
    --from-file=signing.pem="$t/signing.pem" --from-file=challenge-hmac="$t/challenge-hmac" \
    --dry-run=client -o yaml | k apply -f -
  rm -rf "$t"
fi
# The one-shot admin token: kept in $state until the first administrator exists
# (forget-token below removes it then; authd deletes its own Secret at that moment).
# A failed read is not "no administrator": retry, then stop.
users=$(retry 12 k get hearthusers -A -o name)
if [ -z "$users" ]; then
  [ -s "$state/bootstrap-token" ] || openssl rand -hex 24 >"$state/bootstrap-token"
  k -n cluster-control create secret generic hearthrack-auth-bootstrap \
    --from-file=token="$state/bootstrap-token" --dry-run=client -o yaml | k apply -f -
else
  rm -f "$state/bootstrap-token"
fi
# A passkey is tied to the name (RP_ID), not to the port: publishing later keeps the keys.
sed -e "s#value: localhost\$#value: ${name:-localhost}#" -e "s#value: http://localhost:8080\$#value: $origin#" "$b/authd.yaml" >"$state/authd.yaml"
# A wrong name here would only show when the first administrator enrols a key.
grep -q "value: ${name:-localhost}\$" "$state/authd.yaml" && grep -q "value: $origin\$" "$state/authd.yaml" \
  || { say "the bundle's authd.yaml does not carry the expected origin"; exit 1; }
retry 30 k apply -f "$state/authd.yaml"
k -n cluster-control wait --for=condition=Ready certificate/hearthrack-auth-tls --timeout=600s
k -n cluster-control rollout status deployment/cluster-control-auth --timeout=600s
retry 12 k apply -f "$b/console.yaml"
k -n cluster-control rollout status deployment/cluster-control-ui --timeout=600s

serve_console
touch "$state/node-zero.done"
say "done: console on $origin"
