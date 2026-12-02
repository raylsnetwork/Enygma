#!/usr/bin/env bash
# CI's discover job: fail when a tracked go.mod's directory is not in
# .github/dependabot.yml's gomod `directories`, so a new module gets
# dependency updates from the start. It reads only the gomod entries' lists
# (a directory another ecosystem names, npm's /enygma_dvp say, does not
# count), and fails rather than pass having read nothing: on a file with no
# gomod directory it can read, or on a list item that is not one quoted
# path.
#
#   bash scripts/dependabot_gomod_check.sh   (from the repo root)
set -euo pipefail
cfg=.github/dependabot.yml

# The gomod entries' directories, one per line, read from this shape:
#   - package-ecosystem: gomod
#     directories:
#       - "/enygma_ceremony"
dirs=$(awk '
  /^[[:space:]]*(#|$)/ { next }
  { match($0, /^ */); indent = RLENGTH }
  /^  - package-ecosystem:/ { eco = $3; gsub(/"/, "", eco); gomod = (eco == "gomod"); list = 0; next }
  indent < 4 { gomod = 0; list = 0; next }
  !gomod { next }
  /^    directories:[[:space:]]*$/ { list = 1; next }
  indent == 4 { list = 0; next }
  list && /^      - "\/[^"]*"[[:space:]]*$/ { d = $0; sub(/^      - "/, "", d); sub(/"[[:space:]]*$/, "", d); print d; n++; next }
  list { print "dependabot_gomod_check.sh: a gomod directories item that is not one quoted path: " $0 > "/dev/stderr"; bad = 1 }
  END { if (bad) exit 1; if (!n) { print "dependabot_gomod_check.sh: no gomod directories read from '"$cfg"'" > "/dev/stderr"; exit 1 } }
' "$cfg")

missing=0
for d in $(git ls-files '*go.mod' | xargs -n1 dirname); do
  want=/$d
  [ "$d" != . ] || want=/
  if ! grep -qxF -- "$want" <<<"$dirs"; then
    echo "::error::$d has a go.mod but is not in $cfg's gomod directories"
    missing=1
  fi
done
exit $missing
