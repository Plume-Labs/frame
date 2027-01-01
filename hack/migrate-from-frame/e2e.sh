#!/usr/bin/env bash
# Proves hack/migrate-from-frame on a throwaway Kind cluster: installs a version
# of the former name, stores objects and runs workloads, migrates, installs this
# tree, rolls back, migrates again and cleans up. At each step the workloads,
# volumes and accounts are the same objects, by UID.
#
#   hack/migrate-from-frame/e2e.sh <git ref of the old version>
#
# Same needs as hack/upgrade-e2e.sh, which runs it. Not proven here: GPUs, Ceph,
# BMCs, the real PostgreSQL operator (its kind is faked), the console, the agent.
set -euo pipefail
umask 077

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$root"
from="$(git rev-parse --verify "${1:?usage: $0 <git ref>}^{commit}")"
CLUSTER="${UPGRADE_CLUSTER:-hearthrack-migrate}"
CERT_MANAGER_VERSION="${CERT_MANAGER_VERSION:-v1.20.2}"
KIND="${KIND:-kind}"
PAUSE=registry.k8s.io/pause:3.10

tmp="$(mktemp -d)"
export KUBECONFIG="$tmp/kubeconfig"
prev="$tmp/prev"
k() { kubectl "$@"; }
log() { printf '\n==> %s\n' "$*"; }
fail() { echo "migrate-e2e: $*" >&2; exit 1; }
cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then
    k get pods -A >&2 || true
    for ns in frame-system hearthrack-system; do k -n "$ns" logs -l control-plane=controller-manager --tail=60 >&2 || true; done
  fi
  git worktree remove --force "$prev" >/dev/null 2>&1 || true
  if [ -z "${UPGRADE_KEEP_CLUSTER:-}" ]; then "$KIND" delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true; else cp "$KUBECONFIG" "${UPGRADE_KEEP_CLUSTER}"; fi
  rm -rf "$tmp"
  exit "$status"
}
trap cleanup EXIT

wait_for() {
  local what="$1"
  shift
  for _ in $(seq 1 90); do
    "$@" >/dev/null 2>&1 && return
    sleep 2
  done
  "$@" || true
  fail "timed out waiting for ${what}"
}
retry_apply() { # stdin; the webhook may answer a moment after the rollout
  cat >"$tmp/apply.yaml"
  for _ in $(seq 1 30); do
    if k apply "$@" -f "$tmp/apply.yaml" >/dev/null 2>"$tmp/apply.err"; then return; fi
    sleep 2
  done
  cat "$tmp/apply.err" >&2
  fail "could not apply $tmp/apply.yaml"
}
ready() { [ "$(k -n "$3" get "$1" "$2" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" = "True" ]; }
reason() { [ "$(k -n "$3" get "$1" "$2" -o jsonpath='{.status.conditions[?(@.type=="Ready")].reason}')" = "$4" ]; }

log "Old version: $(git log -1 --format='%h %s' "$from")"
git worktree add --detach "$prev" "$from" >/dev/null
IMG_PREV="${UPGRADE_IMG_PREFIX:-}hearthrack-controller:migrate-prev"
IMG_NEXT="${UPGRADE_IMG_PREFIX:-}hearthrack-controller:migrate-next"
docker build -q -f "$prev/Dockerfile.controller" -t "$IMG_PREV" "$prev"
docker build -q -f Dockerfile.controller -t "$IMG_NEXT" .
go build -o "$tmp/migrate" ./hack/migrate-from-frame
make -s kustomize
export KUSTOMIZE="$root/bin/kustomize"

log "Creating Kind cluster '$CLUSTER'"
"$KIND" delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
# Two nodes, not the demo's four: they share the host's inotify instances.
"$KIND" create cluster --name "$CLUSTER" --kubeconfig "$KUBECONFIG" --config - <<'YAML'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes: [{role: control-plane}, {role: worker}]
YAML
# One at a time: with podman, two images loaded together get the same content.
for img in "$IMG_PREV" "$IMG_NEXT"; do "$KIND" load docker-image --name "$CLUSTER" "$img"; done
k apply -f "https://github.com/cert-manager/cert-manager/releases/download/${CERT_MANAGER_VERSION}/cert-manager.yaml" >/dev/null
for d in cert-manager cert-manager-cainjector cert-manager-webhook; do k -n cert-manager rollout status "deployment/$d" --timeout=180s; done

