#!/usr/bin/env bash
# Fails if an image built by hack/build-iso.sh carries secret material.
# Checks what Frame writes into the image (the two GRUB configs and, when a seed
# directory is given, the served autoinstall files) for private keys, k3s join
# tokens and password-shaped values. Usage:
#   hack/check-iso-secrets.sh <image.iso> [seed-dir]
set -euo pipefail
iso=${1:?usage: check-iso-secrets.sh <image.iso> [seed-dir]}
seed=${2:-}
work=$(mktemp -d); trap 'rm -rf "$work"' EXIT

for f in /boot/grub/grub.cfg /boot/grub/loopback.cfg; do
  xorriso -osirrox on -indev "$iso" -extract "$f" "$work/$(basename "$f")" >/dev/null 2>&1 || true
done
[ -s "$work/grub.cfg" ] || { echo "check-iso-secrets: no grub.cfg in $iso" >&2; exit 1; }
grep -q 'autoinstall' "$work/grub.cfg" || { echo "check-iso-secrets: grub.cfg carries no autoinstall argument: not one of our images" >&2; exit 1; }

# The guided-installer image (build-installer-iso.sh) carries its seed inside the ISO: read it too, so
# the "Secours" entry and the units that start it are checked like the installer's own.
xorriso -osirrox on -indev "$iso" -extract /server/user-data "$work/iso-user-data" >/dev/null 2>&1 || true
# The rescue entry must be a boot entry of its own and must never auto-install.
if grep -q 'hearthrack.mode=rescue' "$work/grub.cfg"; then
  [ "$(grep -c 'hearthrack.mode=rescue' "$work/grub.cfg")" = 1 ] || { echo "check-iso-secrets: more than one rescue entry in grub.cfg" >&2; exit 1; }
  ! grep 'hearthrack.mode=rescue' "$work/grub.cfg" | grep -q autoinstall || { echo "check-iso-secrets: the rescue entry carries autoinstall" >&2; exit 1; }
  grep -q 'frame-rescue.service' "$work/iso-user-data" 2>/dev/null || { echo "check-iso-secrets: a rescue entry but no frame-rescue service in the seed" >&2; exit 1; }
  # The rescue menu is a console and nothing else: no listener, no remote shell, no download in its unit.
  if sed -n '/frame-rescue.service/,/^runcmd:/p' "$work/iso-user-data" | grep -qEi 'curl|wget|sshd|--listen|nc -l'; then
    echo "check-iso-secrets: the rescue unit opens a listener or fetches code" >&2; exit 1
  fi
fi

targets=("$work"/*)
if [ -n "$seed" ]; then
  [ -s "$seed/user-data" ] || { echo "check-iso-secrets: $seed/user-data missing or empty: refusing to call an unchecked seed clean" >&2; exit 1; }
  targets+=("$seed"/*)
fi

# PRIVATE KEY blocks; k3s join tokens (K10<hash>::server:<secret>); any
# token=/password= style assignment in a boot line.
bad=0
for f in "${targets[@]}"; do
  [ -f "$f" ] || continue
  # -q: the match itself is a secret, never print the line.
  if grep -qEi -e 'PRIVATE KEY' -e 'K10[0-9a-f]{20,}::' -e '(k3s_token|join[_-]?token|--token)[ =]+[^ ]+' "$f"; then
    echo "check-iso-secrets: secret-shaped content in $(basename "$f") (line not shown)" >&2; bad=1
  fi
  # Payloads Frame writes base64-encoded in late-commands: decode and look too.
  for b in $(grep -oE "echo '[A-Za-z0-9+/=]{16,}' \| base64 -d" "$f" | grep -oE "[A-Za-z0-9+/=]{16,}"); do
    if printf %s "$b" | base64 -d 2>/dev/null | grep -qEi -e 'PRIVATE KEY' -e 'K10[0-9a-f]{20,}::' -e '(k3s_token|join[_-]?token)[ =:]+[^ ]+'; then
      echo "check-iso-secrets: secret-shaped content in a base64 payload of $(basename "$f")" >&2; bad=1
    fi
  done
done
# The only password in a seed is the locked, throwaway hash the identity section
# needs; anything else shaped like a hash would be a leak.
if [ -n "$seed" ]; then
  n=$(grep -ho '\$[0-9a-z]\+\$[./A-Za-z0-9]\+\$[./A-Za-z0-9]\+' "$seed"/* 2>/dev/null | sort -u | wc -l)
  [ "$n" -le 1 ] || { echo "check-iso-secrets: $n distinct password hashes in the seed, expected the single locked one" >&2; bad=1; }
fi
[ $bad = 0 ] && echo "check-iso-secrets: clean ($(basename "$iso"))"
exit $bad
