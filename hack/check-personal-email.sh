#!/usr/bin/env bash
# Fails when a commit message or an added line of BASE..HEAD holds a personal
# email address (consumer mailbox providers). Prints the commit and the
# provider only, never the address itself.
set -euo pipefail

base=${1:?base sha}
head=${2:?head sha}

providers='gmail\.com|googlemail\.com|outlook\.[a-z.]+|hotmail\.[a-z.]+|live\.[a-z.]+|yahoo\.[a-z.]+|icloud\.com|me\.com|proton\.me|protonmail\.com|free\.fr|orange\.fr|wanadoo\.fr|laposte\.net|sfr\.fr|gmx\.[a-z]+|aol\.com'
re="[A-Za-z0-9._%+-]+@(${providers})\\b"

bad=0
for c in $(git rev-list "$base..$head"); do
  if git log -1 --format='%an%n%ae%n%cn%n%ce%n%B' "$c" | grep -qiE "$re"; then
    echo "::error::Commit $(git log -1 --format='%h %s' "$c") holds a personal email address (author, committer or message)"
    bad=1
  fi
done

if git diff "$base...$head" --unified=0 --no-color | grep -E '^\+[^+]' | grep -qiE "$re"; then
  echo "::error::The diff adds a personal email address"
  bad=1
fi
exit $bad