old_up() {
  "$prev/hack/render-overlay.sh" default "$IMG_PREV" | k apply -f - >/dev/null
  k -n frame-system scale deployment/frame-controller-manager --replicas=1 >/dev/null
  k -n frame-system rollout status deployment/frame-controller-manager --timeout=240s
}
new_up() {
  hack/render-overlay.sh default "$IMG_NEXT" | k apply -f - >/dev/null
  k -n hearthrack-system scale deployment/hearthrack-controller-manager --replicas=1 >/dev/null
  k -n hearthrack-system rollout status deployment/hearthrack-controller-manager --timeout=240s
}

log "Installing the old version and its objects"
old_up
node="$CLUSTER-worker"
k create namespace apps >/dev/null
k create namespace cluster-control >/dev/null
k label namespace apps frame.plume-labs.io/service-class=HIGH frame.plume-labs.io/job-secrets=allowed >/dev/null
k label node "$node" frame.plume-labs.io/ci-runner=true >/dev/null
# A request left on a node must never be handed to the new agent.
k annotate node "$node" frame.plume-labs.io/tuning-approved=1 frame.plume-labs.io/disk-wipe-result='{"id":"old"}' >/dev/null
k apply -f - >/dev/null <<'YAML'
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: postgresqls.acid.zalan.do}
spec:
  group: acid.zalan.do
  scope: Namespaced
  names: {kind: postgresql, listKind: postgresqlList, plural: postgresqls, singular: postgresql}
  versions:
    - name: v1
      served: true
      storage: true
      schema: {openAPIV3Schema: {type: object, x-kubernetes-preserve-unknown-fields: true}}
YAML
k wait --for=condition=Established crd/postgresqls.acid.zalan.do >/dev/null
sed "s#CLUSTER_NAME#${CLUSTER}#g" "$prev/hack/demo/seed.yaml" | retry_apply
retry_apply <"$prev/hack/demo/workloads.yaml"
for pc in critical high medium low; do wait_for "PriorityClass frame-$pc" k get priorityclass "frame-$pc"; done
retry_apply <"$prev/hack/demo/jobs.yaml"
retry_apply --as=e2e --as-group=system:masters <<'YAML'
apiVersion: frame.plume-labs.io/v1beta1
kind: FrameUser
metadata: {name: ada-example-test, namespace: cluster-control}
spec: {email: ada@example.test, role: admin, passwordAuth: enabled}
YAML
k -n cluster-control patch frameuser ada-example-test --subresource=status --type=merge -p '{"status":{"passwordHash":"argon2id$KEEP","credentials":[{"id":"Y3JlZA","publicKey":"cHVi","signCount":7,"addedAt":"2026-01-01T00:00:00Z"}]}}' >/dev/null
retry_apply <<YAML
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: frame-manager-secret-writer, namespace: apps}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: frame-manager-secret-writer}
subjects: [{kind: ServiceAccount, name: frame-controller-manager, namespace: frame-system}]
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: chat-models, namespace: apps}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: adopted, namespace: apps, annotations: {services.plume-labs.io/allow-adoption: "true"}}
spec:
  strategy: {type: Recreate}
  selector: {matchLabels: {app: adopted}}
  template:
    metadata: {labels: {app: adopted}}
    spec:
      containers: [{name: server, image: $PAUSE, volumeMounts: [{name: m, mountPath: /models}]}]
      volumes: [{name: m, persistentVolumeClaim: {claimName: chat-models}}]
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: cluster-control-auth, namespace: cluster-control}
spec:
  replicas: 2
  selector: {matchLabels: {app: cluster-control, component: auth}}
  template:
    metadata: {labels: {app: cluster-control, component: auth}}
    spec: {containers: [{name: authd, image: $PAUSE}]}
