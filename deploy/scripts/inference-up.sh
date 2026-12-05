#!/usr/bin/env bash
# inference-up.sh — deploy the on-GPU model server that feeds the Inference /
# KV-Cache screens. Renders and applies the `inference` namespace, the model
# server Deployment and its Service.
#
# Engine is selectable:
#   llamacpp (default) — GGUF via llama.cpp. Runs on any CUDA GPU, including
#                        Pascal (e.g. a Tesla P4, sm_6.1).
#   vllm               — vLLM OpenAI server. REQUIRES compute capability >= 7.0,
#                        so it does NOT run on Pascal (see llm-d-up.sh). Kept
#                        selectable for a newer GPU; guarded by a preflight check.
#
# Either way the result speaks the OpenAI API on :8080 and is routed by
# llm-d-up.sh (Inference Gateway + EPP), which selects pods by label app=llamacpp.
#
# Config — all optional env vars:
#   INFER_ENGINE      llamacpp | vllm                 (default: llamacpp)
#   INFER_MODEL       model reference                 (default: per engine, below)
#   INFER_CTX         context length                  (default: 65536)
#   INFER_PARALLEL    llama.cpp slots, sharing -c     (default: 1)
#   INFER_THREADS     CPU threads for expert tensors  (default: 6)
#   INFER_CACHE_SIZE  weight cache size               (default: 30Gi)
#   INFER_CACHE_CLASS storage class of the cache      (default: ceph-rbd)
#   INFER_CACHE_CLAIM claim name of the cache         (default: llamacpp-models)
#   LLAMACPP_NGL      layers to put on the GPU        (default: 99 = all)
#   LLAMACPP_OFFLOAD  tensor-offload args             (default: -ot exps=CPU)
#   LLAMACPP_REASONING_BUDGET  thinking tokens per reply (default: 1024; -1 = unbounded, 0 = off)
#   LLAMACPP_REASONING_BUDGET_MESSAGE  text injected when the budget runs out
#                     (default: none; one argument, spaces allowed)
#   LLAMACPP_EXTRA_ARGS  extra llama-server flags, appended as-is and split on
#                     whitespace (default: none), e.g. hardware tuning such as
#                     "--threads-batch 18 -b 2048 -ub 2048 -ctk q8_0 -ctv q8_0"
#   LLAMACPP_IMAGE    llama.cpp image                 (default: ghcr.io/ggml-org/llama.cpp:server-cuda)
#   VLLM_IMAGE        vLLM image                      (default: vllm/vllm-openai:latest)
#   VLLM_EXTRA_ARGS   extra vLLM flags                (default: --gpu-memory-utilization 0.9)
#   INFER_RENDER_ONLY 1 = print the manifests instead of applying them
#
# The defaults below are EXAMPLES, not requirements: they were tuned on one
# node with a single 8 GB Pascal card (a Tesla P4, ~7.68 GB usable), a 10-core
# CPU and a cache volume. The measurements quoted next to them are
# from that node. Every one is overridden by the env var named above — set
# the ones that differ for your GPU, CPU and disk rather than editing them.
#
# Values that depend on one site's hardware (offload depth, batch sizes, KV
# cache quantisation, thread counts) belong in that site's own env file, not
# in these defaults: keep the file next to the site's other configuration and
# run `set -a; . ./site.env; set +a; ./inference-up.sh`, so a re-run applies
# the same tuning instead of reverting it to the defaults below.
#
# e.g.  INFER_MODEL=unsloth/Qwen-AgentWorld-35B-A3B-GGUF:UD-Q4_K_M ./inference-up.sh
#       INFER_ENGINE=vllm INFER_MODEL=Qwen/Qwen3-30B-A3B-Instruct-2507 ./inference-up.sh
set -euo pipefail

NS=inference
ENGINE="${INFER_ENGINE:-llamacpp}"
# 4096 starved every agent: llama.cpp splits -c across its slots, so four
# concurrent agents got ~1k tokens each and lost the thread of their own work
# mid-run — malformed output and re-dispatch loops that looked like a bad model.
#
# 65536 is affordable on AgentWorld where 32768 was not on Qwen3-30B-A3B, and
# the reason is the attention layout, not the GPU. The 30B is full attention on
# all 48 layers (4 KV heads x 128 dim) = ~96 KiB of KV cache per token. AgentWorld
# interleaves 3 linear-attention layers per full one, so only 10 of its 40 layers
# hold a growing cache (2 KV heads x 256 dim) = ~20 KiB per token. 65536 tokens
# therefore cost ~1.3 GiB of VRAM here, less than the 30B spent on 16384.
CTX="${INFER_CTX:-65536}"
# Slots share -c, and the P4 serves ~1.4 tok/s: two lanes halve the context
# without buying real concurrency, since a single request already saturates the
# GPU. One slot with the full budget. The cost is that a long mission blocks
# interactive chat for its duration — raise to 2 if that becomes the complaint.
PARALLEL="${INFER_PARALLEL:-1}"
# The container is capped at 6 CPUs, but llama.cpp sizes its thread pool from
# the node's 10 cores unless told otherwise, and then thrashes against its own
# cgroup quota. Keep this equal to the CPU limit below.
THREADS="${INFER_THREADS:-6}"
# 30Gi by default. A PersistentVolumeClaim cannot be shrunk: once the cache PVC
# is bound, a smaller value here makes the apply fail rather than resize, so
# keep INFER_CACHE_SIZE at (or above) what the first run created.
CACHE_SIZE="${INFER_CACHE_SIZE:-30Gi}"
# Upgrading a site whose cache claim is local-path: see the check before apply.
CACHE_CLASS="${INFER_CACHE_CLASS:-ceph-rbd}"
CACHE_CLAIM="${INFER_CACHE_CLAIM:-llamacpp-models}"

