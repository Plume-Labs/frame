#!/usr/bin/env bash
# Fails when a commit message or an added line of BASE..HEAD holds a personal
# email address (consumer mailbox providers). Prints the short commit id
# only, never the address nor the subject.
set -euo pipefail

base=${1:?base sha}
head=${2:?head sha}

{ git rev-parse --verify --quiet "$base^{commit}" && git rev-parse --verify --quiet "$head^{commit}"; } >/dev/null \
  || { echo "::error::Cannot resolve $base..$head"; exit 2; }

providers='gmail\.com|googlemail\.com|outlook\.[a-z.]+|hotmail\.[a-z.]+|live\.[a-z.]+|yahoo\.[a-z.]+|icloud\.com|me\.com|proton\.me|protonmail\.com|free\.fr|orange\.fr|wanadoo\.fr|laposte\.net|sfr\.fr|gmx\.[a-z]+|aol\.com'
re="[A-Za-z0-9._%+-]+@([a-z0-9-]+\\.)*(${providers})\\b"

# grep without -q reads to the end: no SIGPIPE on the producer under pipefail.
found() { grep -iE "$re" >/dev/null; }

bad=0
for c in $(git rev-list "$base..$head"); do
  if git log -1 --format='%an%n%ae%n%cn%n%ce%n%B' "$c" | found; then
    echo "::error::Commit $(git log -1 --format=%h "$c") holds a personal email address (author, committer or message)"
    bad=1
  fi
done

# Own statement so a failing git diff (no merge base) fails the script.
diff=$(git diff "$base...$head" --unified=0 --no-color)
if printf '%s\n' "$diff" | grep -v -e '^+++ b/' -e '^+++ /dev/null' | grep '^+' | found; then
  echo "::error::The diff adds a personal email address"
  bad=1
fi
exit $bad
