# Enygma setup ceremony

## Join from source

You need Git and Go 1.26 or later on macOS or Linux. Open a terminal in the directory where
you want to create the `Enygma` checkout and run these commands.

```sh
git clone --depth 1 https://github.com/raylsnetwork/Enygma &&
cd Enygma &&
./join-ceremony https://enygma-ceremony.rayls.com/
```

The launcher builds the client on your computer and uses the public signing key checked into the
reviewed source for this URL. Compare the commit it prints with the reviewed commit published by the
ceremony organizers. During the contribution window, `main` points to that commit.

With open registration, enter a display name or press Return to stay anonymous. If asked to sign in
with GitHub, follow the device-code prompt in the terminal. Keep the terminal open while the client
waits for your turn and until it says the coordinator accepted your contribution.

**Keep your receipt outside the clone.** Save the line marked `your contribution sha256` and save the
single line of signed acceptance JSON in a separate file, such as `$HOME/enygma-acceptance.json`.
Publish your receipt through your own channel. After the ceremony closes, [verify your contribution
and optionally delete the clone](#verify-your-contribution-and-remove-the-clone).

Windows release binaries and instructions for building a specific commit are in the
[contribution guide](#contributing).

## How the setup works

A multi-party trusted setup for Enygma's Groth16 circuits, so that no single machine ever holds the
secret randomness (the "toxic waste") behind the proving and verifying keys. `make retail-keygen` and
the other keygen targets run gnark's single-party `groth16.Setup`: whoever runs it could forge
proofs. This tool runs the same setup as a chain of contributions, on gnark's `mpcsetup` (the
two-phase MPC of [Bowe, Gabizon and Miers](https://eprint.iacr.org/2017/1050)). **The keys are
sound as long as one contributor in each phase ran a program the coordinator did not choose and
discarded their randomness**, however many others collude, the coordinator included. So the
coordinator serves no participant code: participants get the program from the ceremony's GitHub
release, built in the open from a tagged commit, or build it from source. The release gives
transparency, everyone running GitHub's build of one public commit, not independence: whoever
controls the repository controls the release (its tags, its notes, the address built into it).
Independence comes from people independent of the organizers who review that commit and rebuild
it, and from an announcement, somewhere the repository's admins cannot edit, of the commit and
each program's sha256, which participants compare before running (below).

- **Phase 1** (the powers of τ) is not run here: the SRS is imported from Hermez's public powers of
  tau, 54 contributions and a beacon ([ADR 0010](../docs/adr/0010-the-srs-is-imported-from-hermezs-powers-of-tau.md)),
  and serves every circuit of every protocol up to 2^18 constraints.
- **Phase 2** runs once for retail and institutional payments, all their circuits at once, from
  that SRS ([ADR 0011](../docs/adr/0011-one-phase-2-for-the-protocols-shipping-together.md)): one
  contribution counts for both protocols' keys. DvP and DvP Auctions, which ship later, get a
  Phase 2 of their own then, from the same SRS. "One contributor in each phase" means one of Hermez's contributors and
  one in the Phase 2: a Phase 2 started from any other SRS is only as sound as whoever made it, however many
  contribute to it. So the program pins that import's sha256,
  `982e90fd0f409044177224475beda58bccafc278232e0083f432e41830ffcef9`: run by a participant, it
  contributes to a Phase 2 on no other SRS, with nothing for them to add; `phase2-new` starts one
  from no other but a rehearsal's; and `verify-keys` approves keys from no other.

Anyone with the ceremony's address can contribute during the announced window. A
participant runs one program, `rayls-ceremony`, from a terminal: it waits for their turn, adds the
machine's randomness to the latest state, uploads the result, and prints a receipt. The coordinator
checks every upload before anyone builds on it, and anyone can download the transcript and check
every step. The same program runs the coordinator and every check.

## Contributing

Open the ceremony's announcement: it gives the release's address, its commit, each program's
sha256, the sha256 of the release's `COMMANDS.txt`, the coordinator's address, the signing key,
for GitHub sign-in the app, and who reviewed and rebuilt the commit. For the short source workflow, see
[Join from source](#join-from-source). For the release binaries and the fully specified source commands
on each platform, use the release's `COMMANDS.txt` after checking its sha256 against the independent announcement.
Release notes can be edited after publication. Take executable commands only from the independent
announcement or the checked `COMMANDS.txt`.

1. **Get the commands, and check them.** In a terminal (PowerShell on Windows), download
   `COMMANDS.txt` from the release the announcement names, and print its sha256:

   ```bash
   curl -fsSLO https://github.com/<owner>/<repo>/releases/download/<the tag announced>/COMMANDS.txt && shasum -a 256 COMMANDS.txt
   ```

   ```powershell
   Invoke-WebRequest -UseBasicParsing https://github.com/<owner>/<repo>/releases/download/<the tag announced>/COMMANDS.txt -OutFile COMMANDS.txt; (Get-FileHash COMMANDS.txt -Algorithm SHA256).Hash
   ```

   (`sha256sum COMMANDS.txt` on Linux; PowerShell prints the digits in upper case.) **Compare it
   with the announcement**, and go on only if it matches. Then follow `COMMANDS.txt` for your
   system: its first command downloads the program and checks its sha256 against the release:
   **compare that sha256 with the announcement** too; then run it with the second, as it is:
   there is nothing to add. Downloaded this
   way, with `curl` or `Invoke-WebRequest`, the program raises no operating-system warning, signed
   or not. Or **build it from source**, at the commit announced (not the tag's name, which can be
   moved), the strongest option, since you trust only the code you build:

   ```bash
   d="$(mktemp -d)" && git clone --quiet --no-checkout https://github.com/<owner>/<repo>.git "$d/src" \
       && git -C "$d/src" checkout --quiet --detach <the commit announced> \
       && [ "$(git -C "$d/src" rev-parse HEAD)" = <the commit announced> ] \
       && go -C "$d/src/enygma_ceremony" build -o "$d/rayls-ceremony" ./cmd/rayls-ceremony \
       && "$d/rayls-ceremony" join -url <the coordinator's address> -sign-key <the key announced> -github-app <the app's client ID, as announced>
   ```

   (`-github-app` only for a ceremony that signs in with GitHub.) Built from source, the program
   knows no key or app but those you pass it: it then refuses a coordinator naming another app,
   and an acceptance signed with another key. The SRS it takes a Phase 2 on is in the source, as
   in the release. Each step runs only on the one before it, in a new directory: a checkout
   already on your machine, or a program built before, is never used. (`COMMANDS.txt` gives the
   same, one line, for each shell, PowerShell's checking each step's exit code, with the address,
   key and app the release was built with filled in: compare them with the announcement before
   you run them.) The program first prints
   the commit it was built from, and its own sha256: compare them with the announcement. Built
   from source, only the commit compares: your build has its own sha256. `go build` in a clone
   stamps the commit. `join-ceremony` uses `go run -buildvcs=true` to stamp it too.
2. **It joins.** Type a name to show in the transcript if you like, or leave it empty to stay
   anonymous. If the ceremony uses GitHub sign-in, it shows a code to enter at
   github.com/login/device.
3. **It waits for your turn.** Leave it running, and leave the program's file where it is: it
   contributes from that file only if it is still the one it checked at the start (off Linux, a
   file swapped in at the very moment its turn starts could still pass). If your laptop
   sleeps or your network drops for a few minutes you keep your place. It asks for your name
   once; if the coordinator restarts, it joins again by itself, under the same name. It takes at
   most 5 turns, and is told it is its turn at most 20 times, then stops: an honest coordinator
   gives one turn, and another or two after one lost to a network or a slow machine, and each
   turn draws new randomness on a state it hands over.
4. **Before contributing** the program verifies the production Phase 2 from the pinned opening
   through the exact state offered for your turn. The opening binds the imported Hermez SRS and
   the 12 release circuits. Compare the opening and SRS digests printed by `version` with the
   announcement. The client downloads public states and checks each contribution in order.
   Each state is about 40 MB, so joining after 100 contributions can require about 4 GB of
   downloads before your turn can complete. The default limit for history is 64 GiB. For a
   longer announced ceremony, `join -max-bytes N` raises the limit to N bytes.
   An unavailable or invalid chain stops the contribution
   before any contribution randomness is drawn. The program then adds your randomness and uploads
   the next state. For a rehearsal on another SRS, use `join -srs-sha256 <its announced sha256>`.
5. **You get a receipt:** your contribution's sha256, printed as soon as the coordinator accepts
   your contribution. Publish it yourself, somewhere the coordinator has no say. A release built
   for the coordinator's signing key (`version` names it) takes the coordinator's acceptance only
   signed with that key, the one announced, and prints it, one line of JSON: keep that line in a
   file. On a new contribution it checks the signed attribution against the name you supplied
   in open mode or the account you signed into on GitHub. It also checks the published entry
   against the signed acceptance. The signature shows anyone the coordinator accepted your contribution, as number so-and-so of this
   run of the phase: the run its drand round names, which the program prints to compare with the
   announcement (`join -drand <the round announced>` refuses, before anything is sent, a
   coordinator signing for another).
6. **After the close, check it counts.** Replay the public archive yourself or ask an independent
   verifier you trust to check that your receipt is in the announced chain. [Verify your contribution
   and remove the clone](#verify-your-contribution-and-remove-the-clone)

   If your contribution is not there, `-accepted` says what the coordinator did: it signed
   another record as yours (EQUIVOCATION: another contribution, or yours under another name or
   time), or accepted yours and left it out (LEFT OUT); should the chain hold your contribution
   under another number, it says so: you are in, and the coordinator signed two numbers for
   you. A pair signed with the key is printed as evidence though an entry elsewhere in the chain
   is damaged, or a static copy's later entry malformed (`verify` still fails, naming it).
   Publish the evidence JSON from `-evidence FILE` with the independently announced head.
   Anyone can check the signatures with `rayls-ceremony check-evidence -key <the announced key> FILE`.
   Two conflicting signatures prove equivocation. A signed acceptance and a signed statement
   about the head establish what the coordinator signed. For LEFT OUT the detached check exits
   with status 1. To establish omission, replay the public transcript up to the announced head
   with the phase parameters, key, round and acceptance. The replay checks the actual length
   and looks for the participant's bytes, including at another index.

The randomness comes from your machine (`crypto/rand`). It is drawn inside gnark's `Contribute`, in
a separate process that exits as soon as it has written your contribution, with core dumps off
where the system lets a program say so (macOS, Linux and the BSDs; on Windows, the system's
crash-dump settings decide): the
program never writes it anywhere, and the program you watch, which uploads the contribution and
prints your receipt, never holds it. Like anything in memory, it could still reach the disk if the
operating system moved that process's memory to swap or a hibernation file while it ran; full-disk
encryption (FileVault, BitLocker, LUKS) covers that.

Any program running as you while your contribution is made can read all of your randomness: it
can read the contributing process's memory (on Linux the program shuts out other processes of
yours that are not root and start reading after it begins, not one already there; elsewhere
nothing does), or replace the program before it starts. Other users' programs could in principle
learn some of it from timing, as gnark's arithmetic on it does not take the same time whatever it
is. So contribute from a machine, a virtual machine, a live USB or an account of your own that
runs nothing else you have not checked, with browser tabs closed, until the program says you are
done. One contribution kept secret is what the ceremony needs: yours counts if it stays yours.

The receipt is yours only if this program made it. If the coordinator says you have contributed
already, the program checks that against the contributions it made itself in this run, and against
the coordinator's transcript; for a contribution made in an earlier run, give the sha256 that run
printed: `rayls-ceremony join -mine <sha256>`. It never prints the coordinator's word as your receipt.
Nothing it prints from elsewhere can draw on your terminal either: a coordinator's messages, a
server's or a proxy's errors, a certificate's names, the names in a state. It drops the control
characters that start escape sequences, and keeps such text inside a line of its own, so it
cannot start a line that looks like a receipt. A certificate that does not verify stops the
program at once, without showing what the certificate says.

## Verify your contribution and remove the clone

After the close, get the final head SHA-256 and the URL of an independent, static transcript archive
from the public announcement. Check that the head was announced before the scheduled drand round.
Use the signing key and round announced for the ceremony, and the receipt you saved from your terminal.

From the `Enygma` directory, prepare the public inputs. The import checks the 302 MB Hermez download
against both pinned hashes. The export uses the payment circuits in your checkout.
If the announcement gives a separate commit for the circuits, use the export instructions for that
commit. [Exporting the Phase 2 circuits](#4-phase-2-once-for-the-protocols-shipping-together)

If you used a sparse checkout, first add the circuit sources from the `Enygma` directory.

```sh
GIT_LFS_SKIP_SMUDGE=1 git sparse-checkout add enygma_gnark_shared enygma_payments/gnark-server enygma_retail_payments/gnark_circuits
```

```sh
cd enygma_ceremony &&
curl -fLO https://circom.info/powersOfTau28_hez_final_18.ptau &&
go run -buildvcs=true ./cmd/rayls-ceremony srs-import -ptau powersOfTau28_hez_final_18.ptau -out ceremony.srs &&
make -C .. ceremony-r1cs CEREMONY_R1CS="$PWD/r1cs"
```

Run the full verifier with your independently saved receipt. It downloads the archive into a new
`verified-transcript/` directory inside the clone.

```sh
go run -buildvcs=true ./cmd/rayls-ceremony verify \
  -static 'ARCHIVE_HTTPS_URL' -dir ./verified-transcript -ceremony enygma \
  -head 'FINAL_HEAD_SHA256' -mine 'YOUR_RECEIPT_SHA256' \
  -key 'PUBLIC_SIGNING_KEY' -drand 'ANNOUNCED_ROUND' -accepted "$HOME/enygma-acceptance.json" \
  -srs ./ceremony.srs -srs-sha256 982e90fd0f409044177224475beda58bccafc278232e0083f432e41830ffcef9 \
  -r1cs ./r1cs
```

A successful run exits with status zero and prints `OK:` with the final head. It rebuilds the opening,
replays each contribution, checks the signatures and finds your receipt under that head. If you kept
only your contribution SHA-256, omit `-accepted` and its filename. The verifier still checks inclusion.
The saved JSON also lets it compare the coordinator's signed promise to the published entry.

**Optional cleanup (macOS or Linux).** After successful verification, keep your receipt, signed
acceptance and any verification output you want outside the clone. If verification fails, keep the
checkout and transcript to investigate. To reclaim the disk space used by your dedicated ceremony
clone and the transcript inside it, run this from its `enygma_ceremony` directory. Review the path
and size before confirming deletion.

```sh
clone=$(git rev-parse --show-toplevel) && du -sh "$clone" && cd "$(dirname "$clone")" && rm -rI -- "$clone"
```

## Running a ceremony

[RUNBOOK.md](RUNBOOK.md) is the organizers' checklist: the order of the steps below, from before
the release to the deployed keys, the announcements, and what each check does and does not prove.

### Quick start

1. On the Unix coordinator host, make the signing key with the program built from the commit to release
   (`go -C enygma_ceremony build -o /path/to/rayls-ceremony ./cmd/rayls-ceremony`):
   `/path/to/rayls-ceremony signing-key -out /srv/ceremony/sign.key` writes the key outside the checkout,
   where step 4's coordinator reads it, and prints its public half. For the source quickstart, set
   the public address and signing key in [join-ceremony](../join-ceremony). Set the matching repository variables
   `CEREMONY_URL=https://ceremony.example.org` and `CEREMONY_SIGN_KEY=<that public half>` (a
   ceremony's release is refused without it; a rehearsal's, tagged `ceremony-v1-rehearsal`, may
   have none), and push a tag `ceremony-v1`. The `ceremony-release` workflow builds the program, with the key built in,
   and publishes it as that tag's GitHub release (see "1. Release the participant program" below).
2. Import the SRS from Hermez's powers of tau ([§ 3](#3-the-srs-once-for-every-protocol)), export
   the circuits from a checkout of the commit they are frozen at, and make the Phase 2's start
   from both ([§ 4](#4-phase-2-once-for-the-protocols-shipping-together)), on any machine, then copy
   `ceremony.srs`, `r1cs` and `p2` to a server with a DNS name pointing at it (ports 80 and 443
   open). There, with the program from that release, choose the close and the beacon round:

   ```bash
   ./rayls-ceremony-linux-amd64 srs-import -ptau powersOfTau28_hez_final_18.ptau -out ceremony.srs
   make ceremony-r1cs CEREMONY_R1CS=r1cs
   ./rayls-ceremony-linux-amd64 phase2-new -ceremony enygma -srs ceremony.srs -srs-sha256 982e90fd0f409044177224475beda58bccafc278232e0083f432e41830ffcef9 -r1cs r1cs -out p2/state-0
   ./rayls-ceremony-linux-amd64 beacon -close-at 2026-12-08T15:00:00Z -turn 60m
   ```

3. Announce, before the coordinator takes anyone, somewhere the repository's admins cannot edit
   (and that records when): the release's address, its commit, each program's sha256
   (`SHA256SUMS`), the sha256 of its `COMMANDS.txt` (the release job printed it), the coordinator's
   address, the signing key's public half, the turn length, the close (in whole seconds) and its
   drand round. Give the SRS's sha256, the one independent parties got importing Hermez's powers of
   tau ([§ 3](#3-the-srs-once-for-every-protocol)). For the Phase 2 give its name, `enygma`, the
   protocols it sets up, the circuits' commit, each circuit's R1CS sha256 and the start's sha256.
   Name the independent reviewers who rebuilt the commit to the published
   hashes. Follow the announcement checklist in the [runbook](RUNBOOK.md#before-any-phase-opens).
4. Start the coordinator. Ports below 1024 need the right to bind them: as an ordinary user, give
   the program it once (`sudo setcap cap_net_bind_service=+ep ./rayls-ceremony-linux-amd64`), or run it
   as the systemd service below.

   ```bash
   ./rayls-ceremony-linux-amd64 coordinate -dir p2 -srs ceremony.srs \
       -srs-sha256 982e90fd0f409044177224475beda58bccafc278232e0083f432e41830ffcef9 -r1cs r1cs \
       -acme-domain ceremony.example.org \
       -release-url https://github.com/<owner>/<repo>/releases/tag/ceremony-v1 \
       -close-at 2026-12-08T15:00:00Z -drand <R> -sign-key /srv/ceremony/sign.key
   ```

   `-drand` is the round `beacon` printed, and `/srv/ceremony/sign.key` the key file of step 1,
   owned by the account that runs the coordinator and readable by it alone.

### What the coordinator needs

For a container deployment, follow [Deploying the coordinator with Docker](RUNBOOK.md#deploying-the-coordinator-with-docker).

- **A machine:** a Linux VM with 2 vCPUs, 4 GB of memory and 20 GB of disk, reachable on a DNS
  name with ports 80 and 443 open. The coordinator cannot run on a serverless host (Cloudflare
  Pages or Workers, Lambda): it keeps the queue in memory, the transcript on disk, and needs
  about 500 MB and 22 s of CPU to check each upload of the `enygma` Phase 2. `coordinate` and `append` run on
  Linux, macOS, FreeBSD and DragonFly BSD, and refuse to run elsewhere (Windows): there they
  could not lock a phase's directory, sync it to disk, or tell its free space. The participant's
  program, `verify` and the seals run everywhere, the seals into a directory whose file system
  supports hard links. On Windows use NTFS with persistent ACLs for a Phase 2 key bundle.
- **Disk:** 40 MB per contribution to the `enygma` Phase 2: 4 GB for 100 participants.
- **Slow steps:** the `enygma` Phase 2's start and seal each take about 19 minutes on a 10-core
  laptop, 100 minutes of CPU, at about 850 MB. They need not run on the server; but
  `coordinate`, given `-srs` and `-r1cs` to check the start, checks it each time it starts, which
  takes as long: close to an hour on 2 vCPUs. Restart it as rarely as you can, or give it more
  cores.

### 1. Release the participant program

Participants get the program from GitHub, never from the coordinator: the code that draws their
randomness must not be the coordinator's choice. But whoever has write access to the repository
can push a tag on any commit, edit a release's notes, change the variable the coordinator's
address is built from, and run the workflow (audit M7 to M10). The release alone shows only what
GitHub built; that the commit is sound, and is the one built, is for people outside the
repository's control to check.

1. In the repository's settings, turn on immutable releases (organization-enforced, if you can),
   so a release's files and tag cannot change once published; add two rulesets on
   `refs/tags/ceremony-v*`: one that restricts their creation, with only a non-secret team containing the release organizer
   or a designated GitHub App on its bypass list (the authorized actor pushes the tag), and one that blocks updates and deletions, with no bypass; keep write access
   to as few accounts as you can for the ceremony's length; and set the variable `CEREMONY_URL`
   to the coordinator's address, a plain `https://host[:port]`, and `CEREMONY_SIGN_KEY` to the
   public half of the coordinator's signing key (Phase 1, below): a release without it is refused,
   but a rehearsal's, tagged `ceremony-v<n>-rehearsal`.
2. Have people independent of you review the commit to release.
3. Push a tag `ceremony-v<n>` at that commit. The `ceremony-release` workflow
   (`.github/workflows/ceremony-release.yml`) checks the tag, the address and the key are plain
   (and that there is a key, but for a rehearsal's tag), builds with
   `make ceremony-dist`, in a job that can write nothing, and publishes, in another, only while the
   tag still names the commit built (a draft first, the tag checked before and after it is
   published):
   - `rayls-ceremony-<os>-<arch>` for macOS, Linux and Windows on x86-64 and ARM64, which join that
     coordinator when run with no arguments;
   - `SHA256SUMS`, and `BUILD`, the exact build command;
   - `COMMANDS.txt`, each system's commands (download and check, then run; and from source, with
     the coordinator's address, the GitHub app and the signing key passed in), and the provenance
     check below; the build job prints its sha256, which the announcement gives;
   - a provenance attestation for each binary and for `COMMANDS.txt`. Check one with
     `gh attestation verify <file> --repo <owner>/<repo> --signer-workflow
     <owner>/<repo>/.github/workflows/ceremony-release.yml --source-ref refs/tags/<tag>
     --source-digest <the commit> --deny-self-hosted-runners`: that GitHub's runner built it, with
     this workflow, from that commit. It does not cover `CEREMONY_URL`, nor what the code does;
   - release notes that open by asking participants to compare with the announcement, and hold
     no command: they can be edited after publishing, so they name `COMMANDS.txt` and say to check
     its sha256 against the announcement.

   It ends with `gh release verify`, which fails unless the release is immutable.
4. Have the reviewers rebuild the commit (`BUILD`) and compare with `SHA256SUMS`, then announce
   (Quick start, step 3).

The build is reproducible: `make ceremony-dist` uses the exact toolchain `go.mod` pins, with CGO
off, `-trimpath`, and none of the builder's own `go env` (`GOFLAGS`, `GOWORK`, `GOAMD64` and the
like), so anyone building the same commit from a clean clone with LF line endings
(`.gitattributes` makes them so; on Windows, clone with `git clone -c core.autocrlf=false`), with
the same URL, gets the same files. `make ceremony-repro` builds HEAD twice, from two clean clones
at different paths, each compiling from scratch, and compares (it leaves out changes not
committed). `CEREMONY_URL` is data: anything but a plain `https://host[:port]`, or nothing (for a
local build that joins no coordinator by itself), is refused before anything is built; so is a
`CEREMONY_SIGN_KEY` that is anything but 64 lower-case hex digits, or nothing. Locally
it writes the files to `enygma_ceremony/dist/`, replacing what was there.

### 2. How participants join (`-auth`)

The ceremony is always open to anyone with its address. `-auth` only says whether they also sign
in:

| `-auth` | Joining | Identity in the transcript |
|---|---|---|
| `open` (default) | Run the program from the release. | A name they type (any language, spaces and punctuation; up to 64 characters, with at least one letter or digit, no characters that draw nothing, and at most 4 marks above or below a character, 8 in all), or `anonymous`. |
| `github` | The same, after signing in with a GitHub account older than `-github-min-age` (30 days). Each account contributes once. | Their GitHub login. |

- **Limits for open and GitHub phases.** They guard the queue, so honest participants get their
  turn:
  - at most `-max-per-address` participants (3) from one network address are queued, or hold the
    turn, at once. A participant who comes back from another address is counted there only if it
    has room: asking from a full one is refused, and keeps no place alive. One more from a full
    address waits for a place, and joins as soon as there is one;
  - an address registers at most 100 times an hour, and only from a participant's program
    (a JSON request no other site's page can make its visitors send);
  - at most `-max-queue` (1000) are queued in all, and `-max-per-network` (10) from one network
    (below). When the queue is full, one from a network with at least two fewer queued than the
    network with the most takes the place of that network's latest entry not asking of late
    (`-presence`), or else its latest; so to fill the queue against newcomers, someone needs about
    `-max-queue` networks, one entry each;
  - one identity is given at most `-max-turns` (3) turns without contributing;
  - the phase takes at most `-max-contributions` (1000) contributions,
    `-max-contributions-per-address` (10) from one network address, and
    `-max-contributions-per-network` (10) from one network (below), each counted against both the
    address, and network, the turn was given to and the ones the contribution was uploaded from.
    A network is one ticket in the draw but holds many addresses (a home's IPv6 `/56` holds 256
    `/64`s), so without the per-network count one host could take every turn nobody else was
    asking for, a fresh `/64` every ten contributions, until the phase had taken all it takes
    and answered everyone else closed; with it, that takes `-max-contributions` divided by
    `-max-contributions-per-network` networks (100 by default), the same order as filling the
    queue. The counts start again when the coordinator restarts. The log warns, once, when one
    network has made at least 10 contributions and more than a quarter of the phase's, and when
    the phase has taken nine tenths of `-max-contributions`. Each contribution is a state file
    kept for the phase's life (50 MB at 2^18);
  - no turn is given while the disk under `-dir` has less free space than two states the size of
    the latest plus `-min-free-mib` (1024). The coordinator logs a warning, and turns resume once there is room;
  - it keeps at most `-max-sessions` (10,000) registrations at once, one address at most 16 (or
    twice `-max-per-address`; `-no-address-limit` lifts it). Full, it forgets a registration
    that neither queued its participant nor holds the turn, rather than refuse everyone new: of
    the address, its own idlest, and only one not used in the last `-presence` (so the programs
    behind one shared address do not forget each other while they ask, and a newcomer waits);
    of the coordinator, the idlest not used in the last `-presence` of the network holding the
    most, so whoever fills the table forgets their own first; else the idlest not used lately
    anywhere; else the idlest of the network holding the most; else, for a newcomer from another
    network, the idlest kept only by a turn that ended without a contribution. Only the one
    registration that queued, or holds the turn, is kept
    so, not every one its account or address opened. A registration stays alive by asking for
    its turn, or as the turn's holder (quiet for as long as `-turn-presence` allows); one whose
    turn passed on under them, still computing, keeps it a turn's length, so their upload is
    told the turn passed on, unless a full table forgets it for a newcomer from another network
    (their program then joins again). Room is looked for before GitHub is asked, so a registration with
    none costs GitHub nothing; it is told to try again in 2 minutes. Every registration counts
    against its address's hour, whatever comes of it, save one refused at once because GitHub
    sign-ins are held back as it arrives (one held back only by others arriving with it may
    still count). The addresses counted for that hourly
    limit are kept the same way, the oldest of the network counting the most forgotten for a
    new one. Refusals are logged once a minute, by reason, with how many and since when;
  - in a GitHub phase, GitHub is asked about at most 300 registrations a minute, and a network
    whose lookups confirmed no valid token 10 times in a minute (a token refused, a lookup cut
    short, GitHub failing), its lookups still under way counted so, is asked about no more that
    minute (everyone behind it waits with it); a token GitHub accepts costs its network nothing,
    and so does GitHub limiting the coordinator's app, which holds every network back. GitHub limiting the coordinator's app (a 429, or
    a 403 that says when to try again or that no requests are left) is a registration to try
    again when GitHub says (its `Retry-After`, or when its limit resets), and until then the
    coordinator asks GitHub nothing, and logs so; any other 403 is an error the log names. A
    token at its own rate limit is refused. The 300 a minute are still everyone's: junk tokens
    from 30 networks, or one valid token sent from many addresses, spend them, though the log
    shows it. The participant's program waits as long as it is told, for up to two hours in
    all (it gives up on a coordinator it cannot reach after ten minutes);
  - anyone may download the transcript's states (`verify` does), 16 downloads at once and one per
    network address. Each must keep up a pace of about 34 KiB/s. `verify` waits for a free slot:
    it asks up to 20 times, waiting as the coordinator says between (a minute at most).

  A "network address" is an IPv4 address, or an IPv6 `/64` (`-ipv6-prefix`): one host is given a
  whole `/64`. The log names the address each registration, queueing, turn and contribution came
  from, so an operator can see who holds the queue and block a network: at the firewall, or,
  behind a proxy of your own, with `-deny-file` (one address or CIDR a line, `#` comments). The
  coordinator re-reads that file on SIGHUP (`systemctl reload`), without a restart, which would
  empty the queue: a network denied leaves the queue, loses a turn it holds (one whose upload is
  coming in runs until the upload is refused), and is refused from then on, though anyone may
  still follow the phase. SIGHUP never stops the coordinator; a file it cannot read keeps the
  networks denied before. These
  limits cannot be turned off by accident: `-max-per-address` and `-max-per-network` are at least
  1, and `-no-address-limit` lifts them and the per-address and per-network contribution limits,
  for a phase whose participants all come from one address.
- **One coordinator to a phase.** `coordinate` locks `<dir>/.lock`, and refuses a directory
  another coordinator is serving. It syncs each accepted contribution, and the directory, to disk
  before telling its participant it is in (on macOS, out of the drive's cache too). The states
  and entries it writes are readable by anyone, to be published as they are.
- **The GitHub sign-in needs an OAuth app.**
  1. Create one under Settings → Developer settings → OAuth Apps → New OAuth App (any homepage
     and callback URL), and tick **Enable Device Flow**.
  2. Pass its client ID as `-github-client-id`, and set it as the repository variable
     `CEREMONY_GITHUB_APP` before tagging the release: the release's programs then refuse a
     coordinator that names another app (audit M4). Announce it with the release.
  3. Generate a client secret and put it in a file only the coordinator's user can read
     (`chmod 600`). Pass that file as `-github-client-secret-file`, never as a flag value.

  With the secret, the coordinator asks GitHub whether each participant's token belongs to the
  app, and admits no other token: a token another site or another coordinator was given for the
  same account is not a sign-in here.
- **How the sign-in works, and what the coordinator sees.**
  - A participant's program signs in on GitHub's device flow, directly with GitHub: they enter a
    code at https://github.com/login/device. The coordinator relays nothing. The program shows
    exactly one code, and says, in its own words, that GitHub's page must show the ceremony's app
    (its name and owner, as announced) and ask for nothing beyond the public profile, and which
    server the sign-in goes to. A coordinator's notice comes only after the sign-in, and in all
    the coordinator's text the program shows (notices, errors, names), what names GitHub's
    sign-in page or looks like a code is hidden: a coordinator could start a sign-in of its own,
    for an app with access to the participant's repositories, and ask for that code too (audit
    L16). The filter is best-effort (a code in lower case, or without its dash, passes); the
    program's own line is the rule: one code.
  - The program reads the account's login and numeric ID directly from GitHub. It then sends
    the token to the coordinator, which checks the account and its age. The coordinator sees
    each participant's token.
  - The program sends only an OAuth app's token (`gho_`) granted with no scope, which opens
    nothing but the public profile. It refuses, before sending, one granted with a scope (the
    coordinator named an app the participant once gave more), and one of a GitHub App (`ghu_`),
    which carries the account permissions granted to that app, such as writing SSH keys, while
    saying no scope (audit M4). The coordinator refuses both kinds too, the second before it
    asks GitHub anything.
  - Someone with write access to the ceremony's repository signs in with another account: a
    sign-in that gave a coordinator their access could change the release (audit M5).
  - A GitHub contributor is shown as their login and their account's id (`octocat (#583231)`):
    the account is the id, and a login can be renamed, or taken by another account later. A
    contributor you lined up counts when the receipt they published from their own channel is in
    the chain under their id; any server that names the ceremony's app could relay their
    sign-in as its own, so join only the address announced (a release's program warns of
    another) (audit L17).
  - The tokens stay valid after the ceremony:
    - a participant can revoke theirs under Settings → Applications → Authorized OAuth Apps;
    - the operator can revoke them all, under the app's settings, once the phase closes.
- **Soundness doesn't depend on the mode.** Contributions from many identities controlled by one
  person cannot weaken the keys while one honest participant contributes in each phase (Phase 1,
  and the protocol's Phase 2), in the chain sealed. What the limits and
  GitHub sign-in guard is the queue, so that honest participants get their turn.

### 3. The SRS, once for every protocol

The ceremony runs no Phase 1 of its own: it imports Hermez's powers of tau, as snarkjs's README
links it, `powersOfTau28_hez_final_18.ptau` (302,072,984 bytes, sha256
`e970efa7774da80101e0ac336d083ef3339855c98112539338d706b2b89ac694`, BLAKE2b
`7e6a9c2e5f05179ddfc923f38f917c9e6831d16922a902b0b4758b8e79c2ab8a81bb5f29952e16ee6c5067ed044d7857b5de120a90704c1d3b637fd94b95b13e`).

1. Import it: `rayls-ceremony srs-import -ptau powersOfTau28_hez_final_18.ptau -out ceremony.srs`.
   It refuses any other file (by both digests), and checks, before writing, that the file is a
   `.ptau` of BN254, its sections whole; every point canonical, on its curve, in its subgroup and
   not at infinity; τ⁰ each group's generator and τ¹ not; its powers of τ, α and β powers of one τ,
   and β in G2 the β of β in G1; and those the powers its last contribution names. It writes the
   SRS (50 MB, about 4 s), carrying the file's sha256, BLAKE2b and count of contributions, and its
   record, `ceremony.srs.json`. Anyone importing the file gets the same SRS, byte for byte: sha256
   `982e90fd0f409044177224475beda58bccafc278232e0083f432e41830ffcef9`.
2. Announce the SRS's sha256, and have at least one party independent of you check the file
   before any Phase 2 opens: its sha256 and BLAKE2b, `snarkjs powersoftau verify` on it (every
   contribution's proof, and the beacon), and `srs-import` of it, publishing the SRS's sha256
   they got. A Phase 2 is only as sound as the SRS it starts from: its keys take α and β from it,
   so whoever knew those could forge proofs however many contributed to the Phase 2. Any file
   decodes as an SRS, including one made from secrets someone kept; the independent import is
   what makes the announced sha256 Hermez's.

#### A Phase 1 of your own, for rehearsals

A rehearsal can still run a Phase 1 and seal it. A Phase 2 takes the SRS it seals only with
`-rehearsal`, and `verify-keys` never. The program takes a Phase 2 on that SRS only when told it:
the rehearsal's participants run `join -srs-sha256 <its sha256>`, not the release's
`COMMANDS.txt` line, which takes a Phase 2 on Hermez's import alone. (A rehearsal can instead
start its Phase 2 from Hermez's import, and use the release's line as it is.)

1. Start Phase 1: `rayls-ceremony phase1-new -size 262144 -out p1/state-0`. The domain must be a power
   of two from 2 to 2^28 (the largest BN254's FFT supports), and at least the largest circuit's
   constraint count. Each `export_r1cs` prints the counts. A domain past 2^18 also needs
   participants to raise `join -max-state`. The largest circuits:

   | Protocol | Largest circuit | Constraints |
   |---|---|---|
   | `enygma_dvp_auctions` | AuctionBatch | 159,468 |
   | `enygma_payments` | Withdraw6 | 105,371 |
   | `enygma_retail_payments` | Payment2in | 11,327 |
   | `enygma_dvp` | DvPInitiator | 6,151 |

   So 2^18 = 262,144 serves all four.
2. Pick when Phase 1 closes, and the beacon: a round of [drand](https://drand.love)'s quicknet
   that comes out after the close and after the last turn can end, its upload checked, so nobody
   can know it while contributing, or while the last contribution can still be refused. The last
   turn handed out before the close may run `-turn` past it, and its check takes about a minute,
   so `rayls-ceremony beacon -close-at 2026-12-08T15:00:00Z -turn 60m` names the first round out after
   the close, a turn and 10 minutes more: 5 to check the last upload, and 5 to announce the head
   (audit L12). `coordinate -close-at` takes its `-drand` (a rehearsal with no round:
   `-rehearsal`), and a close in whole seconds, as the closed marker and the SRS record it. A
   phase ended by hand, with no `-close-at`, has no round announced ahead: an unsigned phase
   only, as a signed one is started with its `-close-at` and `-drand` (a phase run to a
   schedule and stopped early keeps them: its seal holds to the schedule, as to a closed
   marker, a rehearsal's too, which then seals with that round, not `-unverified-beacon`). Its
   round is chosen after its stop, and announced with its head before it comes out, as a round
   any later binds nothing. A
   contribution whose check ends less than 5 minutes before the round is refused,
   not added, and so is one whose state the disk saves only past that cut-off (kept aside, in
   the phase directory's `uncommitted`, in no transcript); once a decision has been recorded, recovery preserves the exact entry.
   If the coordinator cannot confirm publication before the cut-off, the phase fails. The
   participant receives a separate status and the operator must start a fresh phase with a new
   round. A stalled disk can delay the close report beyond the cut-off. Past the cut-off once, a coordinator stays past it, though its clock be set
   back, and the head it prints is final in that run: nothing is committed after it, an upload
   whose check is still running when it is printed is refused (a later `append`, or a
   coordinator started again, reads the clock anew: set it right first). A seal holds the round to be out after the last contribution, by the time its entry
   names; it refuses a chain whose entries name no time, or times out of order, and `verify` says
   so first (the coordinator never stamps an entry before the one before it, though its clock go
   back). The phase's
   directory keeps the close, the round and
   the turn (`schedule`), which a coordinator started on it again takes where none is given;
   once the phase has a contribution, or has closed, it refuses others (before, a corrected
   schedule replaces the one kept). At its close or stop, `coordinate` says when the round comes
   out, or that it is out: a head announced once it is binds nothing, so a phase whose head was
   not announced before it (a coordinator down at the close, and started only after the round)
   is a failed close, to run again in a new directory from a new start, with a new round. A
   large phase, whose check at the close (`verify -entries`) takes minutes, needs a later round
   than `beacon` names (the runbook's Timing). A round named by an earlier `beacon`, which kept
   5 minutes past the turn, not 10, is too early: a phase not yet begun names another; one that
   has contributions is run again, in a new directory. Announce both, and give the round to
   `coordinate` as `-drand`: it refuses one too early, and records it at the close, so the seal
   takes no other. `-turn` is more than zero, in both commands.
3. Serve it, signing each contribution it accepts with the ceremony's key:

   ```bash
   rayls-ceremony coordinate -dir p1 -auth open -acme-domain ceremony.example.org \
       -release-url https://github.com/<owner>/<repo>/releases/tag/ceremony-v1 \
       -close-at 2026-12-08T15:00:00Z -drand <R> -sign-key /srv/ceremony/sign.key \
       -notice "Phase 1 closes 8 Dec 15:00 UTC; the beacon is drand quicknet round <R>."
   ```

   - **Signed acceptances** ([ADR 0009](../docs/adr/0009-each-acceptance-is-signed-with-an-announced-key.md)):
     make the key once in a private directory on the Unix coordinator host before the release,
     with `rayls-ceremony signing-key -out sign.key`. It writes
     the key to a new file only its owner can read and prints its public half: set that as the
     repository variable `CEREMONY_SIGN_KEY` before tagging, and announce it. The coordinator
     signs each entry it writes, with the phase (as every state of it names it) and its drand round
     (`-drand`), and sends
     the signed entry with its answer; the participant's program takes no acceptance not signed
     with the key built into it, and refuses a coordinator naming another. A phase is signed from
     its first contribution or not at all, with one key and one round: `coordinate` and `append`
     refuse a directory that holds otherwise, and a program built for a key signs with no other.
     Keep the file on the coordinator's host alone, owned by the account that runs the coordinator
     (`chown ceremony`, `chmod 600`; the program refuses one others can
     read), with a copy offline: whoever reads it can sign as the coordinator. Without
     `CEREMONY_SIGN_KEY` and `-sign-key`, nothing is signed, as for a rehearsal.

   - **Turns:** a turn lasts at most `-turn` (60 minutes), room for a slow laptop. The
     participant's program starts downloading the state at once, and sends a heartbeat three times
     every `-turn-presence` (2 minutes), at least every 10 seconds; the coordinator tells it how
     often. One that goes silent for `-turn-presence`, such as a laptop closed mid-turn, or that
     has not started downloading by then (a `HEAD` request is no download), loses the turn; so
     does one that has not started uploading within `-upload-within` (45 minutes, at most
     `-turn`) of first starting to download the state, however it keeps up heartbeats or
     downloads again: raise both for a large state and slow participants. The program's turn
     event carries that deadline. An upload, once started, has until the turn's end: a stalled or
     trickled one holds the turn no longer than `-turn`. A turn counts against its holder
     (`-max-turns`) and their network as it is given, used or not, so nobody stalls turns for
     free. `-turn-presence` must be at least twice `-poll`, so a program still asking always hears
     of its turn in time.
   - **How turns are given:** the ceremony is open to anyone, so its queue cannot be first come,
     first served: whoever queued many entries at the opening, from a household's addresses, would
     take every turn of the phase, and could fill it with contributions whose secrets they kept.
     A free turn goes instead to the earliest queued participant from a *network* drawn at random
     among the networks given the fewest turns: an IPv4 `/24` (`-fair-prefix4`) or an IPv6 `/48`
     (`-fair-prefix6`, no narrower than `-ipv6-prefix`), and in a GitHub phase also the account. A
     network is one ticket, however many it has queued, and queues at most `-max-per-network`
     (10) at once, so it cannot fill the queue alone. Within a network, its places and its turns go
     first come, first served: one who shares a network with someone queueing many entries waits
     behind them. Every turn given counts, used or not. So each
     network served moves behind every network not yet served, and queueing first wins nothing:
     to keep a participant from a network not yet served out with probability `1 - ε` over `T`
     turns, someone needs about `T/ε` networks, where 56 IPv6 `/64`s of one home were enough
     before. That bound is for a participant admitted throughout (registered, and asking, whenever
     a turn is drawn), among the first to become eligible: one admitted later, or refused for room
     a while, has less. The reach is narrower for one on a network already served (a campus, an office, a
     carrier's shared addresses where someone has contributed): someone with a fresh network for
     every turn can keep them waiting. The status page shows the turns that ended without a
     contribution: many, with an average turn near `-turn`, is the queue being held. Whatever
     happens to the queue, a seal's `-include` refuses a chain without the contributors you lined
     up, so a captured phase is never sealed: rerun it, or have a lined-up contributor contribute
     by hand (above).
   - **Waiting:** queued participants' programs ask every `-poll` (5 seconds). Only those who
     have asked within `-presence` (30 seconds) are drawn; one who has not, such as a laptop
     asleep, is passed over but keeps their place. One quiet for `-away` (10 minutes) leaves the
     queue. `-presence` must be at least twice `-poll`, and `-away` at least `-presence`. A
     program in the next draw says how many networks it is among; one behind networks served
     fewer turns says roughly how many are ahead of it. One whose address changes, to an address
     that already has `-max-per-address` queued, or in a network that already has
     `-max-per-network`, is refused there until it has room: its place, kept at its old address,
     lapses after `-away`.

   - **TLS:** `coordinate` serves participants over TLS, and will not start without one of:
     - `-acme-domain`, which gets and renews a certificate from Let's Encrypt (on ports 443 and
       80; port 80 sends everyone else to HTTPS). It keeps the certificate and the ACME account
       key in `-acme-cache`, an absolute path (by default `acme-cache` beside the phase's
       directory); give `-acme-email` for Let's Encrypt's notices.
     - `-tls-cert` and `-tls-key`, a certificate of your own: on `:443` by default, with port 80
       sending everyone to HTTPS.
     - `-trusted-proxy <address or CIDR,…>`, behind a TLS proxy of your own: plain HTTP on
       `127.0.0.1:8080` unless `-listen` says otherwise. A request from the proxy comes from the
       last address it put in `X-Forwarded-For`, so the proxy must append the client's address;
       a request from anywhere else counts as its own connection's address, whatever it says.
     - `-insecure-http`: plain HTTP on `127.0.0.1:8080`, for tests on this machine only.

     HTTPS answers carry `Strict-Transport-Security` (behind `-trusted-proxy` too: the proxy then
     terminates TLS and redirects port 80), so a browser that has visited once never uses plain
     HTTP again. The participant's program refuses plain `http://` but to this machine.

     One source (an address, or an IPv6 `-ipv6-prefix`) holds at most 32 connections at once,
     and one IPv6 /48 at most 128, 4096 in all on each listener (HTTPS, and the port-80
     redirect, each its own), a connection idle 30 seconds is closed, and the trusted proxies
     are not counted per source, but take their slots of the 4096: behind one, have it limit
     connections per client too. Past the 4096, a connection waits, not yet accepted and logged
     by no line, until one closes (the kernel drops it only should its queue of them fill):
     watch the count of open connections on the host. The transcript is encoded once per
     contribution and served the same to everyone, and every answer has a deadline, so a reader
     that never reads holds no copy of its own (audit M13, M14). An upload has until its turn's
     end to come in, over HTTP/1.1 or HTTP/2 alike, and its check time of its own (audit L8).
     For the public name, set a CAA record that names your certificate authority, and watch
     Certificate Transparency logs for certificates issued for it while the ceremony runs.
   - **Scheduled close:** at `-close-at` it hands out no more turns, waits for the one under way,
     answers read-only for 30 s more when a turn was under way or a contribution just accepted
     (the last contributor's program reads the transcript back),
     prints the transcript's **head** (the last contribution's sha256) and the seal command, and
     exits. A turn still under way at the cut-off, 5 minutes before the beacon round, adds
     nothing if it has yet to reach publication. A publication already in progress can hold up the
     report. A missed publication cutoff disqualifies the phase, and the close report instructs
     the operator to run it again. First find
     every contributor you lined up for the phase in this chain: `rayls-ceremony verify
     -dir <dir> -entries -head <head> -size <n> -key <the key> -drand <R> -mine <their published
     receipts>` (a Phase 2:
     `-ceremony <protocol>` for `-size`) checks the entries make a chain to the head and each state
     has its entry's sha256, replaying nothing (each contribution was checked as it came in), as
     long as reading every state once takes, before the round is out; the full `verify`, without `-entries`, about
     45 s a contribution at 2^18, comes before the seal. If one is missing, announce nothing and
     seal nothing: the queue is open to anyone, and a chain without
     them is one nobody you trust contributed to. Rerun the phase, or stop the coordinator, have a
     lined-up contributor contribute by hand on the latest state (`rayls-ceremony contribute -in <latest>
     -out <next> -prev <its sha256>`, `<next>` outside the phase's directory;
     add `-transcript <dir>` for a later production Phase 2 state), and add it with
     `rayls-ceremony append -dir <dir> -in <next> -name <their name> -sign-key <the key file>`, which
     checks it on top of the
     latest, writes it and its entry as an upload would be (`hand:<its sha256, cut short>` for
     identity), and prints the new head. It is the organizers' own step: it does not hold to
     `-max-contributions` or `-min-free-mib`; but it refuses once the phase's beacon round
     (`-drand`) is within 5 minutes of coming out, as no seal could then take the chain: the
     rescue is done before, or the phase is run again. Then
     **announce the head at once, before the beacon round is out:** the seal takes it, and
     refuses a chain that does not end there, so no contribution can be added after the beacon is
     known, nor any left off the end. The phase stays closed: the directory records it
     (`closed`), and a coordinator started on it again serves its transcript, read-only, for
     anyone to check. Publish the canonical states and entries from the completed phase on static storage. Keep
     operational files in the private recovery backup.
   - **Interrupting:** Ctrl-C (or a systemd stop) stops handing out turns early and waits for the
     one under way; a second Ctrl-C stops at once. An interrupted phase is not closed: started
     again, it carries on. Queued participants are told to keep waiting meanwhile, so a phase
     ends, and tells its participants, at its `-close-at` (given with its `-drand` when it is
     started: a phase with a contribution keeps its schedule). One stopped for good is ended by
     hand: announce its head as the runbook's close says; after an interrupt, its participants'
     programs keep trying to reach the coordinator for 10 minutes before they give up.
   - **Recovery:** keep the entire phase directory and its original signing key.
     Before the coordinator exposes a signed entry, it persists the state and the exact
     acceptance decision. Restart restores that entry even if its public name was lost. If
     timely publication is uncertain after an interruption in a scheduled phase, start a fresh
     phase with a new round. See the [runbook](RUNBOOK.md#during-a-phase). The queue, sessions, the hourly registration counts, the turns given
     without a contribution (`-max-turns`) and the contributions counted to each address are in
     memory, and start afresh.
   - **The start is checked** before the phase is served: a Phase 1's `state-0` must be where every
     Phase 1 of its size starts; a Phase 2's, where the SRS announced and its circuits make it
     start, so `coordinate` serves a Phase 2 only given `-srs`, `-srs-sha256` and `-r1cs` (as
     `phase2-seal` takes them), but for a rehearsal (`-rehearsal`).

   To keep it running as a service, a systemd unit:

   ```ini
   [Unit]
   Description=Enygma setup ceremony coordinator
   After=network-online.target

   [Service]
   # An account of its own, which owns /srv/ceremony (useradd --system ceremony), not root.
   User=ceremony
   Group=ceremony
   WorkingDirectory=/srv/ceremony
   # The release's rayls-ceremony-linux-<arch>, installed as /srv/ceremony/rayls-ceremony.
   ExecStart=/srv/ceremony/rayls-ceremony coordinate -dir p1 -acme-domain ceremony.example.org -release-url https://github.com/<owner>/<repo>/releases/tag/ceremony-v1 -close-at 2026-12-08T15:00:00Z -drand <R> -sign-key /srv/ceremony/sign.key
   AmbientCapabilities=CAP_NET_BIND_SERVICE
   Restart=on-failure
   # With -deny-file, `systemctl reload` re-reads it.
   ExecReload=/bin/kill -HUP $MAINPID
   # A stop hands out no more turns and lets the turn under way finish, for up to -turn;
   # started again, the phase carries on (a phase closed at -close-at stays closed).
   KillSignal=SIGINT
   TimeoutStopSec=65min

   [Install]
   WantedBy=multi-user.target
   ```

4. Seal it, with the head announced at the close:

   ```bash
   rayls-ceremony phase1-seal -transcript p1 -head <head> -include <lined-up receipts> \
       -key <the announced public key> -drand <R> -close-at 2026-12-08T15:00:00Z -out phase1.srs
   ```

   `-include` refuses a chain without every receipt given, and the record lists them; a seal
   takes at least one (the receipts of the contributors lined up). With a signing key (`-key`, or
   the one the program was built for), every contribution must be signed with it. This
   refuses round R unless it came out after the close and after the last contribution, and is
   the round the phase closed with (`<dir>/closed`, when `coordinate` was given `-drand`), then
   fetches it and checks its signature against quicknet's public key (pinned in `drand/`). It
   replays and checks every contribution up to the head (about 45 s each at 2^18), each file, as
   it reads it, holding the sha256 its entry gives (a file swapped after its entry was accepted
   is refused, naming it), and writes the SRS. `phase2-seal` holds its files to their entries
   the same way. The SRS carries what it was sealed from (the head, the number of
   contributions, the round, the close and the beacon), so its sha256 names that Phase 1, and so
   does every Phase 2 receipt built on it. Beside it goes `phase1.srs.json`, the same as a record. A seal checks before its
   work that neither is there already, and writes the record last, whole, as its mark that the
   seal is done: an SRS or keys with no record beside them are from a seal that did not finish.
   (`phase2-seal` likewise writes the keys, then `ceremony-seal.json`.) A rehearsal, and only one
   given `-rehearsal`, may go without `-include`, give the contributions as files, in order,
   instead of `-transcript` (files carry no round, close or signature to check), or take
   `-unverified-beacon <hex>`, a beacon nothing checks; each is said loudly, and the beacon is
   recorded, in the SRS too.
5. Announce the SRS's sha256, and have at least one party independent of you reseal Phase 1 from
   its announced head, round and close, with the published receipts of contributors they trust
   (`-include`), and publish the sha256 they got, before any Phase 2 opens.
   A Phase 2 is only as sound as the SRS it starts from: its keys take α and β from it, so whoever
   knew those could forge proofs however many contributed to the Phase 2. Any file decodes as an
   SRS, including one made from secrets someone kept; the independent reseal is what makes the
   announced sha256 Phase 1's seal.

### 4. Phase 2, once for the protocols shipping together

1. Freeze the circuits at a commit, and export each protocol's there, into its own directory of
   `<r1cs dir>`, named for the protocol: `go run ./cmd/export_r1cs -out <r1cs dir>/<protocol>`,
   from its gnark module: `enygma_retail_payments/gnark_circuits` and `enygma_payments/gnark-server`
   for `enygma`, the Phase 2 of retail and institutional payments (later, `enygma_dvp/gnark_circuits`
   and `enygma_dvp_auctions/gnark_circuits` for theirs).
   - It writes `<Name>.r1cs` for each circuit the protocol's gnark server proves, and `keys.json`,
     the paths that server loads each circuit's keys from.
   - Compiling is deterministic, so anyone re-exporting at that commit gets the same files.
   - The circuits are `<protocol>.<Name>`, exactly those the `keys.json` files name: every `.r1cs`
     file in a protocol's directory must be one of them. Without a `keys.json`, name them with
     `-circuits enygma_payments.Burn,…`. A constraint system two protocols export is refused,
     and so is a `.r1cs` file beside the protocols' directories. Every command that takes `-r1cs`
     prints each circuit with its sha256. (One protocol's directory alone is still taken, for a
     rehearsal of its circuits.)
2. Start the phase from the SRS announced: `rayls-ceremony phase2-new -ceremony enygma -srs
   ceremony.srs -srs-sha256 <its announced sha256> -r1cs <r1cs dir> -out p2/state-0`. It refuses
   any other file, and any SRS but Hermez's import unless `-rehearsal` says otherwise. It prints
   what the SRS was imported from, and the start's sha256: announce it, with the SRS's and each
   circuit's.
3. Serve it, with a new close time and beacon round, and the SRS and circuits so its start is
   checked: `rayls-ceremony coordinate -dir p2 -srs ceremony.srs -srs-sha256 <its announced sha256> -r1cs
   <r1cs dir> -close-at <C> -drand <R> -sign-key /srv/ceremony/sign.key …`, same address, same
   page, the same key. The page shows the SRS's sha256 and what it was imported
   from, and `join` prints the SRS's sha256 with each Phase 2 receipt, for participants to compare
   with the announcement.
4. Seal it, with the head announced at the close:

   ```bash
   rayls-ceremony phase2-seal -ceremony enygma -srs ceremony.srs -srs-sha256 <its announced sha256> \
       -r1cs <r1cs dir> -transcript p2 -head <head> -include <lined-up receipts> \
       -key <the announced public key> -drand <R> -close-at <the close> -keys <a new keys dir>
   ```

   - It writes each protocol's keys in `<keys dir>/<protocol>/`, each at its `keys.json` path, so
     that folder has the protocol's server's own layout (`scripts/keys/PaymentPK.key`,
     `keys/zkdvp/WithdrawPk6.key`, …), and `ceremony-seal.json`, at
     the root and in each protocol's folder: the head, the round, the SRS's sha256 and the powers of
     tau it says it was imported from (`import`), and each circuit's protocol and its constraint
     system's and keys' sha256.
   - The keys appear all together or not at all, with their record: they are written into a new
     directory beside `-keys`, which must not exist, and it is renamed to it once whole. Use an
     output parent writable only by the operator, especially on BSD where publication relies
     on the directory staying unused between its final check and rename. Output
     names that would land on one another (one file where letter case is not told apart, a key
     named `ceremony-seal.json`, a key a directory another is written under), and key paths
     beyond printable ASCII, with a name ending in a dot or a space, or with a name like a Windows
     short name (`~` and a digit), are refused before the SRS is read or anything replayed.
   - After an interrupted seal, inspect the `.<keys>.partial-*` directory. The record
     `ceremony-seal.json` is written last. If it is missing, the staging tree is incomplete.
     If the command reported a sync error, keep the tree private, correct the storage problem
     and verify the keys and record against the approved hashes on durable media. A visible
     record alone cannot establish that the writes survived. For a completed and verified
     tree, grant readers access throughout it (Unix: `chmod -R u=rwX,go=rX <it>`; Windows:
     use the folder's Security settings to grant read and traverse access), then move the
     whole directory into its unused final location. During a normal seal the CLI grants read
     access after the record has been saved (Unix directories 0755 and files 0644, or an
     inheritable Windows ACL). Check the directory with `verify-keys` before deploying anything from it,
     and install it as a whole: copy it beside the running service's key root, check the copy
     with `verify-keys`, then switch the service to it, never file by file over the keys in use.
     A caller using the library function `ceremony.SealPhase2` must provide a private output
     directory and publish the completed keys and record together. The function writes individual keys.
   - Copy each protocol's folder, its keys and record, over that protocol's gnark module's
     directory.
5. Stamp the keys and re-export what is built from them, as the protocol's keygen target does.
   For example, retail's README, "Regenerating Proving/Verifying Keys", covers `keys.src`, the VK
   exports and the verifier contracts.

DvP's server proves PrivateMint and the Payment-family circuits with retail's keys (PrivateMint's
verifier contract is shared, and the Payment-family circuits are retail's templates), so DvP's
export leaves them out. Take their keys from retail's Phase 2, as `make dvp-keygen` copies them
today.

Other commands:
- `rayls-ceremony info <state>` says what a state file holds.
- `rayls-ceremony check -prev A -next B` checks one step: that B is a valid contribution on top of A.
  It does not check A, or how A was reached; `verify` checks a phase from its start.
- `rayls-ceremony contribute -in A -out B [-transcript DIR] [-prev <A's sha256>] [-srs-sha256 <a rehearsal's announced SRS>]`
  checks a private copy of A before contributing. For the production opening, its pinned digest
  suffices. For any later production state N, give `-transcript DIR` containing `state-0`
  through `state-N`. The command checks every transition and requires the last state to match A.
  Use `-max-bytes N` for an archive larger than the default 64 GiB.
  The optional `-prev` additionally pins A to a digest you obtained independently.
  A rehearsal on another SRS uses `-srs-sha256`. The final name B is published in one
  operation and must be unused. Allow two state-sized files for the private input and
  contribution, plus one beside B when publication requires a copy. When the output volume cannot enforce private permissions, the private
  files reside in the user's temporary directory. Use an output directory whose writers
  you trust. After an interruption, keep `in` and `out` in the work directory until you have
  checked the recovered file with `rayls-ceremony check -prev A -next <work/out>` using the pinned
  original A. Compare its sha256 with the receipt when available, and verify the handed-over
  file has that sha256 before deleting the work directory.
- `rayls-ceremony append -dir <dir> -in <state> -name <name> -sign-key <the key file>` adds a
  contribution made by hand on a phase's latest state, while no coordinator serves the directory,
  signed with the round of the phase's contributions, or of its closed marker.

### Checking a ceremony

Anyone can check a ceremony without trusting the coordinator:
- **Every step:** `rayls-ceremony verify -static <published copy> -dir <dir> -head <announced head> -key <announced key> -drand <round>`
  downloads a phase's transcript and checks it from end to end, each step as it arrives, stopping
  at the first that fails. `-static` reads a copy of the phase's directory published apart from
  the coordinator, as it stands (`state-<i>` and `state-<i>.json`, from a release's downloads or
  object storage: it follows redirects over HTTPS, and takes the first entry the host answers 404 or
  403 for as the end); `-url <coordinator>` asks the coordinator, which can serve each
  reader a chain of its own. `-head` refuses a chain that does not end at the head announced at
  the close: every chain a host could serve is valid from the real start, and only the announced
  one counts. `-mine <receipt>,…` finds each receipt in that chain, and fails naming any that is
  not: run it with the published receipts of the contributors you trust. Every state must have the
  sha256 the transcript gives it and follow the one before it, and the phase must start where it
  should:
  - a Phase 1 where every Phase 1 of its size starts;
  - a Phase 2 where its SRS and circuits make it start. Give them, as `phase2-seal` takes them:
    `-srs ceremony.srs -r1cs <r1cs dir>`, with the SRS's announced sha256 (`-srs-sha256`), or with
    the powers of tau it was imported from (`-ptau powersOfTau28_hez_final_18.ptau`): `verify`
    then imports the file again, and takes the SRS only if the import is the same file.
    Without them, `verify` checks every step but ends `NOT VERIFIED`, with exit status 1.

  `-size <n>` (a Phase 1) or `-ceremony <protocol>` (a Phase 2) refuses a phase other than the one
  announced: a host can serve any phase. The verdict says which phase was checked.

  `verify` only adds to `<dir>`. Before it writes anything, it compares what the host serves with
  what `<dir>` holds, and refuses a host that now serves another history (a different
  contribution, a rewritten entry, or fewer contributions than before): the host has changed its
  story, and the copy is evidence of it. Keep it, and check into a new directory. `-sync` takes the
  host's history instead, moving what it contradicts into `<dir>/superseded-<time>`. `verify`
  downloads at most `-max-bytes` (64 GiB) in all, the transcript's JSON included, and
  `-max-state` (64 MiB) for one state, and reads a transcript an entry at a time, at most 100,000,
  their JSON at most 16 MiB in all (64 KiB an entry from a static copy). Without `-url` or
  `-static`, it checks `<dir>` as it is. It names the address it downloads from by its scheme,
  host and port alone in its output. Evidence omits the source URL. Static HTTPS redirects omit the referrer. It prints names exactly as quoted strings, and refuses a transcript whose names hold
  control characters.
- **Signatures:** a program built for the coordinator's signing key checks with it (`-key`, the
  key announced, for a source build). For a phase explicitly announced as unsigned use
  `-unsigned`; it rejects signatures and signing rounds. An omitted or empty key on a source
  build requires an explicit choice. A rehearsal can skip signatures with `-rehearsal -key ''`.
  In signed mode, every entry must be signed with it, all
  for one drand round, the one announced when `-drand` gives it (else a coordinator could sign a
  fork for a round of its own), and the verdict names the key and the round. The signature names
  the phase as every state of it does (a Phase 1's size; a Phase 2's protocol, SRS and circuits),
  which the participant's program checks against the state it contributed to. The seals take only
  the round a signed chain names. `-accepted <acceptance>`,
  repeated, finds a participant's signed acceptance (the line their program printed, or a file
  holding it) in the chain checked: in its place, another contribution signed as the same one of
  the same run is **EQUIVOCATION**, and a chain ending before it, a contribution the coordinator
  **LEFT OUT** (only with `-head`: a chain that does not end at the announced head may be a copy
  from before). Each prints its evidence whole, as one line of JSON in printable ASCII (a
  terminal changes nothing in it, and an error line, cut to 1,000 characters, holds none of it),
  and `-evidence FILE` writes it to a new file too: the verdict, the key, the phase, the round,
  the signed records, and for LEFT OUT the head, the length of the chain checked and the
  coordinator's signed entry for the claimed head, when available. `rayls-ceremony check-evidence
  -key KEY FILE` authenticates the signed statements. It can prove equivocation with the key
  alone. Every LEFT OUT verdict requires independent verification of the transcript at the
  announced head, including a chain reported empty. A host that
  now serves, signed, another entry for a contribution than the signed one a saved copy holds, at
  any place the two share, is reported as equivocation too, and nothing is written, `-sync` or not;
  an entry a saved copy holds unsigned or with a damaged signature, which the host serves signed,
  is contradicted, and `-sync` replaces it, keeping it aside.
- **State files:** a state is accepted only as the one encoding of what it holds (points written
  compressed), so its sha256 names it; a Phase 2 must hold at least one circuit, and each circuit at
  most 169 commitments, as many as gnark's Phase 2 seal takes (its contributions take 255). A Phase
  2's ceremony and circuit names are plain names (letters, digits, `_`, `.` and `-`, at most 64
  bytes), so no name in a state a coordinator hands out can act on a terminal or a shell. `join`
  also downloads at most `-max-state` (64 MiB, room for Phase 1 at 2^18) for a state, which bounds
  the memory a coordinator can make a participant's program use; raise it only for a ceremony
  announced as larger.
- **The keys:**
  1. Re-export the circuits at the announced commit and compare their sha256s.
  2. Check Hermez's powers of tau (its sha256 and BLAKE2b, and `snarkjs powersoftau verify`),
     import it with `srs-import`, and compare the SRS's sha256 with the announced one.
  3. Run `phase2-seal` over each Phase 2's transcript with its announced head, round and close, with
     `-include` the receipts of the contributors you trust, and with *the SRS your own `srs-import`
     wrote* (or `-ptau powersOfTau28_hez_final_18.ptau`), never a downloaded SRS taken on trust: a
     Phase 2 resealed from the SRS it was served proves nothing about its powers.
  4. Compare the keys' sha256s with the deployed ones, and with the seal's record
     (`ceremony-seal.json`), whose `srs_sha256` and `import` must be those of the announced SRS.

  A seal recomputes each phase's start itself, so a transcript that does not chain from the real
  start fails. It seals up to the announced head and no other chain, and takes only a drand round
  out after the close and the last contribution, so someone resealing with the announced head and
  round gets the same keys, or finds out.

## Approving production keys and verifiers

1. Record the protocol source commit, ceremony release, the SRS's announced
   sha256, and the Phase 2's announced head, close time and drand round. Review
   the Phase 2's contributions and record which independent participants
   confirmed their receipts. The keys need at least one honest contributor in
   Hermez's powers of tau and one in the Phase 2. A replay checks the
   transcript's cryptography. Independence still needs review.
2. From the protocol release checkout, run its `export_r1cs` into an empty
   directory. Independently import the SRS and replay the Phase 2 seal as above
   with the verified drand round. Match the SRS, circuit, proving key and
   verifying key hashes against the proposed release.
3. Publish the approved SHA-256 digests of `ceremony.srs.json` and
   `ceremony-seal.json` through the release approval channel. Pin them separately
   from the installed key bundle. Publish both records, the transcript and the
   SRS alongside the release.
4. Check the sealed key directory with `verify-keys` before deploying from it, and then, before
   using a production key bundle, its installed files, against the pins and the release's fresh
   circuit export.

   ```bash
   rayls-ceremony verify-keys -ceremony enygma -protocol "$PROTOCOL" -srs "$SRS" \
       -r1cs "$R1CS_DIR" -keys "$INSTALLED_KEY_ROOT" \
       -srs-record-sha256 "$APPROVED_SRS_RECORD_SHA256" \
       -phase2-seal-sha256 "$APPROVED_PHASE2_SEAL_SHA256"
   ```

   `-r1cs` is that protocol's own export. Run it first with `-keys` the protocol's folder of the
   sealed directory, which holds `ceremony-seal.json` at its root, before anything is deployed from
   it, and again with the installed key root, as above. Keep
   the SRS's record beside the SRS and the Phase 2 record at the key root.
   `verify-keys` checks the pins, takes only an SRS imported from Hermez's powers of tau, links
   the two records by the SRS and by the import it names (the file's sha256, BLAKE2b and count),
   refuses rehearsal seals (a beacon not from drand, a seal made with `-rehearsal`, or one naming
   no contributor it found) and compares every circuit of the protocol, and none of another's, and
   both keys at the paths in the export.
   Put only the verified files into the release. Single-party `make *-keygen`
   outputs and rehearsal keys are for development.
5. Export verifier artifacts from those verified VKs into a clean build directory.
   Review the build and bind each circuit to its verifier address or registry
   slot. Record the chain ID, address or slot and approved artifact hash. Use
   the protocol's deployment checks to confirm the registered key or runtime.

   | Protocol | Verifier verification |
   | --- | --- |
   | Enygma Payments | Check each enabled verifier against its approved VK and the reviewed runtime before registration. [Payments deployment guide](../enygma_payments/run_scripts/README.md#register-or-replace-proof-verifiers) |
   | Retail and DvP | Run each registry initializer with VK exports from the verified key bundle. The initializer reads every registered key back. Compile PrivateMint's verifier using retail's verified PrivateMint VK and compare the deployed runtime with the reviewed build on both deployments. |
   | DvP Auctions | Run `export_vk_init_auction` from the verified key bundle. Check the new registry is empty before initialization, then compare slots 0–5 with the approved registration transactions and check the Verifier and GenericGroth16Verifier runtimes against the reviewed builds. |

## What the coordinator can and cannot do

- **It cannot learn the keys' secret,** as long as one contributor in each phase ran a program it
  did not choose. It serves no participant code: participants run the program from the ceremony's
  GitHub release (built by the `ceremony-release` workflow from a tag, with `SHA256SUMS` and
  provenance attestations) or build it from source. A contributor who ran a program the
  coordinator served would be trusting the coordinator with their randomness; that is why there is
  no such path. Line up at least one contributor per phase whom outsiders trust, and who builds
  from source.
- **It cannot bias the keys,** given the procedure: contributions carry proofs that they build on
  the state before them; the coordinator checks them, and so does every seal. The head is
  announced at the close, before the beacon round is out, and the seals take nothing else; the
  beacon is a drand round out after the close and the last contribution, which the seals check.
  Someone who reseals with the announced head and round, and compares the keys, would see a
  coordinator or sealer who did otherwise.
- **It can mislabel the state it serves.** The production participant checks the complete
  opening digest and every public transition through its input before drawing randomness.
  Reviewers derive that opening independently from the Hermez import and the release circuits
  before the participant binary is tagged.
- **It can leave someone out,** by refusing or reordering turns, and it can tell someone it left
  out that they are in: everything the program checks of its contribution, the coordinator
  answers, and it could serve each participant a chain of their own. So a contribution counts only
  once its published receipt is found in the chain that ends at the head announced at the close,
  in a copy the coordinator does not serve (`verify -static … -head … -mine …`), and a seal with
  `-include <receipts>` refuses a chain without the contributors lined up for the phase. Signing
  its acceptances, it can still do so, but no longer without proof: a participant left out holds
  the coordinator's signed acceptance, and the announced chain then has another contribution
  signed in its place, or ends before it (`verify -accepted`). Someone between the participant
  and the coordinator, without its key, can refuse the participant but not tell them they are in.
- **Uploads come from anyone admitted,** so the coordinator bounds what one costs before checking
  it:
  - at most the previous state's size plus 64 KiB;
  - read by the turn's deadline;
  - decoded so that no length a file declares makes a decoder allocate more than a small multiple
    of the file's size (`ceremony`'s `body.bounded`; 23 times for the worst crafted Phase 2, as
    measured). Every decode is bounded this way, so a participant reading a coordinator's state is
    protected too, within `-max-state`;
  - accepted only as the one encoding of what they hold, so a state has one sha256;
  - decoded only with gnark's own domain size equal to the state's (`domainOf`). gnark sizes a
    Phase 1 or an SRS from a domain size inside it, and a crafted 0 made its decoder panic.
- **The page shows participants' names as text,** and is served with a Content Security Policy
  that runs nothing but its own script. It follows the phase and links to the release; it runs no
  participant code.

## Testing

`go test ./...` in `enygma_ceremony` runs whole ceremonies on small circuits, and more:
- **A busy phase** (`participant`'s `TestManyAtOnce`): 40 programs join at once. Alongside them,
  participants misbehave on their turn: they go silent, upload garbage, upload back the state
  they were given, or upload a real contribution after their turn has passed. Others give up
  while they wait. Every program finishes, each contribution once; nothing else is accepted; the
  transcript checks from end to end.
- **The fuzz targets' seeds.** `make ceremony-fuzz` (`FUZZTIME`, 1 minute by default, per target)
  then searches for inputs that fail them, in the readers below of what others send. Not
  everything is fuzzed: `FuzzRequests` drives the coordinator's handlers, not the HTTP server in
  front of them, and the GitHub sign-in, the release pipeline and the seals' readers of their own
  inputs have tests, not fuzz targets.

  | Target | Holds that |
  |---|---|
  | `ceremony` `FuzzDecode` | No bytes make a state's decoder panic, or allocate more than 64 times their size plus 8 MiB. Every refusal gives a reason. A state that decodes writes back byte for byte, so it has one sha256. |
  | `ceremony` `FuzzCheck` | `Check` never panics on any two files, and accepts only a different file numbered one past the state it builds on. |
  | `ceremony` `FuzzCheckEdits` | `Check` accepts a genuine contribution, and no edit of it: any changed, added or removed byte fails it. |
  | `ceremony` `FuzzContribute` | Contributing to any bytes never panics. |
  | `ceremony` `FuzzReencode` | As `FuzzCheckEdits`, with a point of the contribution first rewritten uncompressed, an edit no byte mutation makes: `Check` still accepts the genuine file only. |
  | `ceremony` `FuzzPhase2Shapes` | Contributing to a well-formed Phase 2 of any shape (circuits, commitments, lengths, challenge) never panics. |
  | `transcript` `FuzzLoad` | Whatever its entries hold, a transcript loads only as a chain. |
  | `transcript` `FuzzFetch` | Whatever a coordinator serves, `verify` writes only state files and their entries, inside its directory, and only states with the sha256 the transcript gives them (default options: no `-sync`, which `FuzzFetchSync` covers, no `-key`, no checking of steps). |
  | `transcript` `FuzzFetchSync` | Whatever a coordinator serves, `verify -sync` over a directory holding a copy writes nothing outside it, and loses nothing of the copy: each file is still there, or moved as it was into `superseded-<time>`. |
  | `participant` `FuzzAnswers` | Whatever a coordinator answers the participant's program (its registration, turn and state), the program neither panics nor hangs, prints no escape character, nor ends with an error holding one, and never says a contribution was accepted when none was made. |
  | `drand` `FuzzVerify` | No signature passes but drand's own. |
  | `coordinator` `FuzzCleanName` | A name is shown tidied, at least one letter or digit, every character a letter, mark, number, punctuation, symbol or plain space, none on a list of its own of characters that draw nothing, and at most 4 marks above or below a character and 8 of any kind on one. |
  | `coordinator` `FuzzRequests` | No request makes the coordinator's handlers panic or answer a 5xx (save a 503 saying when to try again), or leaves its transcript other than a chain holding at most the one contribution its one token could make. |
  | `coordinator` `FuzzUpload` | A turn holder's upload is accepted only if it is a genuine contribution, not edited. The transcript holds what was accepted, and only that. |
  | `internal/termsafe` `FuzzLine` | Any text, made one line to print, is valid UTF-8 with no line break, escape or C1 control, and no run of spaces or of fillers that draw empty cells. |
  | `internal/termsafe` `FuzzWriter` | Whatever the program prints, split anywhere across writes, reaches the terminal as valid UTF-8 with no escape, carriage return or C1 control. |

  The targets that need a genuine contribution make one in each fuzzing process. The fuzzer
  mutates an edit script applied to it (`internal/fuzzedit`), so the script means the same
  edits in every process.
- **Known vulnerabilities.** `make ceremony-vulncheck` checks the ceremony's code, and the
  dependencies it calls, against Go's vulnerability database, with `govulncheck` at a pinned
  version. It needs the network. Run it before tagging a release.

## Measured

On an Apple-silicon laptop:

- **Retail Phase 2** (six circuits, 802 to 7,439 constraints, on a domain of 8,192), measured
  while the payment trees were depth 8; at depth 16 the largest is 11,327 constraints, on a
  domain of 16,384, and this has not been measured again:
  - a contribution takes 0.5 s and a check 0.2 to 1.4 s; states are 1.5 to 2.2 MB;
  - `phase2-new` and `phase2-seal` take about 40 s;
  - the sealed keys pass every retail prove-handler test.
- **Importing Hermez's powers of tau** (`srs-import`, 2^18): about 4 s on a 10-core laptop, 23 s
  of CPU, writing a 50 MB SRS; most of it is the subgroup checks and `SameRatioMany`.
- **The `enygma` Phase 2 on that SRS** (retail's six circuits and institutional payments' six,
  Withdraw6 the largest at 105,371 constraints), on a 10-core laptop:
  - `phase2-new` takes 19 minutes (1,116 s), 99 minutes of CPU, at about 850 MB.
  - A contribution takes 11 s (75 s of CPU; 55 s on one core). A check takes 3.6 s, 22 s of CPU,
    at 505 MB. States are 40 MB.
- **Phase 1 at 2^18:** states are 50 MB. A contribution takes 75 to 85 s on one core, at 280 MB.
  A check takes 46 s, at 580 MB.
- **A full rehearsal at the real size,** one native participant and one in the browser (a path
  since removed) per phase, both phases sealed with real drand rounds:
  - Phase 1 at 2^18 sealed in 108 s; retail's Phase 2 started in 80 s and sealed in 62 s.
  - Retail's prove-handler tests, run with the sealed keys, prove with every one of its six
    circuits.
- **Auctions Phase 2 on the 2^18 SRS** (six circuits, AuctionBatch the largest at 159,468
  constraints):
  - `phase2-new` takes 5 minutes (310 s) at 545 MB, nearly all of it gnark evaluating
    AuctionBatch's constraints on one core. `phase2-seal` recomputes that start, so it takes at
    least as long.
  - A contribution takes about 3 s and a check 1 s; states are 14 MB.
- **Rehearsals on localhost:**
  - Open admission, with four copies of the program run with no arguments, from one address.
    The fourth waited for a place.
  - Then `verify`, and a seal with a real drand round.
  - Both phases on retail's circuits, with keys at retail's paths.

## Not built yet

- **Signed binaries.** The release's commands do not need them: `curl` and `iwr` do not mark what
  they download as coming from the internet, so neither macOS nor Windows warns. A binary
  downloaded with a browser and opened from the desktop does warn; signing it would take an Apple
  Developer ID and a Windows code-signing certificate.

## Layout

| Path | What |
|---|---|
| `ceremony/` | The library: state files, Phase 1, Phase 2, contribute, check, seal, key manifests. |
| `coordinator/` | The coordinator service: registration (open, or with GitHub sign-in), the queue, turns and heartbeats, checking uploads, the phase's page. It serves no participant code. |
| `participant/` | A participant's side: joining, waiting, contributing in memory, uploading, heartbeats, riding out restarts. |
| `transcript/` | A phase's transcript: its directory layout, fetching it, checking it end to end, and the coordinator's signatures on its entries. |
| `drand/` | Fetching a drand quicknet round and checking its signature. |
| `cmd/rayls-ceremony/` | The program. |
| `internal/testcircuits/` | Two small circuits (one with an in-circuit commitment) the tests run whole ceremonies for. |
| `internal/fuzzedit/` | Edit scripts, for fuzz targets that edit a contribution made in the fuzzing process. |
| `internal/termsafe/` | What keeps text from elsewhere from acting on a terminal: one line of plain text for a value, and a filter on everything the program prints. |

The module pins the gnark version every protocol's circuits are compiled with (v0.14.0): the
`.r1cs` files and state files are gnark's own encodings, which can change between versions.