say() { echo -e "\n\033[1;35m==>\033[0m $*"; }

# Emits one YAML list item per argument, at the indentation the Deployment needs.
# Each argument becomes a double-quoted YAML scalar, so a backslash or a double
# quote inside it (a free-text reasoning-budget message) is escaped first.
args_yaml() {
  local a
  for a in "$@"; do
    a=${a//\\/\\\\}
    a=${a//\"/\\\"}
    printf '            - "%s"\n' "$a"
  done
}

case "$ENGINE" in
  llamacpp)
    # AgentWorld-35B-A3B: MoE, 256 experts but only 8 per token, so 3B active
    # params — the same active budget the 30B had. -ngl 99 puts the attention /
    # non-expert weights on the GPU and LLAMACPP_OFFLOAD pushes the expert tensors
    # to CPU RAM, which is what lets an ~18.5GB Q4_K_M serve from a 7.68GB P4.
    # --jinja enables the model's own chat template — Qwen3 tool calls need it,
    # and tool calling is what the delegating agents depend on.
    #
    # Offload keeps the experts of the first N layers on the CPU and leaves the
    # rest on the GPU. Measured on the P4 against the previous `-ot exps=CPU`
    # (which offloaded *every* expert and left ~6GB of VRAM idle): VRAM 1539MiB
    # -> 6493MiB, and a delegation call 55s -> 36s cold / 23s warm, with prefill
    # 30s -> 2.3s warm. Raise N if a larger model or context overflows VRAM.
    # Do NOT add `--load-mode none`: it segfaults (exit 139) loading this model.
    #
    # The quant tag is UD-Q4_K_M, not Q4_K_M: unsloth publishes no bare Q4_K_M
    # file for this repo. This name is also the EPP's routing key, so it must
    # stay byte-identical to the model name your application requests.
    MODEL="${INFER_MODEL:-unsloth/Qwen-AgentWorld-35B-A3B-GGUF:UD-Q4_K_M}"
    NGL="${LLAMACPP_NGL:-99}"
    # 36 of AgentWorld's 40 layers. The previous default was 42, sized for the
    # 30B's 48 layers — left as-is it silently clamps to "all", which forfeits
    # the VRAM that AgentWorld's much smaller KV cache frees up. Lower it if
    # nvidia-smi shows headroom after load.
    OFFLOAD="${LLAMACPP_OFFLOAD:--ncmoe 36}"
    # Qwen's thinking ran unbounded and ate the whole output budget before any
    # answer text. 1024 caps it: past the budget llama.cpp forces the end-of-
    # thinking tag and the model answers. Needs a build that accepts N>0
    # (checked on b11277); -1 restores the unbounded default, 0 disables it.
    REASONING_BUDGET="${LLAMACPP_REASONING_BUDGET:-1024}"
    # One argument, never split: the message is free text.
    BUDGET_MESSAGE=()
    if [ -n "${LLAMACPP_REASONING_BUDGET_MESSAGE:-}" ]; then
      BUDGET_MESSAGE=(--reasoning-budget-message "$LLAMACPP_REASONING_BUDGET_MESSAGE")
    fi
    EXTRA_ARGS="${LLAMACPP_EXTRA_ARGS:-}"
    IMAGE="${LLAMACPP_IMAGE:-ghcr.io/ggml-org/llama.cpp:server-cuda}"
    CACHE_ENV="LLAMA_CACHE"
    # $OFFLOAD and $EXTRA_ARGS are intentionally unquoted: they must
    # word-split into separate args.
    # The empty-array guard on BUDGET_MESSAGE keeps bash 3.2 (macOS) from
    # failing `set -u` with "unbound variable" when no message is set.
    # shellcheck disable=SC2086
    ARGS=$(args_yaml -hf "$MODEL" --host 0.0.0.0 --port 8080 \
      -ngl "$NGL" $OFFLOAD --jinja --metrics -c "$CTX" \
      --threads "$THREADS" --parallel "$PARALLEL" $EXTRA_ARGS \
      --reasoning-budget "$REASONING_BUDGET" ${BUDGET_MESSAGE[@]+"${BUDGET_MESSAGE[@]}"})
    ;;
  vllm)
    MODEL="${INFER_MODEL:-Qwen/Qwen3-30B-A3B-Instruct-2507}"
    IMAGE="${VLLM_IMAGE:-vllm/vllm-openai:latest}"
    CACHE_ENV="HF_HOME"
    EXTRA="${VLLM_EXTRA_ARGS:---gpu-memory-utilization 0.9}"
    # Preflight: vLLM needs sm_70+. The GPU operator labels nodes with the
    # compute capability, so refuse early and loudly rather than CrashLoop.
    MAJOR=$(kubectl get nodes -o jsonpath='{.items[*].metadata.labels.nvidia\.com/gpu\.compute\.major}' 2>/dev/null | tr ' ' '\n' | sort -rn | head -1)
    if [ -n "$MAJOR" ] && [ "$MAJOR" -lt 7 ]; then
      echo "ERROR: INFER_ENGINE=vllm needs GPU compute capability >= 7.0, cluster has ${MAJOR}.x (Pascal)." >&2
      echo "       Use INFER_ENGINE=llamacpp on this hardware." >&2
      exit 1
    fi
    # shellcheck disable=SC2086
    ARGS=$(args_yaml --model "$MODEL" --port 8080 --max-model-len "$CTX" $EXTRA)
    ;;
  *)
    echo "ERROR: unknown INFER_ENGINE='$ENGINE' (expected 'llamacpp' or 'vllm')" >&2
    exit 1
    ;;
