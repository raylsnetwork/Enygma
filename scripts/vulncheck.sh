#!/usr/bin/env bash
# make vulncheck: check each Go module's code, and the dependencies and
# standard library it calls, against Go's vulnerability database with
# govulncheck (<govulncheck>, a pinned package@version), at the oldest
# toolchain the module's go.mod lets it build with: its toolchain line, or
# else go<its go line>. CI's setup-go installs that toolchain for the module,
# and a go older than it downloads exactly that one, so a standard library
# fix counts only once the go.mod asks for it.
# govulncheck is built with that toolchain, without the user's own go
# settings, into a directory of the user's own cache named for it, as make
# ceremony-vulncheck builds it, and runs with that toolchain's go first on
# PATH, for the go list it runs. It needs the network.
# A module fails on an advisory its code reaches, unless <accepted> names
# it (the Makefile's VULNCHECK_ACCEPT); on a toolchain it cannot read; and on
# a govulncheck run that neither passes nor reports advisories it can count
# (a failed download, a module that does not load, an output of another
# shape). With --all (every tracked module scanned), it also fails on an
# accepted advisory that no module reaches any more, so its entry is deleted
# rather than left to accept the advisory unseen if it returns.
#
#   scripts/vulncheck.sh [--all] <govulncheck package@version> "<accepted advisory id>..." <module dir>...
#
# Tested by scripts/vulncheck.test.js.
set -euo pipefail
usage() {
    echo 'usage: scripts/vulncheck.sh [--all] <govulncheck package@version> "<accepted advisory id>..." <module dir>...' >&2
    exit 2
}
all=
if [ "${1:-}" = --all ]; then all=1; shift; fi
[ $# -ge 3 ] || usage
govulncheck=$1 accepted=" $2 "
shift 2

fail=0
seen=" "
built=" "
for dir in "$@"; do
    echo "== $dir"
    tc=$(awk '$1 == "toolchain" { print $2; exit }' "$dir/go.mod")
    [ -n "$tc" ] || tc=go$(awk '$1 == "go" { print $2; exit }' "$dir/go.mod")
    if ! [[ $tc =~ ^go[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
        echo "vulncheck: $dir/go.mod names no toolchain to check (read \"$tc\"): give it a go line, or a toolchain line, of the form 1.N.P" >&2
        fail=1
        continue
    fi
    bin="${XDG_CACHE_HOME:-$HOME/.cache}/enygma-govulncheck-$tc"
    goroot=$(GOTOOLCHAIN=$tc GOENV=off GOFLAGS= GOWORK=off go env GOROOT)
    case "$built" in
        *" $tc "*) ;;
        *)
            GOBIN="$bin" GOTOOLCHAIN=$tc GOENV=off GOFLAGS= GOWORK=off GOOS= GOARCH= go install "$govulncheck"
            built="$built$tc "
            ;;
    esac
    status=0
    out=$(PATH="$goroot/bin:$PATH" GOTOOLCHAIN=$tc GOENV=off GOFLAGS= GOWORK=off "$bin/govulncheck" -C "$dir" ./... 2>&1) || status=$?
    printf '%s\n' "$out"
    case $status in
        0)
            echo "vulncheck: $dir ($tc): no advisory its code reaches"
            ;;
        3)
            # govulncheck lists each advisory the code reaches under
            # "=== Symbol Results ===" as "Vulnerability #<n>: <id>", then
            # says how many: "Your code is affected by <count> vulnerabilit…".
            ids=$(printf '%s\n' "$out" | awk '
                /^=== Symbol Results ===$/ { symbols = 1; next }
                /^=== / { symbols = 0 }
                symbols && /^Vulnerability #[0-9]+: GO-[0-9]+-[0-9]+$/ { print $3 }')
            count=$(printf '%s\n' "$out" | sed -nE 's/^Your code is affected by ([0-9]+) vulnerabilit.*/\1/p')
            listed=$(printf '%s' "$ids" | grep -c . || true)
            if [ -z "$count" ] || [ "$count" -lt 1 ] || [ "$listed" -ne "$count" ]; then
                echo "vulncheck: $dir ($tc): govulncheck reported advisories, but this script read $listed of ${count:-an unknown number}: read its output above" >&2
                fail=1
                continue
            fi
            new=
            for id in $ids; do
                seen="$seen$id "
                case "$accepted" in
                    *" $id "*) echo "vulncheck: $dir ($tc): $id reached, accepted (VULNCHECK_ACCEPT)" ;;
                    *) new="$new $id" ;;
                esac
            done
            if [ -n "$new" ]; then
                echo "vulncheck: $dir ($tc): its code reaches$new: raise the go.mod's toolchain line (a Go standard library advisory) or the dependency to the fixed version above" >&2
                fail=1
            fi
            ;;
        *)
            echo "vulncheck: $dir ($tc): govulncheck did not finish (exit $status): read its output above" >&2
            fail=1
            ;;
    esac
done

if [ -n "$all" ]; then
    for id in $accepted; do
        case "$seen" in
            *" $id "*) ;;
            *)
                echo "vulncheck: VULNCHECK_ACCEPT entry $id: no module's code reaches it any more: delete it from the Makefile" >&2
                fail=1
                ;;
        esac
    done
fi
exit $fail
