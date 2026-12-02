#!/usr/bin/env bash
# The setup ceremony's release, as .github/workflows/ceremony-release.yml
# makes it from a ceremony-v* tag:
#
#   ceremony_release.sh check          refuse a tag, coordinator address,
#                                      repository or commit that is not plain
#   ceremony_release.sh notes DIST     write DIST/COMMANDS.txt, the commands,
#                                      and DIST/notes.md, which holds none,
#                                      from DIST/SHA256SUMS
#   ceremony_release.sh publish DIST   publish DIST as the tag's release, only
#                                      while the tag is the commit built
#   ceremony_release.sh sums DIST      write DIST/SHA256SUMS, the programs'
#                                      sha256s (make ceremony-dist)
#   ceremony_release.sh check-sums DIST  fail unless DIST/SHA256SUMS holds
#                                      one sha256 for each program
#
# check, notes and publish read TAG, CEREMONY_URL, CEREMONY_GITHUB_APP (the client ID of the
# ceremony's GitHub OAuth app, for a GitHub phase; may be empty),
# CEREMONY_SIGN_KEY (the public half of the key the coordinator signs its
# acceptances with; empty only for a rehearsal's release, tagged
# ceremony-v<n>-rehearsal), GITHUB_REPOSITORY and GITHUB_SHA from
# the environment. Each reaches participants' shells in the commands
# COMMANDS.txt gives, so each is checked to be plain before any is used
# (audit L14, M8), and quoted where it is used all the same.
#
#   node --test scripts/ceremony_release.test.js   (make page-check)
set -euo pipefail

die() { echo "ceremony_release: $*" >&2; exit 1; }