esac

# With INFER_RENDER_ONLY=1 the manifests go to stdout and nothing is applied,
# so a site can compare what a run would write with what is running
# (`... | kubectl diff -f -`) before letting it restart the model server.
if [ "${INFER_RENDER_ONLY:-0}" = 1 ]; then
  APPLY=(cat)
else
  say "Inference server ($ENGINE, model=$MODEL)"
  APPLY=(kubectl apply -f -)
fi

# The label stays app=llamacpp for both engines on purpose: it is the selector
# the Service, the InferencePool and llm-d-up.sh's EPP all route on. Renaming it
# per engine would silently detach the routing layer.
# A claim cannot change class. Refuse before anything is applied: the Deployment
# comes first in the stream and would be changed before the claim is rejected.
if [ "${INFER_RENDER_ONLY:-0}" != 1 ]; then
  current=$(kubectl -n "$NS" get pvc "$CACHE_CLAIM" --ignore-not-found -o jsonpath='{.spec.storageClassName}')
  if [ -n "$current" ] && [ "$current" != "$CACHE_CLASS" ]; then
    echo "claim $CACHE_CLAIM is of class $current, not $CACHE_CLASS: set INFER_CACHE_CLAIM to a new name and copy the weights, or INFER_CACHE_CLASS=$current" >&2
    exit 1
  fi
fi

"${APPLY[@]}" <<YAML
apiVersion: v1
kind: Namespace
metadata: { name: ${NS} }
---
apiVersion: apps/v1
kind: Deployment
metadata: { name: llamacpp, namespace: ${NS}, labels: { app: llamacpp } }
spec:
  replicas: 1
  selector: { matchLabels: { app: llamacpp } }
  # Single GPU + replicas:1: RollingUpdate would surge a second pod that waits
  # forever for the one GPU the old pod still holds. Recreate frees it first.
  strategy: { type: Recreate }
  template:
    metadata: { labels: { app: llamacpp, engine: ${ENGINE} } }
    spec:
      runtimeClassName: nvidia
      containers:
        - name: server
          image: ${IMAGE}
          args:
${ARGS}
          ports: [{ containerPort: 8080, name: http }]
          env:
            - { name: ${CACHE_ENV}, value: /models }
          resources:
            limits: { nvidia.com/gpu: 1 }
          volumeMounts: [{ name: models, mountPath: /models }]
          readinessProbe:
            httpGet: { path: /health, port: 8080 }
            initialDelaySeconds: 20
            periodSeconds: 10
            failureThreshold: 120
      volumes:
        - name: models
          # On Ceph: a download of tens of GB to the system disk, next to etcd,
          # stalled writeback long enough to panic the node. Ceph keeps three
          # copies, so size the pool for 3x CACHE_SIZE.
          # A PVC, not an emptyDir: an emptyDir dies with the pod, so every
          # restart re-downloaded ~18.5GB and left the assistant without
          # inference for ~25 minutes.
          # An existing claim cannot change class: set CACHE_CLAIM to a new
          # name and copy the weights over.
          persistentVolumeClaim: { claimName: ${CACHE_CLAIM} }
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: { name: ${CACHE_CLAIM}, namespace: ${NS} }
spec:
  accessModes: [ReadWriteOnce]
  storageClassName: ${CACHE_CLASS}
  resources:
    requests: { storage: ${CACHE_SIZE} }
---
apiVersion: v1
kind: Service
metadata: { name: llamacpp, namespace: ${NS} }
spec:
  selector: { app: llamacpp }
  ports: [{ port: 8080, targetPort: 8080, name: http }]
YAML