---
apiVersion: v1
kind: Secret
metadata: {name: frame-auth-keys, namespace: cluster-control}
stringData: {signing-key: not-a-real-key}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: site-settings, namespace: frame-system}
data: {a: b}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: team, namespace: apps}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: frame-framejob-viewer-role}
subjects: [{apiGroup: rbac.authorization.k8s.io, kind: Group, name: "frame:viewers"}]
---
apiVersion: v1
kind: Secret
metadata: {name: bmc-a, namespace: frame-system}
stringData: {username: u, password: p}
---
apiVersion: v1
kind: Secret
metadata: {name: frame-ceph-dashboard, namespace: frame-system}
stringData: {username: u, password: p}
---
apiVersion: acid.zalan.do/v1
kind: postgresql
metadata: {name: demo-db, namespace: apps}
spec:
  teamId: demo
  numberOfInstances: 1
  postgresql: {version: "18"}
  volume: {size: 1Gi, storageClass: standard}
  users: {demo: []}
  databases: {demo: demo}
---
apiVersion: frame.plume-labs.io/v1beta1
kind: FrameStorage
metadata: {name: made-here}
spec: {type: local-path, storageClassName: made-here, content: [scratch]}
---
apiVersion: frame.plume-labs.io/v1beta1
kind: FrameRelease
metadata: {name: v9.9.9, namespace: frame-system, annotations: {frame.plume-labs.io/quarantined: tampered}}
spec: {version: 9.9.9, channel: beta, images: {controller: "registry.example/c@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}
---
apiVersion: frame.plume-labs.io/v1beta1
kind: FrameTask
metadata: {name: t1, namespace: frame-system}
spec: {user: ada@example.test, verb: patch, target: {resource: nodes, name: node-a}}
---
apiVersion: frame.plume-labs.io/v1beta1
kind: FrameInstall
metadata: {name: done, namespace: frame-system}
spec:
  machineRef: none
  hostname: gone
  confirmSerial: X
  sshKeyRef: none
  layout: {kind: single-disk, disks: [{byID: /dev/disk/by-id/none, sizeBytes: 64000000000}]}
  cluster: {mode: init, k3sVersion: v1.33.0+k3s1}
  network: {address: 192.0.2.50/24, gateway: 192.0.2.1, dns: [192.0.2.1]}
YAML
sed '1,/^---$/d' "$prev/config/samples/services_v1beta1_frameservice_adopted.yaml" | retry_apply # the model example-moe
pg_uid="$(k -n apps get postgresql demo-db -o jsonpath='{.metadata.uid}')"
retry_apply <<YAML
apiVersion: services.plume-labs.io/v1beta1
kind: FrameService
metadata: {name: owned, namespace: apps}
spec: {type: inference, serviceClass: HIGH, parameters: {model: llama-3.1-8b-instruct, contextLength: "8192", modelCache: chat-models}}
---
apiVersion: services.plume-labs.io/v1beta1
kind: FrameService
metadata: {name: adopted, namespace: apps}
spec: {type: inference, parameters: {model: example-moe, modelCache: chat-models, adopt: "true"}}
---
apiVersion: services.plume-labs.io/v1beta1
kind: FrameService
metadata: {name: demo-db, namespace: apps}
spec: {type: postgres, parameters: {adoptUID: $pg_uid, instances: "1", volumeSize: 1Gi, storageClass: standard, binding: none}}
YAML
wait_for "the owned Deployment" k -n apps get deployment owned
wait_for "the owned StorageClass" k get storageclass made-here
k -n apps rollout status deployment/adopted --timeout=180s
wait_for "the claimed database" sh -c "kubectl -n apps get postgresql demo-db -o jsonpath='{.metadata.labels}' | grep -q frameservice"
wait_for "the finished install" sh -c "kubectl -n frame-system get frameinstall done -o jsonpath='{.status.phase}' | grep -q Failed"
wait_for "the finished job" reason framejob demo-nightly-report frame-system Completed
wait_for "the failed job" reason framejob demo-flaky-etl frame-system Failed
wait_for "node Online" reason framenode "$node" frame-system Online
# A volume the instance owns, as a placed one does.
svc_uid="$(k -n apps get frameservice owned -o jsonpath='{.metadata.uid}')"
retry_apply <<YAML
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: owned-cache
  namespace: apps
  ownerReferences: [{apiVersion: services.plume-labs.io/v1beta1, kind: FrameService, name: owned, uid: $svc_uid, controller: true, blockOwnerDeletion: true}]
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}
YAML

# objects: the UID of all that must stay the same object, and the spec whose
# change would restart it.
objects() {
  k get deployments,persistentvolumeclaims,services,secrets -n apps -o json | jq -r '.items[] | [.kind, .metadata.name, .metadata.uid] | @tsv'
  k get postgresql demo-db -n apps -o json | jq -r '[.kind, .metadata.uid, .metadata.generation] | @tsv'
  k get deployment adopted -n apps -o json | jq -r '["template", (.spec.template | tojson)] | @tsv'
  k get pods -n apps -l app=adopted -o json | jq -r '.items[] | [.kind, .metadata.name, .metadata.uid] | @tsv'
  k get storageclass made-here -o json | jq -r '[.kind, .metadata.name, .metadata.uid] | @tsv'
  k get jobs.batch -A -o json | jq -r '.items[] | [.kind, .metadata.name, .metadata.uid] | @tsv'
}
same() {
  objects | sort >"$tmp/now"
  diff -u "$tmp/before" "$tmp/now" || fail "something was recreated or restarted: $1"
  echo "same $(wc -l <"$tmp/now") objects after: $1"
}
migrate() { "$tmp/migrate" -backup "$tmp/backup" -context "kind-$CLUSTER" "$@"; }
# cut_at STEP LINE: kill the step as it writes what LINE says, and be sure it was killed.
cut_at() {
  "$tmp/migrate" -backup "$tmp/backup" -context "kind-$CLUSTER" -apply "$1" >"$tmp/cut" 2>&1 &
  local pid=$! status=0
  until grep -q -- "^- $2" "$tmp/cut"; do kill -0 "$pid" 2>/dev/null || break; done
  kill -KILL "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || status=$?
  [ "$status" = 137 ] || { cat "$tmp/cut"; fail "$1 ended with $status before it could be cut at: $2"; }
  echo "cut at: $(grep '^- ' "$tmp/cut" | tail -1)"
}

log "Unfinished work is refused"
k apply -k config/crd >/dev/null
for crd in $(k get crd -o name | grep 'hearthrack.com$'); do k wait --for=condition=Established "$crd" >/dev/null; done
k get crd -o json | jq -r '.items[] | select(.metadata.name | endswith("plume-labs.io")) | .metadata.name' | while read -r c; do
  k patch crd "$c" --subresource=status --type=merge -p '{"status":{"storedVersions":["v1beta1"]}}' >/dev/null
done
if migrate -apply move >"$tmp/refused"; then fail "a running job did not stop the move"; fi
grep -q 'FrameJob frame-system/demo-training-run is not finished' "$tmp/refused" || { cat "$tmp/refused"; fail "refused for another reason"; }
k -n frame-system get deployment frame-controller-manager -o jsonpath='{.spec.replicas}' | grep -qx 1 || fail "a refused move stopped the manager"
k -n frame-system delete framejob demo-training-run --wait=true >/dev/null
objects | sort >"$tmp/before"

log "The dry run writes nothing"
migrate move >"$tmp/dry"
grep -q 'would create HearthUser cluster-control/ada-example-test' "$tmp/dry" || { cat "$tmp/dry"; fail "the dry run does not say what it would do"; }
if k get namespace hearthrack-system >/dev/null 2>&1 || [ -e "$tmp/backup" ] || [ "$(k get hearthnodes,hearthusers -A -o name | wc -l)" != 0 ]; then fail "the dry run wrote something"; fi

if migrate -apply rollback >"$tmp/early" 2>&1; then fail "a rollback was accepted with nothing to roll back"; fi
grep -q 'nothing to roll back' "$tmp/early" || { cat "$tmp/early"; fail "the rollback stopped for another reason"; }

log "Moving, cut short, then taken up again"
for at in 'stop Deployment frame-system/frame-controller-manager' 'create HearthNode' 'create SchedulingPolicy' 'create Secret' 'update .*: .*owner'; do cut_at move "$at"; done
migrate -apply move >"$tmp/resumed"
grep -q '^- update .*owner' "$tmp/resumed" || { cat "$tmp/resumed"; fail "nothing was left to do after the cuts: they proved nothing"; }
grep -q 'ConfigMap frame-system/site-settings' "$tmp/resumed" || { cat "$tmp/resumed"; fail "what stays in the old namespace is not listed"; }
migrate -apply move | grep '^- ' && fail "a finished move still writes"
same "the move"
if k get pods -n frame-system -l control-plane=controller-manager -o name | grep -q .; then fail "the old manager still runs"; fi

moved() { # what must be true of the copies
  [ "$(k -n cluster-control get hearthuser ada-example-test -o jsonpath='{.status.passwordHash} {.status.credentials[0].signCount}')" = 'argon2id$KEEP 7' ] || fail "the account lost its password or key"
  [ "$(k -n apps get deployment owned -o jsonpath='{.metadata.ownerReferences[*].uid}')" = "$(k -n apps get hearthservice owned -o jsonpath='{.metadata.uid}')" ] || fail "the Deployment has not changed owner"
  [ "$(k get storageclass made-here -o jsonpath='{.metadata.ownerReferences[*].uid}')" = "$(k get hearthstorage made-here -o jsonpath='{.metadata.uid}')" ] || fail "the StorageClass has not changed owner"
  [ "$(k -n hearthrack-system get hearthinstall "done" -o jsonpath='{.status.phase}')" = Failed ] || fail "the finished install lost its phase"
  k -n hearthrack-system get hearthrelease v9.9.9 -o jsonpath='{.metadata.annotations}' | grep -q '"hearthrack.com/quarantined":"tampered"' || fail "the quarantine is lost"
  [ "$(k get hearthjobs -A -o name | wc -l)" = 0 ] || fail "a job was copied: it could run again"
  [ "$(k get node "$node" -o json | jq -r '.metadata.labels["hearthrack.com/ci-runner"] + .metadata.labels["hearthrack.com/service-class"]')" = trueHIGH ] || fail "the node lacks its new labels"
  k get node "$node" -o json | jq -e '.metadata.annotations | has("hearthrack.com/tuning-approved") or has("hearthrack.com/disk-wipe-result") | not' >/dev/null || fail "a request was handed to the new agent"
  for s in hearthrack-system/bmc-a:frame-system/bmc-a hearthrack-system/hearthrack-ceph-dashboard:frame-system/frame-ceph-dashboard cluster-control/hearthrack-auth-keys:cluster-control/frame-auth-keys; do
    a="${s%%:*}" b="${s##*:}"
    [ "$(k -n "${a%/*}" get secret "${a#*/}" -o jsonpath='{.data}')" = "$(k -n "${b%/*}" get secret "${b#*/}" -o jsonpath='{.data}')" ] || fail "Secret $a is not $b"
  done
}
# A site's own binding works under the new names, once the new roles are there.
team_reads() { [ "$(k auth can-i list hearthjobs.hearthrack.com -n apps --as=x --as-group=hearthrack:viewers)" = yes ]; }
settled() { # the new version, once it has looked at everything
  wait_for "node Online" reason hearthnode "$node" hearthrack-system Online
  for p in critical high medium low; do wait_for "policy demo-$p applied" ready schedulingpolicy.hearthrack.com "demo-$p" hearthrack-system; done
  wait_for "the new nodeSelector on the owned Deployment" sh -c "kubectl -n apps get deployment owned -o jsonpath='{.spec.template.spec.nodeSelector}' | grep -q hearthrack.com/service-class"
  wait_for "the database's service" sh -c "kubectl -n apps get hearthservice demo-db -o jsonpath='{.status.conditions[0].reason}' | grep -qE 'NotRunning|Running'"
  wait_for "the team's rights" team_reads
  sleep 20 # a controller that disagreed would have acted by now
}
moved

log "Installing this version"
new_up
settled
moved
same "the new version's first passes"

log "Rolling back"
migrate -apply rollback | tail -4
old_up
wait_for "node Online under the old version" reason framenode "$node" frame-system Online
wait_for "the old nodeSelector back" sh -c "kubectl -n apps get deployment owned -o jsonpath='{.spec.template.spec.nodeSelector}' | grep -q frame.plume-labs.io/service-class"
[ "$(k -n apps get deployment owned -o jsonpath='{.metadata.ownerReferences[*].uid}')" = "$svc_uid" ] || fail "the Deployment has not come back to its first owner"
[ "$(k -n cluster-control get frameuser ada-example-test -o jsonpath='{.status.passwordHash}')" = 'argon2id$KEEP' ] || fail "the old account changed"
k create --dry-run=server -f - >/dev/null 2>"$tmp/hook" <<'YAML' && fail "the old webhooks are not back"
apiVersion: frame.plume-labs.io/v1beta1
kind: FrameUser
metadata: {name: again, namespace: cluster-control}
spec: {email: ada@example.test, role: viewer}
YAML
same "the rollback"

log "Moving again, for good, with what changed in between"
k -n frame-system patch secret bmc-a --type=merge -p '{"stringData":{"password":"changed"}}' >/dev/null
k -n cluster-control patch frameuser ada-example-test --subresource=status --type=merge -p '{"status":{"credentials":[{"id":"Y3JlZA","publicKey":"cHVi","signCount":7,"label":"renamed","addedAt":"2026-01-01T00:00:00Z"}]}}' >/dev/null
migrate -apply move >/dev/null
new_up
settled
moved
same "the second move"
[ "$(k -n cluster-control get hearthuser ada-example-test -o jsonpath='{.status.credentials[0].label}')" = renamed ] || fail "the second move carried the first one's account"

log "An object made since under the old name stops the cleanup"
k apply -f - >/dev/null <<'YAML'
apiVersion: frame.plume-labs.io/v1beta1
kind: FrameTask
metadata: {name: late, namespace: frame-system}
spec: {user: ada@example.test, verb: patch, target: {resource: nodes, name: node-a}}
YAML
if migrate -apply cleanup >"$tmp/late"; then fail "the cleanup deleted an object that was never copied"; fi
grep -q 'FrameTask frame-system/late was never copied' "$tmp/late" || { cat "$tmp/late"; fail "stopped for another reason"; }
k -n frame-system delete frametask late >/dev/null

log "What still belongs to the old names stops the cleanup"
k apply -f - >/dev/null <<YAML
apiVersion: v1
kind: ConfigMap
metadata:
  name: canary
  namespace: apps
  ownerReferences: [{apiVersion: services.plume-labs.io/v1beta1, kind: FrameService, name: owned, uid: $svc_uid}]
YAML
if migrate -apply cleanup >"$tmp/held"; then fail "the cleanup went past an object the old instance owns"; fi
grep -q 'ConfigMap apps/canary belongs to FrameService owned' "$tmp/held" || { cat "$tmp/held"; fail "held for another reason"; }
# And it is a real danger: without the move of owners, the deletion takes the object.
k -n apps patch frameservice owned --type=merge -p '{"metadata":{"finalizers":null}}' >/dev/null
k -n apps delete frameservice owned --cascade=background >/dev/null
wait_for "the canary collected with its owner" sh -c '! kubectl -n apps get configmap canary'
same "the deletion of an old instance whose objects had moved"

log "Cleaning up, cut short: only a cleanup can follow"
cut_at cleanup 'delete FrameNode'
if migrate -apply rollback >"$tmp/late" 2>&1; then fail "a rollback was accepted once a cleanup had begun"; fi
grep -q 'a cleanup has begun' "$tmp/late" || { cat "$tmp/late"; fail "the rollback stopped for another reason"; }
same "the refused rollback"
rm -rf "$tmp/backup" # lost: the cleanup saves what is left, and ends
migrate -apply cleanup | tail -12
wait_for "the old CRDs gone" sh -c '! kubectl get crd -o name | grep plume-labs' # deleted a moment after the call returns
k get nodes,ns,deploy,pvc,secrets,postgresql -A -o json | jq -r '.items[] | select(.metadata.namespace != "frame-system" and .metadata.name != "frame-system") | (.metadata.labels // {}) + (.metadata.annotations // {} | del(.["kubectl.kubernetes.io/last-applied-configuration"])) | keys[]' | grep plume-labs && fail "an old key is left"
sleep 10
moved
same "the cleanup"
k delete namespace frame-system --timeout=120s >/dev/null
diff -u <(grep -v '^Job' "$tmp/before") <(objects | sort | grep -v '^Job') || fail "something went with the old namespace"
k -n hearthrack-system get pods -l control-plane=controller-manager -o json | jq -e '[.items[].status.containerStatuses[]?.restartCount] | add == 0' >/dev/null || fail "the new manager restarted"

log "Migration e2e passed: move, install, rollback, move, cleanup"