check() {
  [[ "${TAG:-}" =~ ^ceremony-v[0-9]+(\.[0-9]+)*(-rehearsal)?$ ]] ||
    die "the tag is ceremony-v<number>[.<number>...], or that and -rehearsal for a rehearsal's release, nothing else"
  [[ "${CEREMONY_URL:-}" =~ ^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?$ ]] ||
    die "set the repository variable CEREMONY_URL to the coordinator's address, a plain https://host[:port]"
  [[ -z "${CEREMONY_GITHUB_APP:-}" || "$CEREMONY_GITHUB_APP" =~ ^[A-Za-z0-9._-]{1,64}$ ]] ||
    die "the repository variable CEREMONY_GITHUB_APP is the ceremony's GitHub OAuth app's client ID, or nothing"
  [[ -z "${CEREMONY_SIGN_KEY:-}" || "$CEREMONY_SIGN_KEY" =~ ^[0-9a-f]{64}$ ]] ||
    die "the repository variable CEREMONY_SIGN_KEY is the public half of the coordinator's signing key, 64 lower-case hex digits, or nothing"
  # A ceremony's programs take only acceptances signed with the key built
  # in: one with none takes an unsigned coordinator's, and a rebuild from
  # the same variables reproduces it (the second review, 18).
  [[ -n "${CEREMONY_SIGN_KEY:-}" || "$TAG" == *-rehearsal ]] ||
    die "a ceremony's release is built for its signing key: set the repository variable CEREMONY_SIGN_KEY to the public half rayls-ceremony signing-key printed (a rehearsal's release, which checks no signature, is tagged ceremony-v<number>-rehearsal)"
  [[ "${GITHUB_REPOSITORY:-}" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] ||
    die "GITHUB_REPOSITORY is no owner/repository"
  [[ "${GITHUB_SHA:-}" =~ ^[0-9a-f]{40}$ ]] ||
    die "GITHUB_SHA is no commit"
}

# The files the release holds, one per system.
FILES=(rayls-ceremony-darwin-arm64 rayls-ceremony-darwin-amd64 rayls-ceremony-linux-amd64 rayls-ceremony-linux-arm64
  rayls-ceremony-windows-amd64.exe rayls-ceremony-windows-arm64.exe)

# sums writes DIST/SHA256SUMS, the sha256 of each program in DIST
# (rayls-ceremony-*), with sha256sum, or with shasum where there is none (most
# minimal Linux images have no shasum, macOS before 14 no sha256sum), and
# prints it. It fails when hashing fails, and unless SHA256SUMS then holds
# one sha256 for each of FILES and nothing else (check_sums): a hashing
# tool missing, or failing, leaves no empty or partial SHA256SUMS behind a
# build that succeeded, for ceremony_reproducible.sh to compare (audit
# CER-3).
sums() {
  local dist=$1 tool=(sha256sum)
  command -v sha256sum >/dev/null || tool=(shasum -a 256)
  (cd "$dist" && "${tool[@]}" rayls-ceremony-*) > "$dist/SHA256SUMS" ||
    die "hashing the programs in $dist with ${tool[*]} failed"
  check_sums "$dist"
  cat "$dist/SHA256SUMS"
}

# check_sums fails unless DIST/SHA256SUMS holds one sha256 for each of
# FILES, and no other line.
check_sums() {
  local dist=$1 f lines
  [[ -f "$dist/SHA256SUMS" ]] || die "no $dist/SHA256SUMS"
  lines=$(wc -l < "$dist/SHA256SUMS")
  [[ $lines -eq ${#FILES[@]} ]] ||
    die "$dist/SHA256SUMS holds $((lines)) lines, not one for each of the ${#FILES[@]} programs"
  for f in "${FILES[@]}"; do
    [[ "$(awk -v f="$f" '$2 == f { print $1 }' "$dist/SHA256SUMS")" =~ ^[0-9a-f]{64}$ ]] ||
      die "no sha256 for $f in $dist/SHA256SUMS"
  done
}

notes() {
  local dist=$1
  check
  local repo="https://github.com/$GITHUB_REPOSITORY"
  local dl="$repo/releases/download/$TAG"
  local workflow="$GITHUB_REPOSITORY/.github/workflows/ceremony-release.yml"
  sum() { awk -v f="$1" '$2 == f { print $1 }' "$dist/SHA256SUMS"; }
  check_sums "$dist"

  # Two steps for each system, in COMMANDS.txt: download and check, then
  # run. Between them, the participant compares the sha256 with the
  # announcement, which the release's notes, editable after publishing,
  # cannot change (audit M9). The run checks again, so a pasted step never
  # runs a program whose sha256 is not this release's. No line holds a
  # comment: interactive zsh, macOS's shell, runs a pasted "#" line as a
  # command.
  local systems=(
    "macOS (Apple silicon)|rayls-ceremony-darwin-arm64|shasum -a 256"
    "macOS (Intel)|rayls-ceremony-darwin-amd64|shasum -a 256"
    "Linux (x86-64)|rayls-ceremony-linux-amd64|sha256sum"
    "Linux (ARM64)|rayls-ceremony-linux-arm64|sha256sum"
    "Windows (x86-64)|rayls-ceremony-windows-amd64.exe|"
    "Windows (ARM64)|rayls-ceremony-windows-arm64.exe|"
  )
  # printf, not echo, for each command: a PowerShell one holds ".\c",
  # which an echo that reads escapes (sh, on macOS) takes as "stop here".
  download() { # file, checker (none: PowerShell)
    if [[ -n "$2" ]]; then
      printf '%s\n' "curl -fsSLO '$dl/$1' && echo '$(sum "$1")  $1' | $2 -c"
    else
      printf '%s\n' "Invoke-WebRequest -UseBasicParsing '$dl/$1' -OutFile '$1'; if ((Get-FileHash '$1' -Algorithm SHA256).Hash -eq '$(sum "$1")') { '$1 matches this release' } else { throw '$1 is not this release''s' }"
    fi
  }
  runs() { # file, checker (none: PowerShell), what to run it with
    if [[ -n "$2" ]]; then
      printf '%s\n' "echo '$(sum "$1")  $1' | $2 -c && chmod +x '$1' && './$1'$3"
    else
      printf '%s\n' "if ((Get-FileHash '$1' -Algorithm SHA256).Hash -ne '$(sum "$1")') { throw '$1 is not this release''s' }; & '.\\$1'$3"
    fi
  }
  # From source, one line each, every step on the one before it: a new
  # directory of its own, a clone into it, the commit announced checked
  # out and checked, a build to a new file there, and that file run. A
  # step that fails runs nothing after it, and no checkout already on the
  # machine, nor a program built before, is used (the second review, 13).
  # A program built from source has the ceremony's app built into it from
  # join -github-app, so it too refuses a coordinator naming another.
  # So too the signing key, from join -sign-key.
  local app_flag=""
  [[ -n "${CEREMONY_GITHUB_APP:-}" ]] && app_flag=" -github-app '$CEREMONY_GITHUB_APP'"
  [[ -n "${CEREMONY_SIGN_KEY:-}" ]] && app_flag+=" -sign-key '$CEREMONY_SIGN_KEY'"
  # Single-quoted pieces, and the values (plain, as check holds them)
  # quoted between them: the same in every bash.
  local from_source_unix='d="$(mktemp -d)" && git clone --quiet --no-checkout '"'$repo.git'"' "$d/src" && git -C "$d/src" checkout --quiet --detach '"'$GITHUB_SHA'"' && [ "$(git -C "$d/src" rev-parse HEAD)" = '"'$GITHUB_SHA'"' ] && go -C "$d/src/enygma_ceremony" build -o "$d/rayls-ceremony" ./cmd/rayls-ceremony && "$d/rayls-ceremony" join -url '"'$CEREMONY_URL'$app_flag"
  local from_source_windows='$d = Join-Path ([IO.Path]::GetTempPath()) ([guid]::NewGuid().ToString()); git clone --quiet --no-checkout '"'$repo.git'"' "$d\src"; if ($LASTEXITCODE -ne 0) { throw "the clone failed" }; git -C "$d\src" checkout --quiet --detach '"'$GITHUB_SHA'"'; if ($LASTEXITCODE -ne 0) { throw "the checkout failed" }; if ((git -C "$d\src" rev-parse HEAD) -ne '"'$GITHUB_SHA'"') { throw "this is not the commit announced" }; go -C "$d\src\enygma_ceremony" build -o "$d\rayls-ceremony.exe" ./cmd/rayls-ceremony; if ($LASTEXITCODE -ne 0) { throw "the build failed" }; & "$d\rayls-ceremony.exe" join -url '"'$CEREMONY_URL'$app_flag"
  # A Phase 2's pin, which no release can know: the participant adds the
  # SRS's sha256 the announcement gives after it. Pasted as it is, the
  # program stops, the flag given no value.
  local pin=" join -srs-sha256" source_pin=" -srs-sha256"
  local system label file checker
  # What COMMANDS.txt's commands from source pass to the program built.
  local passed="the coordinator's address"
  [[ -n "${CEREMONY_GITHUB_APP:-}" ]] && passed+=", the GitHub app"
  [[ -n "${CEREMONY_SIGN_KEY:-}" ]] && passed+=", the signing key"
  {
    echo "Commands for the Enygma setup ceremony's participant program, release $TAG of $GITHUB_REPOSITORY, commit $GITHUB_SHA."
    echo "Before running one, compare the commit and the program's sha256 with the ceremony's announcement."
    for system in "${systems[@]}"; do
      IFS='|' read -r label file checker <<< "$system"
      [[ -z "$checker" ]] && label="$label (PowerShell)"
      echo
      echo "== $label =="
      echo "1. Download and check:"
      download "$file" "$checker"
      echo "2. Compare $(sum "$file") with the announcement, then run, for Phase 1:"
      runs "$file" "$checker" ""
      echo "   or, for a Phase 2, this, adding a space and the SRS's sha256 the announcement gives at the end:"
      runs "$file" "$checker" "$pin"
    done
    echo
    echo "== From source: the commit announced, not the tag's name, cloned into a new directory, built with go build (go run stamps no commit), and run; for Phase 1 =="
    printf '%s\n' "$from_source_unix"
    echo "== or, for a Phase 2, this, adding a space and the SRS's sha256 the announcement gives at the end =="
    printf '%s\n' "$from_source_unix$source_pin"
    echo
    echo "== From source, on Windows (PowerShell), for Phase 1 =="
    printf '%s\n' "$from_source_windows"
    echo "== or, for a Phase 2, this, adding a space and the SRS's sha256 the announcement gives at the end =="
    printf '%s\n' "$from_source_windows$source_pin"
    echo
    echo "== Where a program came from: GitHub's runner built it, with this workflow, from that commit; and that a file is this release's. Put the file's name for FILE =="
    printf '%s\n' "gh attestation verify FILE --repo '$GITHUB_REPOSITORY' --signer-workflow '$workflow' --source-ref 'refs/tags/$TAG' --source-digest '$GITHUB_SHA' --deny-self-hosted-runners"
    printf '%s\n' "gh release verify-asset '$TAG' FILE --repo '$GITHUB_REPOSITORY'"
  } > "$dist/COMMANDS.txt"
  # The one sha256 participants take from the announcement before any
  # command: the notes, editable after publishing, give none to run (the
  # remediation review, section 5).
  local commands_sum
  commands_sum=$( (sha256sum "$dist/COMMANDS.txt" 2>/dev/null || shasum -a 256 "$dist/COMMANDS.txt") | awk '{ print $1 }')
  echo "COMMANDS.txt has sha256 $commands_sum: announce it, beside the commit and each program's sha256."
  [[ -n "${GITHUB_STEP_SUMMARY:-}" ]] &&
    echo "COMMANDS.txt has sha256 \`$commands_sum\`: announce it, beside the commit and each program's sha256." >> "$GITHUB_STEP_SUMMARY"

  # The notes describe, and hold no command: they can be edited after the
  # release is published, by anyone with write access to the repository,
  # where COMMANDS.txt, attested, cannot, and the announcement gives its
  # sha256 (the remediation review, section 5).
  {
    if [[ "$TAG" == *-rehearsal ]]; then
      echo "**A REHEARSAL'S RELEASE, fit for a rehearsal only.** Its programs are built for no signing key unless the release says so below; never use it to take part in a ceremony."
      echo
    fi
    echo "**Before you run anything, compare with the ceremony's announcement.** This release's commit, \`$GITHUB_SHA\`, each program's sha256 below, and the sha256 of \`COMMANDS.txt\` must be the ones the organizers announced. These notes can be edited after the release is published; its files and its tag cannot."
    echo
    echo "The Enygma setup ceremony's participant program, built by this repository's \`ceremony-release\` workflow from tag \`$TAG\`. Run with no command, it joins the coordinator at $CEREMONY_URL and contributes. Leave it running until it says you are done, then publish the receipt it prints."
    if [[ -n "${CEREMONY_GITHUB_APP:-}" ]]; then
      echo
      echo "For a phase that signs in with GitHub, it shows one code, for the ceremony's app, client ID \`$CEREMONY_GITHUB_APP\`, and refuses a coordinator naming another app. GitHub's page shows the app's name and owner: check them against the announcement, and that it asks for nothing beyond your public profile. If you hold write access to this repository, sign in with another account."
    fi
    if [[ -n "${CEREMONY_SIGN_KEY:-}" ]]; then
      echo
      echo "It takes the coordinator's acceptance of your contribution only signed with the key \`$CEREMONY_SIGN_KEY\`, which must be the one announced, and prints it: keep that line. Should the chain announced at the close not hold your contribution, it shows the coordinator accepted it."
    fi
    echo
    echo "| Program | sha256 |"
    echo "| --- | --- |"
    for f in "${FILES[@]}"; do echo "| \`$f\` | \`$(sum "$f")\` |"; done
    echo
    echo "**How to run it.** The commands, for each system and to build from source, are in \`COMMANDS.txt\`, a file of this release, attested as the programs are; these notes hold none. Download it, check its sha256 against the one the announcement gives, never against these notes, and follow it, as the repository's \`enygma_ceremony/README.md\` says under Contributing. Never take a command from the coordinator."
    echo
    echo "**Where a program came from:** GitHub's attestation shows its runner built each program, and \`COMMANDS.txt\`, with this repository's \`ceremony-release\` workflow, from tag \`$TAG\` at commit \`$GITHUB_SHA\`; \`COMMANDS.txt\` gives the command that checks it. It does not cover the repository variables the coordinator's address, the GitHub app and the signing key came from (CEREMONY_URL, CEREMONY_GITHUB_APP, CEREMONY_SIGN_KEY), nor what the commit's code does: people independent of the organizers review the commit and rebuild it as \`BUILD\` says, and the announcement names them."
    echo
    echo "**From source**, the strongest option: build the commit announced, not the tag's name, with \`go build\`, which stamps the commit into the program; it prints it, to compare with the announcement (a program built so has its own sha256: only the commit compares). \`COMMANDS.txt\` gives the commands, which pass $passed to the program built."
  } > "$dist/notes.md"
}

# tag_commit prints the commit the tag names now, through annotated tags.
# GitHub's API not answering is not the tag moving: then it fails, saying
# so, and what state the release is in (stage).
tag_commit() {
  local stage=$1 sha type followed=0
  read -r sha type < <(gh api "repos/$GITHUB_REPOSITORY/git/ref/tags/$TAG" --jq '.object.sha + " " + .object.type')
  while [[ "$type" == tag && $followed -lt 5 ]]; do
    read -r sha type < <(gh api "repos/$GITHUB_REPOSITORY/git/tags/$sha" --jq '.object.sha + " " + .object.type')
    followed=$((followed + 1))
  done
  [[ "$sha" =~ ^[0-9a-f]{40}$ && "$type" == commit ]] ||
    die "GitHub's API did not say which commit $TAG names (after following $followed tags): $stage"
  echo "$sha"
}

publish() {
  local dist=$1
  check
  local at
  at=$(tag_commit "nothing is published; run the workflow again")
  [[ "$at" == "$GITHUB_SHA" ]] || die "$TAG names $at now, not $GITHUB_SHA, the commit built: nothing published"
  # The release is found by its tag, as gh finds it: another for the tag,
  # a draft an earlier run left say, could be the one published.
  local others
  others=$(gh api "repos/$GITHUB_REPOSITORY/releases" --paginate --jq ".[] | select(.tag_name == \"$TAG\") | .id") ||
    die "GitHub's API did not list the repository's releases: nothing is published; run the workflow again"
  [[ -z "$others" ]] ||
    die "a release of $TAG, or a draft of one, exists already: nothing published; delete a draft an earlier run left (gh release delete $TAG), and run the workflow again"
  # A draft first: a release takes its tag's commit when it is published,
  # so the tag is checked again before and after (audit M10).
  gh release create "$TAG" --repo "$GITHUB_REPOSITORY" --draft --verify-tag \
    --title "Enygma setup ceremony $TAG" --notes-file "$dist/notes.md" \
    "$dist"/rayls-ceremony-* "$dist/SHA256SUMS" "$dist/BUILD" "$dist/COMMANDS.txt" ||
    die "the draft release of $TAG was not made whole: a draft may be left, unpublished: delete it (gh release delete $TAG), then run the workflow again"
  at=$(tag_commit "a draft release of $TAG is left, unpublished: delete it (gh release delete $TAG), then run the workflow again")
  if [[ "$at" != "$GITHUB_SHA" ]]; then
    gh release delete "$TAG" --repo "$GITHUB_REPOSITORY" --yes ||
      die "$TAG moved to $at while the release was a draft, and the draft could not be deleted: delete it by hand; nothing published"
    die "$TAG moved to $at while the release was a draft: draft deleted, nothing published"
  fi
  gh release edit "$TAG" --repo "$GITHUB_REPOSITORY" --draft=false ||
    die "$TAG's draft release was not published: see where it stands (gh release view $TAG); a draft left unpublished is deleted with gh release delete $TAG"
  at=$(tag_commit "$TAG is published, but not checked: see that the tag still names $GITHUB_SHA, then run gh release verify $TAG")
  [[ "$at" == "$GITHUB_SHA" ]] ||
    die "$TAG moved to $at as the release was published: it names another commit than its files were built from; take it down, and find who moved the tag"
  # The release's attestation may take a moment to appear.
  local tries=6
  while ! gh release verify "$TAG" --repo "$GITHUB_REPOSITORY"; do
    ((--tries > 0)) || die "$TAG is published, but gh release verify finds no valid attestation for it: run it again by hand; if it still fails, check immutable releases are on (an immutable release cannot be released again under this tag), and say so in the announcement"
    sleep "${VERIFY_WAIT:-10}"
  done
}

case "${1:-}" in
check) check ;;
notes) [[ $# -eq 2 ]] || die "notes DIST"; notes "$2" ;;
publish) [[ $# -eq 2 ]] || die "publish DIST"; publish "$2" ;;
sums) [[ $# -eq 2 ]] || die "sums DIST"; sums "$2" ;;
check-sums) [[ $# -eq 2 ]] || die "check-sums DIST"; check_sums "$2" ;;
*) die "usage: ceremony_release.sh check | notes DIST | publish DIST | sums DIST | check-sums DIST" ;;
esac
