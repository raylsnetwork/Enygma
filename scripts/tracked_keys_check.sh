#!/usr/bin/env bash
# make check's tracked-keys-check: the *.key files git tracks are exactly the
# circuits' proving and verifying keys the Makefile's TRACKED_KEYS lists, each
# stored through Git LFS (.gitattributes). It fails naming a tracked *.key the
# list leaves out (a TLS key or the ceremony's signing key committed by
# mistake, or a new circuit's key to add to the list), a listed key git does
# not track (an entry naming nothing), and a listed key .gitattributes does
# not send through LFS. It reads git's file list NUL-separated (-z), so a
# name git would quote is read as it is.
#
#   scripts/tracked_keys_check.sh <tracked key path>...   (make tracked-keys-check)
set -euo pipefail
[ $# -gt 0 ] || { echo "usage: scripts/tracked_keys_check.sh <tracked key path>...  (TRACKED_KEYS is empty)" >&2; exit 2; }

listed=$(printf '%s\n' "$@")
tracked=$(mktemp)
trap 'rm -f "$tracked"' EXIT
git ls-files -z -- '*.key' >"$tracked"

bad=0
while IFS= read -r -d '' f; do
  if ! grep -qxF -- "$f" <<<"$listed"; then
    echo "tracked-keys-check: $f is a tracked *.key that TRACKED_KEYS does not list: a private key committed by mistake? (a new circuit's key goes on the list)" >&2
    bad=1
  fi
done <"$tracked"

for k in "$@"; do
  if ! grep -qzxF -- "$k" "$tracked"; then
    echo "tracked-keys-check: TRACKED_KEYS lists $k, which git does not track" >&2
    bad=1
  elif [ "$(git check-attr filter -- "$k")" != "$k: filter: lfs" ]; then
    echo "tracked-keys-check: $k is not stored through Git LFS (.gitattributes)" >&2
    bad=1
  fi
done

[ $bad -eq 0 ] || exit 1
echo "tracked keys: the $# circuit keys TRACKED_KEYS lists, all in Git LFS"
