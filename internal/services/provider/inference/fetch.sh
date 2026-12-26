# Puts the files of one Hugging Face revision in llama.cpp's cache, beside those there:
# nothing of the cache is removed or replaced, refs/main included. It checks the room
# first, resumes what a run before it left, and links files in only once all are checked.
#
# In: HF, REPO, REVISION, FILES (separated by spaces), CACHE, MARGIN_MIB, RESULT, and
# RATE if the download is to be slowed, in MiB per second.
set -eu

say() {
	echo "$*"
	echo "$*" >"$RESULT"
}
die() {
	say "$*"
	exit 1
}
bytes() { stat -Lc %s "$1" 2>/dev/null || echo 0; }
field() { printf '%s\n' "$head" | tr -d '\r"' | sed -n "s/^$1: *//Ip" | head -n 1; }

dir=$CACHE/models--$(echo "$REPO" | sed 's|/|--|')
snapshot=$dir/snapshots/$REVISION
mkdir -p "$dir/blobs" "$dir/snapshots" || die "the volume cannot be written to"

# What there is to fetch.
need=0
list=
for f in $FILES; do
	head=$(curl -sSfI --connect-timeout 20 --max-time 60 --retry 5 "$HF/$REPO/resolve/$REVISION/$f") ||
		die "Hugging Face does not give $f of $REPO at $REVISION; nothing was downloaded"
	size=$(field x-linked-size)
	sha=$(field x-linked-etag)
	[ "$(field x-repo-commit)" = "$REVISION" ] && expr "$size" : '[0-9]\{1,15\}$' >/dev/null &&
		expr "$sha" : '[0-9a-f]\{64\}$' >/dev/null ||
		die "Hugging Face gives no size and checksum for $f at $REVISION; nothing was downloaded"
	if [ ! -e "$snapshot/$f" ] && [ ! -e "$dir/blobs/$sha" ]; then
		got=$(bytes "$dir/blobs/$sha.hearthrack")
		[ "$got" -ge "$size" ] || need=$((need + size - got))
	fi
	list="$list $f:$size:$sha"
done

if [ "$need" -gt 0 ]; then
	set -- $(df -Pk "$CACHE" | tail -n 1)
	free=$(($4 / 1024))
	need=$((need / 1048576 + 1))
	[ "$free" -ge $((need + MARGIN_MIB)) ] ||
		die "not enough room: $need MiB to download, $MARGIN_MIB to leave free, and the volume has $free; nothing was downloaded"
fi

for item in $list; do
	f=${item%%:*} sha=${item##*:} size=${item#*:}
	size=${size%:*}
	blob=$dir/blobs/$sha
	at=$blob
	[ ! -e "$snapshot/$f" ] || at=$snapshot/$f
	if [ ! -e "$at" ]; then
		at=$blob.hearthrack
		tries=0
		while [ "$(bytes "$at")" -lt "$size" ]; do
			tries=$((tries + 1))
			[ "$tries" -le 20 ] || die "the download of $f keeps failing; approve it again to resume"
			curl -sSfL ${RATE:+--limit-rate "${RATE}M"} --connect-timeout 20 --speed-limit 1024 --speed-time 60 -C - -o "$at" \
				"$HF/$REPO/resolve/$REVISION/$f" || sleep "${PAUSE:-15}"
		done
	fi
	echo "checking $f"
	if [ "$(bytes "$at")" != "$size" ] || ! echo "$sha  $at" | sha256sum -c --status; then
		# Only what this script downloaded is its own to remove.
		[ "$at" != "$blob.hearthrack" ] || rm -f "$at"
		die "$f is not the file Hugging Face has at $REVISION"
	fi
	[ "$at" != "$blob.hearthrack" ] || mv "$at" "$blob"
done

for item in $list; do
	f=${item%%:*} sha=${item##*:}
	[ ! -e "$snapshot/$f" ] || continue
	up=../..$(echo "/$f" | sed 's|/[^/]*|/..|g; s|/\.\.$||')
	mkdir -p "$(dirname "$snapshot/$f")" && ln -s "$up/blobs/$sha" "$snapshot/$f" || die "the volume cannot be written to"
done
say "ready"
