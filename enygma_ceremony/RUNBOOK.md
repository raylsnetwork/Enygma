# Running the setup ceremony: the organizers' runbook

The steps an organizer takes, in order, from before the release to the deployed keys, and what
each check does and does not prove. The README has the detail of every command
([Running a ceremony](README.md#running-a-ceremony), [Checking a ceremony](README.md#checking-a-ceremony));
this is the order, and the checklists. It follows the 2026-11-27 audit's operating procedure (its
§4.2), with what the tools now check themselves.

What makes the keys sound is one contributor to Hermez's powers of tau, which the SRS is imported
from, and one to the Phase 2, who kept their randomness secret and whose contribution is in the
chain that was sealed. The ceremony runs the Phase 2 alone: participants run the program once. The tools check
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
2. **Make the signing key** in a private directory on the Unix coordinator host. From the
   announced checkout, build the program with `go -C enygma_ceremony build -o /path/to/rayls-ceremony
   ./cmd/rayls-ceremony`. In the private directory, run `/path/to/rayls-ceremony signing-key -out sign.key`. It
   prints the key's public half: set the `CEREMONY_SIGN_KEY` repository variable to it before
   tagging, and announce it. The release's programs then take no acceptance not signed with it, and
   `verify` checks every entry with it ([ADR 0009](../docs/adr/0009-each-acceptance-is-signed-with-an-announced-key.md)).
   The file goes onto the coordinator's host alone, at `/srv/ceremony/sign.key`, owned by the
   account that runs the coordinator (`chown ceremony`, `chmod 600`), with a copy offline: whoever
   reads it can sign as the coordinator.
3. **Protect the release** (organizers with admin rights on the repository):
   - two rulesets on `ceremony-v*` tags: one restricting their creation, its bypass list the
     non-secret team containing only the release organizer or the designated release GitHub App (GitHub lets only a bypass actor create a tag a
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
   - For the source quickstart, set the HTTPS URL, public signing key, drand round and, if used,
     GitHub app client ID in [join-ceremony](../join-ceremony) before review. For a Phase 2 rehearsal
     using a separate SRS, also set its announced SRS SHA-256. Reviewers compare the source pins with
     the independent announcement and check that the URL, key and app match the release settings.
4. **Review the commit, before tagging.** Name at least two reviewers independent of the
   operator, and have them review the commit to be released; run `make ceremony-vulncheck` at it.
   Have them independently import the verified Hermez file, freshly export both protocols
   with `make ceremony-r1cs`, and run `phase2-new -ceremony enygma` as described below.
   Compare the resulting `state-0` SHA-256 with the opening printed by the candidate's
   `version`. For these 12 circuits it is
   `60b2726e4909d2d95ef3dba0524a4519dfe34cf60b8b62da4495e28d3e53f947`.
   A circuit change requires a fresh opening and a reviewed update of the release pin.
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
   name and owner. For the [three-line participant quickstart](README.md#join-from-source), keep the default
   branch `main` at the reviewed commit for the contribution window. Put the three commands in the independent
   announcement. Participants using the
   release's `COMMANDS.txt` compare its sha256 with the announcement. Keep commands out of release notes,
   which anyone with write access can edit. Check the immutable release and its tag with
   `gh release verify <tag>`. Then check the organization's audit log (the organization's settings,
   Logs, Audit log; a repository under a personal account has none, so keep the ceremony's in an
   organization), filtered to the repository, for changes to its Actions variables, the
   `CEREMONY_*` ones, since the release, and again at each phase's close: any is announced, with
   what it changed.
6. **Trusted contributors.** Line up at least one contributor for the Phase 2 whom outsiders trust and who is independent of the operator. Each builds from the
   announced commit (`go build` or `go run -buildvcs=true`) or downloads and compares the sha256, contributes
   from a machine, VM or account that runs nothing else, and publishes their receipt (and the
   sha256 it was built on) through their own channel at once.
7. **Plan the rescue.** The coordinator draws turns among the least-served networks, so an
   outsider needs many networks to crowd anyone out; still, a lined-up contributor who cannot get a
   turn contributes by hand. Give them the public state files from `state-0` through the
   offered input; for a later turn they pass that directory to `contribute -transcript`.
   The operator adds the resulting contribution with `rayls-ceremony append -sign-key <the key
   file>` while the coordinator is stopped (README, Phase 2's other commands).
8. **The coordinator's host.** Run the coordinator from the same reviewed release as the
   participants. Their client checks the public identity in its registration reply.
   Use a Linux host with a DNS name, ports 80 and 443, and disk space for every state of the phase.
   Run the coordinator under its own account using systemd or the Docker deployment below.
   Behind a proxy of your own, give it `-trusted-proxy`. Start it with `-sign-key <the key file>`,
   and with `-deny-file <path>`, a file
   that is there (empty will do): a network can then be denied with a reload, which re-reads only
   a file it was started with.
9. **Timing.** Choose the close C and the turn length T. `rayls-ceremony beacon -close-at C -turn T` names
   the drand round R: the first out after the close, a turn, 5 minutes to check the last upload
   and 5 to announce the head. Give `coordinate`
   `-close-at C -turn T -drand R`, the same T: it checks R against its own `-turn`, and keeps C, R
   and T in the phase's directory, so a coordinator started again takes them where none is given,
   and once the phase has a contribution, or has closed, refuses others. The last contribution is committed at
   least 5 minutes before R (see the close, below); to leave more time, choose a
   later round than `beacon` names (quicknet gives one every 3 s, so 200 rounds more is 10
   minutes): `coordinate` refuses only one too early.
10. **Announce, for the Phase 2:** C, T and R; the circuits' commit, each circuit's R1CS sha256
   and the start's sha256 (`phase2-new` prints them); and the SRS sha256 it starts from,
   `982e90fd0f409044177224475beda58bccafc278232e0083f432e41830ffcef9`, which the program pins
   (`version` prints it), once independently imported (below). One Phase 2, `enygma`, covers
   retail's and institutional payments' circuits ([ADR 0011](../docs/adr/0011-one-phase-2-for-the-protocols-shipping-together.md)),
   and its circuits are exported with `make ceremony-r1cs CEREMONY_R1CS=<a new directory>` at the
   announced commit. Participants run the program with nothing added: `COMMANDS.txt` holds one run
   line for each system.

### Deploying the coordinator with Docker

Use this after preparing `p2/state-0`, the Hermez SRS and the combined circuit export,
and publishing the participant release. Use the Dockerfile from the reviewed release commit.
The image packages that release's Linux executable and uses a digest-pinned Distroless base
with the CA certificates needed for HTTPS.

**Build on the Linux coordinator host.** Set `SRC` to the absolute path of the reviewed
checkout, `TAG` to the announced release tag, `ARCH` to `amd64` or `arm64` for the host,
and `BINARY_SHA256` to that platform's digest from the independent announcement.
In a shell with GitHub CLI, Docker with BuildKit, and `sha256sum`, run:

```bash
set -eu
REPO=raylsnetwork/Enygma
IMAGE="rayls-ceremony-coordinator:${TAG:?}"
asset="rayls-ceremony-linux-${ARCH:?}"
assets=$(mktemp -d)
gh release download "$TAG" --repo "$REPO" --pattern "$asset" --dir "$assets"
gh release verify-asset "$TAG" "$assets/$asset" --repo "$REPO"
(cd "$assets" && printf '%s  %s\n' "${BINARY_SHA256:?}" "$asset" | sha256sum -c -)
docker build --platform "linux/$ARCH" -f "${SRC:?}/enygma_ceremony/Dockerfile" \
  -t "$IMAGE" "$assets"
docker run --rm --network none --entrypoint /usr/local/bin/rayls-ceremony "$IMAGE" version
```

Compare the reported commit, coordinator URL, signing key and opening digest with the
announcement. The temporary build context contains only the public release asset.

For a rehearsal before a release exists, run `make ceremony-dist` in the clean checkout
with the rehearsal's `CEREMONY_URL` and public `CEREMONY_SIGN_KEY` in the environment.
Use `$SRC/enygma_ceremony/dist` as the build context in the same Docker build command
and give the local image a rehearsal tag.

**Run the signed Phase 2.** This example uses rootful Docker Engine on Linux with direct
public ports 80 and 443, open admission and a 60-minute turn. The container runs as the
unprivileged host ceremony account. Set `HOST` to the announced DNS
hostname, `CLOSE` to the announced UTC close, and `ROUND` to the announced drand round.
Use a dedicated `/srv/ceremony` containing `ceremony.srs`, `ceremony.srs.json`, `r1cs/`,
`p2/` and `sign.key`. The host's `ceremony` account must be able to create `acme-cache/`
and `deny.txt` there, read the inputs, own the mode-0600 signing key and write the phase
and ACME cache directories. Keep backups
outside this directory. Run one coordinator per phase directory on a local Linux filesystem.

```bash
D=/srv/ceremony
sudo -u ceremony mkdir -p -m 0700 "$D/acme-cache"
sudo -u ceremony touch "$D/deny.txt"
docker run -d --name enygma-coordinator --restart=on-failure --stop-timeout 4200 \
  --user "$(id -u ceremony):$(id -g ceremony)" --read-only \
  --cap-drop ALL --security-opt no-new-privileges \
  --sysctl net.ipv4.ip_unprivileged_port_start=80 -p 80:80 -p 443:443 \
  --tmpfs /tmp:rw,noexec,nosuid,nodev,size=128m,mode=1777 \
  --mount "type=bind,src=$D,dst=/srv/ceremony,readonly" \
  --mount "type=bind,src=$D/p2,dst=/srv/ceremony/p2" \
  --mount "type=bind,src=$D/acme-cache,dst=/srv/ceremony/acme-cache" \
  "$IMAGE" -dir p2 -auth open -srs ceremony.srs -r1cs r1cs \
  -srs-sha256 982e90fd0f409044177224475beda58bccafc278232e0083f432e41830ffcef9 \
  -acme-domain "${HOST:?}" -acme-cache /srv/ceremony/acme-cache \
  -release-url "https://github.com/$REPO/releases/tag/$TAG" \
  -close-at "${CLOSE:?}" -turn 60m -drand "${ROUND:?}" -sign-key sign.key -deny-file deny.txt
```

For GitHub admission use `-auth github -github-client-id "$APP_ID"
-github-client-secret-file /srv/ceremony/github.secret` with a private, host-mounted secret
readable by the ceremony account. If the daemon remaps UIDs and GIDs, grant the mapped
host IDs access to the bind mounts. For any other port-forwarding setup, confirm that
the coordinator sees participants' distinct client addresses for its queue limits.

Follow startup with `docker logs -f enygma-coordinator`. The service starts answering
at `https://$HOST/v1/status` after it recomputes the opening. Reload an updated
`deny.txt` with `docker kill --signal=HUP enygma-coordinator`. Let the announced schedule
close production. For a maintenance stop, `docker stop enygma-coordinator` signals the
process directly and allows it to drain the active turn. Adjust the 4,200-second grace
period if your announced turn or storage needs more time. After maintenance or a host
reboot, resume an open phase with `docker start enygma-coordinator` using the original
data and key. A successful scheduled close leaves the container stopped and the full
phase on the host for verification and sealing.

## During a phase

- Avoid restarts. After a clean restart participants rejoin and the queue starts afresh. An interrupted
  publication follows the recovery procedure below.
- Watch the log and the page: an average turn close to `-turn`, many turns without a contribution,
  a queue one network keeps full, or a lined-up contributor who has not had a turn. The log warns
  when one network holds a large share of the phase's contributions, and when the phase nears
  `-max-contributions`, after which it answers every participant closed: if the contributions
  are being spent by one party across many networks, deny them before the lined-up contributors
  are shut out (a restart to raise `-max-contributions` also starts the per-address and
  per-network counts afresh). The log names
  the address each registration, queueing, turn and contribution came from, and logs refused
  registrations once a minute, by reason. A network holding the queue goes in the `-deny-file`
  (write the new file in the same directory and `mv` it over the old, so the coordinator never
  reads half of one), then `systemctl reload` (no restart).
- Lined-up contributors report when they got their turn, and publish their receipt at once.
- If publication fails, keep the entire phase directory and signing key. Announce nothing.
  Inspect the disk and kernel logs. After an I/O error, repair the storage and remount or reboot
  before restarting so recovery reads what survived. Restart with the same signing key. Recovery
  checks the durable state against the recorded decision and restores the exact entry. A state
  without a decision or public entry can be moved to `uncommitted`. Never remove
  `publication-pending.json` to resume a phase. If recovery cannot establish timely publication for a scheduled
  phase, retain the directory for inspection and start a fresh phase with a new round.
- A participant receiving an uncertain or missed-cutoff result should retain the digest shown.
  An operator can check a recovered contribution with `rayls-ceremony verify -dir <phase dir> -entries
  -head <head> -key <announced key> -drand <R> -mine <digest>`. Finding the bytes documents
  what survived. A missed publication cutoff still disqualifies the phase.
- The release's notes can be edited after publishing, and hold nothing participants run or
  check against: `COMMANDS.txt`, the programs and the tag cannot change. Watch the release's
  page for an edit all the same (`gh release view <tag> --json body` against the notes the
  workflow wrote), and announce any.
- Watch the organization's audit log for changes to the repository's `CEREMONY_*` variables, and
  `gh release verify <tag>` the release: neither should change while the ceremony runs.

## At the close: before announcing the head

The publication cutoff is five minutes before round R. A slow upload verification or state
sync can miss that cutoff, in which case the coordinator declines the contribution. If it has
already recorded the acceptance decision and cannot confirm publication in time, the phase
fails. A stalled disk can delay the close report. On a missed-cutoff notice, or if the head has
yet to be independently announced when R is released, start a fresh phase in a new directory
with a new round. Choose a later round in advance when the checks below need more time.

1. `coordinate` closes at C, and prints "Closed after N contributions", the head, and the commands
   for this and the seal, with the values it knows filled in (the receipts, the round and the
   close are yours). A phase stopped before C (an interrupt, a systemd stop) is not marked closed:
   started again, it carries on. If the stop is meant to end it, the program says to announce its
   head as for a close; then `systemctl disable` the unit too, so no reboot starts it again.
2. Find every lined-up contributor in the chain: `rayls-ceremony verify -dir <phase dir> -entries -head
   <the head> -ceremony enygma -key <the key> -drand <R> -mine <their receipts>` (a rehearsal's
   Phase 1: `-size <n>` for `-ceremony`; for a phase announced as unsigned use `-unsigned` in place of `-key` and `-drand`). It checks the
   entries make a chain to the head, each state has its entry's sha256, and each receipt is a
   contribution's, replaying nothing (every contribution was checked as it came in): as long as
   reading every state once takes, at the disk's speed (an `enygma` state is about 40 MB, so
   1,000 of them on a disk reading 125 MB/s take about 5 minutes). For a large phase, or a slow
   disk, choose a later round (Timing, above). If
   any is missing, announce nothing and seal nothing: find out why, and if need be run the phase
   again.
3. Announce the head and the number of contributions **before round R is out**. Publish the
   completed transcript on static storage. Publish the canonical `state-N` files and
   `state-N.json` entries from the stopped phase. Keep the full coordinator directory as the
   private recovery backup. Publish only a head confirmed and announced before R.

## Sealing

1. Seal from the coordinator's own directory, checked whole with `rayls-ceremony verify -dir <phase dir>
   -head <the head> -ceremony enygma -srs ceremony.srs -srs-sha256 <announced> -r1cs <dir> -key <the
   key> -drand <R> -mine <lined-up receipts>`; or, better, from a local copy fetched from the
   published one, which also shows the published copy is the same chain: `rayls-ceremony verify
   -static <published copy> -dir <copy>` and the same flags. (A rehearsal's Phase 1: `-size <n>`
   for `-ceremony`, `-srs`, `-srs-sha256` and `-r1cs`.) Either replays every step
   (for `enygma`, about 4 s each on 10 cores, 22 s of CPU: an hour for 1,000 contributions,
   longer on fewer cores), after recomputing the start, which takes as long as `phase2-new` did. Use a stopped, healthy coordinator directory or an immutable checked copy before sealing. The coordinator's own directory holds its `closed` file, if it has one (a phase
   closed at C does; one ended by a stop does not), and its `schedule` (a phase started with
   `-close-at` and `-drand` does); copy both into a fetched copy, which holds the states and
   entries only. The static copy also omits the coordinator's pending-publication marker.
   Before using a copy, establish that the source phase closed successfully and that the
   independently timestamped head preceded its beacon. Copying states from a disqualified
   phase cannot repair it. With the schedule or closed marker, the seal compares your round and
   close with the coordinator's record. An archive without either relies on your announced values.
   `verify -drand R` also refuses a chain whose last contribution was accepted at or after R came
   out, as the seal does. A pin, a head or a receipt given with nothing in it (an unset shell
   variable) is refused, not taken as left out.
2. The SRS is not sealed: it is imported from Hermez's powers of tau, once, before any Phase 2
   ([ADR 0010](../docs/adr/0010-the-srs-is-imported-from-hermezs-powers-of-tau.md)):
   `rayls-ceremony srs-import -ptau powersOfTau28_hez_final_18.ptau -out ceremony.srs`. Announce
   the SRS's sha256. (A rehearsal's own Phase 1 seals with `rayls-ceremony phase1-seal -transcript
   <the phase dir, or your copy> -head <the head> -include <lined-up receipts> -drand R -close-at C
   -key <the key> -out phase1.srs`; `-key`, the key announced, checks each signature as it seals,
   and `-unsigned` is only for a phase independently announced as unsigned.)
3. **Before any Phase 2 opens**, at least one party independent of the operator checks the powers
   of tau (its sha256 and BLAKE2b, and `snarkjs powersoftau verify`), imports it, and publishes
   the SRS's sha256 they got. It must be the announced one. A Phase 2 is only as sound as the SRS
   it starts from.
4. The Phase 2 starts from that SRS (`phase2-new … -srs ceremony.srs -srs-sha256 <announced>`), is
   served with it (`coordinate -srs … -srs-sha256 … -r1cs …`) and closes as above. Seal with
   `rayls-ceremony phase2-seal -ceremony enygma -srs ceremony.srs -srs-sha256 <announced digest>
   -r1cs <the directory of both protocols' exports> -transcript <phase directory> -head <announced head>
   -include <lined-up receipts> -key <announced key> -drand <R> -close-at <C> -keys <new directory>`.
   The seal also checks that the opening it regenerated from the SRS and circuits matches
   the archived opening linked by the first entry. Its `ceremony-seal.json` must name the announced SRS's sha256, and no record may say
   `"unverified": true`.
5. Approve the keys as the README says
   ([Approving production keys and verifiers](README.md#approving-production-keys-and-verifiers)):
   publish the approved sha256s of the SRS's record and the seal's; run `verify-keys` on the sealed directory
   against them; only then deploy, and only keys a record names; and run `verify-keys` again on the
   installed keys.

## Independent verifiers, for each phase

The reviewers and verifiers publish their results where the announcement says, each signed in a
way readers can check (a signed commit or tag in their own repository, say), and participants and
users look for them there, not on the coordinator's page.

1. Re-export the circuits at the announced commit and compare their R1CS sha256s with the
   announcement.
2. Import the SRS yourself from Hermez's powers of tau, checked as above (`srs-import`), and
   compare its sha256 with the announced one, which the program pins.
3. Reseal the Phase 2 with your own SRS and R1CS files, and `-include` the receipts you
   trust; compare every key's sha256, and
   `ceremony-seal.json`'s `srs_sha256`, with yours.
4. `rayls-ceremony verify -static <copy> -dir <a new directory> -head <announced head> -key <announced
   key> -drand <announced round> -mine <receipts>` for the published receipt of every trusted
   contributor, with the phase named: `-ceremony enygma -srs <SRS> -srs-sha256 <announced> -r1cs
   <dir>` (a rehearsal's Phase 1: `-size <n>`).
   Without `-srs` and `-r1cs` a Phase 2 ends `NOT VERIFIED`; without `-size` or `-ceremony`, any
   phase a host serves passes for the one meant. `-key` and `-drand` check every entry is signed
   with the key announced, for the round announced (a program built for the key takes it as
   `-key`'s default). Contributors do the same
   for their own, adding `-accepted <the acceptance their program printed>`. A signature
   shows whom the coordinator credited. For a lined-up GitHub contributor, compare the
   account ID and the receipt obtained through that contributor's own channel. If their contribution
   is missing, publish the evidence JSON (`-evidence FILE`) with the public announcement.
   `rayls-ceremony check-evidence -key <the announced key> FILE` can prove equivocation from the two
   signatures. For LEFT OUT it authenticates the signed statements and exits 1. A third party
   must replay the actual announced chain with the phase parameters, key, round, head and
   acceptance, including when the reported chain is empty. Check whether the contribution
   appears under another index.
5. Check that each phase's head was announced, publicly and with a timestamp you can check (the
   announcement channel's: a signed tag or commit in a mirror you trust, a post's time), before its
   beacon round came out (`rayls-ceremony beacon -when <the round>` says when it comes out). A head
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
  party with many identities looks like too. What counts is one contributor you trust in the
  Phase 2, found in the sealed chain (`-include`), on an SRS from Hermez's powers of tau, whose
  contributors you trust too.
- **"`verify` said OK, so this Phase 2 builds on Hermez's powers of tau."** Only with the SRS's
  announced sha256, the one the program pins, which an independent import confirmed.
- **"The program came from GitHub, so the coordinator did not choose it."** The repository's admins
  can change a release; what protects participants is the announced commit and sha256s, the
  reviewers' rebuilds, and the tag and release protections above.
- **"Core dumps are off, so my randomness is safe on a shared machine."** Any program running as
  the contributor can read it while it is drawn.
- **"The deployed keys are the ceremony's."** Only once someone resealed and compared, the
  verifier contracts included.
