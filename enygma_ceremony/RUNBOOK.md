# Running the setup ceremony: the organizers' runbook

The steps an organizer takes, in order, from before the release to the deployed keys, and what
each check does and does not prove. The README has the detail of every command
([Running a ceremony](README.md#running-a-ceremony), [Checking a ceremony](README.md#checking-a-ceremony));
this is the order, and the checklists. It follows the 2026-11-27 audit's operating procedure (its
§4.2), with what the tools now check themselves.

What makes the keys sound is one contributor, in Phase 1 and in each protocol's Phase 2, who kept
their randomness secret and whose contribution is in the chain that was sealed. The tools check
everything they can; the steps below are the rest, and none can be skipped.

## The announcement channel

Choose, before anything else, the one place everything below "announces": timestamped,
append-only, and not something the coordinator can answer differently to different readers. For
example, signed commits or tags in a repository that independent people mirror, together with posts
in several independent public venues. Never take an announced value from the coordinator's page,
its notice or its status: those come from the party the announcement is there to check.

## Before any phase opens

1. **Choose admission first:** `-auth open` or `-auth github`
   ([2. How participants join](README.md#2-how-participants-join--auth)). For GitHub, create the
   OAuth app and set the `CEREMONY_GITHUB_APP` repository variable to its client ID before tagging:
   the release's programs then refuse a coordinator naming another app.
2. **Make the signing key:** `ceremony signing-key -out sign.key`, on a machine of your own, with
   the program built from the commit to release (`go build`; the release does not exist yet). It
   prints the key's public half: set the `CEREMONY_SIGN_KEY` repository variable to it before
   tagging, and announce it. The release's programs then take no acceptance not signed with it, and
   `verify` checks every entry with it ([ADR 0009](../docs/adr/0009-each-acceptance-is-signed-with-an-announced-key.md)).
   The file goes onto the coordinator's host alone, at `/srv/ceremony/sign.key`, owned by the
   account that runs the coordinator (`chown ceremony`, `chmod 600`), with a copy offline: whoever
   reads it can sign as the coordinator.
3. **Protect the release** (organizers with admin rights on the repository):
   - two rulesets on `ceremony-v*` tags: one restricting their creation, its bypass list the
     organizer account that pushes the tag alone (GitHub lets only a bypass actor create a tag a
     creation rule covers, so with no bypass no tag can be pushed; the workflow runs on the push
     and creates none); and one forbidding updates and deletions, with no
     bypass. The script finds a tag moved during publication only once the release is public:
     these rules are what keep it from moving. Immutable releases turned on for the
     organization;
   - Write access to the repository kept to as few people as possible for the ceremony's
     duration;
   - the repository variables inspected: `CEREMONY_URL` (the workflow refuses anything but
     `https://host[:port]`), `CEREMONY_SIGN_KEY` against the public half `signing-key` printed (the
     workflow refuses a ceremony's release without one; only a tag ending in `-rehearsal` may have
     none), and `CEREMONY_GITHUB_APP` against the app; the workflow checks only their form.
4. **Review the commit, before tagging.** Name at least two reviewers independent of the
   operator, and have them review the commit to be released; run `make ceremony-vulncheck` at it.
   A release, once published, cannot be taken back: review first.
5. **Release and rebuild.** Tag the reviewed commit, let the `ceremony-release` workflow build and
   publish, and check its run
   ([1. Release the participant program](README.md#1-release-the-participant-program)). The
   reviewers rebuild it from an LF checkout (`make ceremony-dist` at the commit, as `BUILD` in the
   release says) and publish that their `SHA256SUMS` match the release's, having first compared
   the coordinator's address, the signing key and the GitHub app they build with against values
   they obtained from you separately, not from the repository's variables: a rebuild from the
   same variables reproduces whatever they hold. Announce the tag, the
   full commit hash, each program's sha256, the sha256 of the release's `COMMANDS.txt` (the build
   job prints it; check it against the published file: `gh release download <tag> -p COMMANDS.txt
   --clobber --repo <owner>/<repo>`, then `gh release verify-asset <tag> COMMANDS.txt --repo <owner>/<repo>`,
   then its sha256), the reviewers' statements and where they publish their results, the
   coordinator's address, the signing key's public half, and, for GitHub, the app's client ID,
   name and owner: the program tells participants to compare the address and the app with the
   announcement, and the README tells them to take their commands only from a `COMMANDS.txt` whose
   sha256 matches it. The release's notes hold no command: anyone with write access can edit them;
   its files and tag cannot change once it is published (immutable releases), which `gh release
   verify <tag>` checks. Then check the organization's audit log (the organization's settings,
   Logs, Audit log; a repository under a personal account has none, so keep the ceremony's in an
   organization), filtered to the repository, for changes to its Actions variables, the
   `CEREMONY_*` ones, since the release, and again at each phase's close: any is announced, with
   what it changed.
6. **Trusted contributors.** Line up at least one contributor for Phase 1 and for each protocol's
   Phase 2 whom outsiders trust and who is independent of the operator. Each builds from the
   announced commit (`go build`, not `go run`) or downloads and compares the sha256, contributes
   from a machine, VM or account that runs nothing else, and publishes their receipt (and the
   sha256 it was built on) through their own channel at once.
7. **Plan the rescue.** The coordinator draws turns among the least-served networks, so an
   outsider needs many networks to crowd anyone out; still, a lined-up contributor who cannot get a
   turn contributes by hand, and the operator adds it with `ceremony append -sign-key <the key
   file>` while the coordinator is stopped (README, Phase 1).
8. **The coordinator's host.** Linux (`coordinate` refuses Windows), a DNS name, ports 80 and 443,
   the disk for every state of the phase, the sample systemd unit with an account of its own.
   Behind a proxy of your own, give it `-trusted-proxy`. Start it with `-sign-key <the key file>`,
   and with `-deny-file <path>`, a file
   that is there (empty will do): a network can then be denied with a reload, which re-reads only
   a file it was started with.
9. **Timing.** Choose the close C and the turn length T. `ceremony beacon -close-at C -turn T` names
   the drand round R: the first out after the close, a turn, 5 minutes to check the last upload
   and 5 to announce the head. Give `coordinate`
   `-close-at C -turn T -drand R`, the same T: it checks R against its own `-turn`, and keeps C, R
   and T in the phase's directory, so a coordinator started again takes them where none is given,
   and once the phase has a contribution, or has closed, refuses others. The last contribution is committed at
   least 5 minutes before R (see the close, below); to leave more time, choose a
   later round than `beacon` names (quicknet gives one every 3 s, so 200 rounds more is 10
   minutes): `coordinate` refuses only one too early.
10. **Announce, for Phase 1:** the domain size, C, T and R. **For each Phase 2, also:** the
   circuits' commit, each circuit's R1CS sha256 and the start's sha256 (`phase2-new` prints them),
   and the SRS sha256 it starts from, once Phase 1 is sealed and resealed (below).

## During a phase

- Avoid restarts. One is safe (the directory is the transcript, and the programs join again by
  themselves), but the queue starts afresh.
- Watch the log and the page: an average turn close to `-turn`, many turns without a contribution,
  a queue one network keeps full, or a lined-up contributor who has not had a turn. The log names
  the address each registration, queueing, turn and contribution came from, and logs refused
  registrations once a minute, by reason. A network holding the queue goes in the `-deny-file`
  (write the new file in the same directory and `mv` it over the old, so the coordinator never
  reads half of one), then `systemctl reload` (no restart).
- Lined-up contributors report when they got their turn, and publish their receipt at once.
- Should the log say a contribution is in place but not synced (the page then says the phase is
  paused), the disk failed after its state and its entry were written: the coordinator did not take it, sent its
  contributor no acceptance, and told them to publish its sha256; it hands out no turn. Announce
  nothing. See to the disk (the kernel's log), and remount the filesystem, or reboot: a sync that
  failed once can succeed later without the first write having reached the disk, and only after a
  remount do the restart's sync, and the check below, read the disk rather than what the kernel
  holds of it. Then restart the coordinator: it syncs the directory before anything else (and refuses to start while
  it cannot), takes the state if it is there with its entry (a state the disk kept without its
  entry it sets aside, in `uncommitted`), and hands out turns again (on a closed phase,
  interrupt it for the head). The log names the state, its sha256 and its contributor (whose
  program printed the sha256 and stopped, unless its answer was lost on the way). Check the state
  is there before you tell them anything: `ceremony verify -dir <phase dir> -entries -head <the
  latest sha256, the page's "Latest state fingerprint"> -mine <that sha256>`, which says
  "Contribution N is sha256 …" if it is. If it is, tell them their contribution is in under it; in
  a GitHub phase, `ceremony join -mine <that sha256>` then gets them the signed acceptance (an open
  phase registers anew, and one added by hand has no program to ask: for those, the receipt, found
  in the chain after the close, is what counts). If it is not, the write was lost: tell them their
  receipt is void, and to join again. Either way, the head is still announced before the beacon round: should the
  restart come too late for that, the close failed, and the phase is run again.
- A state the coordinator put in place but did not add (saved only past the cut-off, its
  directory not synced, or the coordinator stopped while saving it) is kept in the phase
  directory's `uncommitted`, with no entry: it is in no transcript. Should the log say the
  directory could not be synced, see to the disk as for a state not synced, below.
- The release's notes can be edited after publishing, and hold nothing participants run or
  check against: `COMMANDS.txt`, the programs and the tag cannot change. Watch the release's
  page for an edit all the same (`gh release view <tag> --json body` against the notes the
  workflow wrote), and announce any.
- Watch the organization's audit log for changes to the repository's `CEREMONY_*` variables, and
  `gh release verify <tag>` the release: neither should change while the ceremony runs.

## At the close: before announcing the head

No contribution is committed less than 5 minutes before round R is out (one checked, or saved
by the disk, later is refused, and not added), and `coordinate` prints the head within a minute of the last turn's end,
or of the close, and at the latest at that cut-off, should a turn still be under way then (it
cannot add its contribution), with the time R comes out and the time left; to leave more time, choose a later round (Timing, above). A
head not announced before R binds nothing: should R be out first (`coordinate` says so), the
close failed: announce nothing, and run the phase again, in a new directory from a new start,
with a new round.

1. `coordinate` closes at C, and prints "Closed after N contributions", the head, and the commands
   for this and the seal, with the values it knows filled in (the receipts, the round and the
   close are yours). A phase stopped before C (an interrupt, a systemd stop) is not marked closed:
   started again, it carries on. If the stop is meant to end it, the program says to announce its
   head as for a close; then `systemctl disable` the unit too, so no reboot starts it again.
2. Find every lined-up contributor in the chain: `ceremony verify -dir <phase dir> -entries -head
   <the head> -size <n> -key <the key> -drand <R> -mine <their receipts>` (a Phase 2: `-ceremony
   <protocol>`; a rehearsal that signs nothing: neither `-key` nor `-drand`). It checks the
   entries make a chain to the head, each state has its entry's sha256, and each receipt is a
   contribution's, replaying nothing (every contribution was checked as it came in): as long as
   reading every state once takes, at the disk's speed (a Phase 1 state at 2^18 is about 50 MB, so
   1,000 of them on a disk reading 125 MB/s take about 7 minutes). For a large phase, or a slow
   disk, choose a later round (Timing, above). If
   any is missing, announce nothing and seal nothing: find out why, and if need be run the phase
   again.
3. Announce the head and the number of contributions **before round R is out**. Publish the
   phase's directory itself (not its parent) somewhere static, as it stands, but for its
   `incoming` and `uncommitted` directories, which hold nothing in the transcript.

## Sealing

1. Seal from the coordinator's own directory, checked whole with `ceremony verify -dir <phase dir>
   -head <the head> -size <n> -key <the key> -drand <R> -mine <lined-up receipts>`; or, better, from
   a local copy fetched from the published one, which also shows the published copy is the same
   chain: `ceremony verify -static <published copy> -dir <copy> -head <the head> -size <n> -key <the
   key> -drand <R> -mine <lined-up receipts>`
   (a Phase 2: `-ceremony <protocol> -srs <SRS> -srs-sha256 <announced> -r1cs <dir>` for `-size`).
   Either replays every step (about 45 s each at 2^18). Never seal from a directory others can
   write to. The coordinator's own directory holds its `closed` file, if it has one (a phase
   closed at C does; one ended by a stop does not), and its `schedule` (a phase started with
   `-close-at` and `-drand` does); copy both into a fetched copy, which holds the states and
   entries only. With either, the seal checks your `-drand` and `-close-at` against the round and
   close the coordinator recorded; with neither, against the values you give, the announced ones.
   `verify -drand R` also refuses a chain whose last contribution was accepted at or after R came
   out, as the seal does. A pin, a head or a receipt given with nothing in it (an unset shell
   variable) is refused, not taken as left out.
2. Phase 1: `ceremony phase1-seal -transcript <the phase dir, or your copy> -head <the head> -include <lined-up receipts>
   -drand R -close-at C -key <the key> -out phase1.srs` (`-key`, the key announced, checks each
   signature as it seals: a signed transcript is sealed with no key only in a rehearsal; a Phase
   2's seal with `-phase1` checks Phase 1's with it too, or with `-phase1-key` should Phase 1
   have been signed with another). Announce the SRS's sha256 beside the head and round.
3. **Before any Phase 2 opens**, at least one party independent of the operator reseals Phase 1 from
   the static copy with the announced head, round and close, and the published receipts of
   contributors they trust (`-include`), and publishes the sha256 they got. It
   must be the announced one. A Phase 2 is only as sound as the SRS it starts from.
4. Each Phase 2 starts from that SRS (`phase2-new … -srs phase1.srs -srs-sha256 <announced>`), is
   served with it (`coordinate -srs … -srs-sha256 … -r1cs …`), closes as above, and is sealed with
   `ceremony phase2-seal … -srs-sha256 <announced> -include <lined-up receipts> -keys <a new dir>`. Its
   `ceremony-seal.json` must name the announced SRS's sha256, and no record may say
   `"unverified": true`.
5. Approve the keys as the README says
   ([Approving production keys and verifiers](README.md#approving-production-keys-and-verifiers)):
   publish the approved sha256s of both seals' records; run `verify-keys` on the sealed directory
   against them; only then deploy, and only keys a record names; and run `verify-keys` again on the
   installed keys.

## Independent verifiers, for each phase

The reviewers and verifiers publish their results where the announcement says, each signed in a
way readers can check (a signed commit or tag in their own repository, say), and participants and
users look for them there, not on the coordinator's page.

1. Re-export the circuits at the announced commit and compare their R1CS sha256s with the
   announcement.
2. Reseal Phase 1 yourself, from a static copy, with the announced head, round and close, and
   `-include` the published receipts of contributors you trust; compare the SRS's sha256.
3. Reseal each protocol's Phase 2 with your own SRS and R1CS files, and `-include` the receipts you
   trust; compare every key's sha256, and
   `ceremony-seal.json`'s `srs_sha256`, with yours.
4. `ceremony verify -static <copy> -dir <a new directory> -head <announced head> -key <announced
   key> -drand <announced round> -mine <receipts>` for the published receipt of every trusted
   contributor, with the phase named: `-size <n>` for
   Phase 1; for a Phase 2, `-ceremony <protocol> -srs <SRS> -srs-sha256 <announced> -r1cs <dir>`.
   Without `-srs` and `-r1cs` a Phase 2 ends `NOT VERIFIED`; without `-size` or `-ceremony`, any
   phase a host serves passes for the one meant. `-key` and `-drand` check every entry is signed
   with the key announced, for the round announced (a program built for the key takes it as
   `-key`'s default). Contributors do the same
   for their own, adding `-accepted <the acceptance their program printed>`: if their contribution
   is not there, it prints the coordinator's signed proof of what it did, whole, as one line of
   JSON (`-evidence FILE` saves it too). Publish it as it is; anyone checks it with
   `ceremony check-evidence -key <the announced key> FILE`, and a LEFT OUT's head against the
   announcement. Should `verify` say check-evidence cannot prove it alone (a contribution after
   the first, left out of a chain announced with none), publish it with the head announced:
   others check the chain at that head themselves, with the `verify` command check-evidence
   prints.
5. Check that each phase's head was announced, publicly and with a timestamp you can check (the
   announcement channel's: a signed tag or commit in a mirror you trust, a post's time), before its
   beacon round came out (`ceremony beacon -when <the round>` says when it comes out). A head
   announced after its round binds nothing: the beacon was known as it was chosen. Publish what you
   found, either way.
6. Look at each seal record's `sealed_by`, the commit of the program that sealed: it must be the
   commit announced. A record without one was written by a program that did not know its commit
   (`go run`, or built outside a clone): where it came from is unknown, so reseal with a program
   built at the announced commit, and compare.
7. Compare the deployed keys, on the protocols' servers and in the verifier contracts, with the
   seal records.

## What the checks do not tell you

The audit found each of these believed, and each false; they are why the steps above are there.
- **"`verify -entries` said OK, so the chain is sound."** It replays nothing and checks no start:
  it shows the entries make a chain and each state is the one its entry names. That each is a
  valid step holds only for the coordinator's own directory, which checked each as it came in;
  any other directory, a copy or a backup, is checked by `verify` without `-entries`.
- **"The program said done, so I am in."** The program knows only what the coordinator told it.
  A contribution counts once its receipt is in the chain that ends at the announced head, in a
  copy the coordinator does not serve (`verify -static … -head … -mine …`).
- **"The coordinator signed my acceptance, so I am in."** The signature shows the coordinator
  accepted the contribution, not that the announced chain holds it: a coordinator holding its key
  can sign a fork. What the signature adds is proof when it does: `verify -accepted` then shows it
  signed another contribution in that place, or left that one out.
- **"Many contributed, so it is secure."** A busy queue and many valid contributions are what one
  party with many identities looks like too. What counts is one contributor you trust in Phase 1
  and in each protocol's Phase 2, found in the sealed chain (`-include`).
- **"`verify` said OK, so this Phase 2 builds on the real Phase 1."** Only with the SRS's announced
  sha256, which an independent reseal confirmed.
- **"The program came from GitHub, so the coordinator did not choose it."** The repository's admins
  can change a release; what protects participants is the announced commit and sha256s, the
  reviewers' rebuilds, and the tag and release protections above.
- **"Core dumps are off, so my randomness is safe on a shared machine."** Any program running as
  the contributor can read it while it is drawn.
- **"The deployed keys are the ceremony's."** Only once someone resealed and compared, the
  verifier contracts included.
