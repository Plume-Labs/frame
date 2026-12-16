#!/usr/bin/env bash
# Which kernels can a GPU node run with the precompiled NVIDIA driver? Read-only.
#   gpu-kernel-check.sh                        newest published kernels
#   gpu-kernel-check.sh 6.8.0-155-generic ...  exit 1 if one has no image
# BRANCH and OS default to those of deploy/kubernetes/base/nvidiadriver-580.yaml.
set -euo pipefail
BRANCH="${BRANCH:-580}" OS="${OS:-ubuntu24.04}" python3 -I - "$@" <<'PY'
import json, os, re, sys, urllib.request
branch, distro = os.environ["BRANCH"], os.environ["OS"]

def get(url, token=None):
    headers = {"Authorization": "Bearer " + token} if token else {}
    return json.load(urllib.request.urlopen(urllib.request.Request(url, headers=headers), timeout=30))

token = get("https://nvcr.io/proxy_auth?scope=repository:nvidia/driver:pull")["token"]
tags, last = set(), ""
while True:
    page = get(f"https://nvcr.io/v2/nvidia/driver/tags/list?n=1000&last={last}", token)["tags"] or []
    if not page or page[-1] == last:
        break
    tags.update(page)
    last = page[-1]

wanted = sys.argv[1:]
if not wanted:
    pattern = re.compile(rf"{branch}-(\d[\d.]*-(\d+)-generic)-{re.escape(distro)}$")
    found = sorted((int(m[2]), m[1]) for m in map(pattern.match, tags) if m)
    print("\n".join(kernel for _, kernel in found[-8:]) or "no image found")
    sys.exit(0 if found else 1)
missing = [k for k in wanted if f"{branch}-{k}-{distro}" not in tags]
for k in wanted:
    print(f"{k}: {'NO IMAGE' if k in missing else 'ok'} ({branch}-{k}-{distro})")
sys.exit(1 if missing else 0)
PY
