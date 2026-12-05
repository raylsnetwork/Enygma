# Run the Enygma ceremony

Use the same signed Phase 2 workflow for a short test or the public ceremony. Give each run
its own phase directory, signing key and UTC submission deadline. Both use the pinned
Hermez import and the live drand quicknet beacon. [drand quicknet API](https://docs.drand.love/developer/API-v1/drand-http-api/)

## Prepare

From the reviewed repository checkout, set `WORK` to a new absolute directory on local
storage. Keep `sign.key` private. Install Go 1.26 or later.

```sh
mkdir -m 700 "$WORK"
BIN="$WORK/rayls-ceremony"
SRS="$WORK/ceremony.srs"
R1CS="$WORK/r1cs"
PHASE="$WORK/p2"
PTAU="$WORK/powersOfTau28_hez_final_18.ptau"

go -C enygma_ceremony build -o "$BIN" ./cmd/rayls-ceremony
curl -fL https://circom.info/powersOfTau28_hez_final_18.ptau -o "$PTAU"
"$BIN" srs-import -ptau "$PTAU" -out "$SRS"
SRS_SHA256=982e90fd0f409044177224475beda58bccafc278232e0083f432e41830ffcef9
make ceremony-r1cs CEREMONY_R1CS="$R1CS"
"$BIN" phase2-new -ceremony enygma -srs "$SRS" -srs-sha256 "$SRS_SHA256" \
  -r1cs "$R1CS" -out "$PHASE/state-0"
"$BIN" signing-key -out "$WORK/sign.key"
"$BIN" version
```

For the public run, have two independent reviewers review the commit, run
`snarkjs powersoftau verify` on the pinned file, repeat the import and export, and confirm
the opening digest against `version`. For another run of the same circuits, reuse the
reviewed inputs and copy `state-0` into a fresh phase directory. [Hermez source and published hash](https://github.com/iden3/snarkjs#7-prepare-phase-2)

## Set the deadline and start

Set `CLOSE` to the desired RFC 3339 UTC deadline in whole seconds. The coordinator
recomputes the opening before accepting participants, which can take several minutes.
For a short run, leave time for this check and at least one contribution. All uploads must
finish before `CLOSE`. The coordinator can finish checking uploads received in time. The
default beacon is the first quicknet round strictly after the deadline plus ten minutes
for checks and head publication.

```sh
"$BIN" beacon -close-at "$CLOSE"
```

Record that round as `ROUND` and the public signing key as `PUBLIC_KEY`. Publish the
deadline, round, coordinator URL, signing key, reviewed commit and the digests of the
SRS, opening and circuits in an independent timestamped announcement before opening a
public run. Line up at least one trusted contributor independent of the operator and ask
them to publish their receipt.

For a public release, set the GitHub repository variables `CEREMONY_URL`,
`CEREMONY_SIGN_KEY` and `CEREMONY_DRAND_ROUND`, and `CEREMONY_GITHUB_APP` if
using GitHub admission.

Release the reviewed commit with a protected `ceremony-v<number>` tag and immutable
release assets. Independently rebuild using the release's `BUILD` instructions and the
announced coordinator settings. Compare the binary digests and publish them with the
`COMMANDS.txt` digest. [Release workflow](../.github/workflows/ceremony-release.yml)

With `HOST` set to the coordinator's DNS name and TCP ports 80 and 443 reachable, run
the coordinator as a dedicated user with permission to bind the ports. Add
`-release-url "$RELEASE_URL"` to link the published release.

```sh
"$BIN" coordinate -dir "$PHASE" -srs "$SRS" -srs-sha256 "$SRS_SHA256" -r1cs "$R1CS" \
  -sign-key "$WORK/sign.key" -acme-domain "$HOST" -close-at "$CLOSE" -drand "$ROUND"
```

The coordinator publishes `sign_key` and `drand_round` at `/v1/config` as soon as
it starts serving. Source-built participants pass both values from the independent
announcement and stop before registration if either differs. If you omit `-drand`
from the coordinator command, it derives the round from `CLOSE`.

For a local test, replace `-acme-domain "$HOST"` with `-insecure-http` and run this
from the checkout in another terminal.

```sh
./join-ceremony http://127.0.0.1:8080 "$PUBLIC_KEY" -drand "$ROUND"
```

Use `coordinate -h` for TLS proxy and GitHub settings. Restart with the original phase
directory, inputs and signing key. The schedule is saved with the phase. Use a fresh
directory for a new deadline after any contribution or close.

For Docker on Linux, build the provided Dockerfile with a build context containing the
verified `rayls-ceremony-linux-amd64` or `rayls-ceremony-linux-arm64` release binary.
Check the release asset with `gh release verify-asset` and compare its announced SHA-256.
Pass the same `coordinate` flags as container arguments. Publish ports 80 and 443,
bind-mount the working files, and keep the phase directory and ACME cache writable by the
container user. Keep the signing key read-only and allow time for verification on shutdown. [Dockerfile](Dockerfile)

## Publish the head and seal

After the deadline, take `HEAD` from the coordinator's final output after it finishes
checking the last upload. Set `RECEIPTS` to the comma-separated published SHA-256
receipts from your independent contributors. Check them against the final head.

```sh
"$BIN" verify -dir "$PHASE" -entries -ceremony enygma -head "$HEAD" \
  -key "$PUBLIC_KEY" -drand "$ROUND" -mine "$RECEIPTS"
```

Publish the head and its timestamp in the announcement channel **before the round is
out**. If publication of any state is unresolved or the head misses the round, resolve
the phase's status before publishing it. A head first published after the round cannot
be used. Publish `state-*`, `schedule` and `closed` from the completed phase on an
immutable HTTPS mirror. Keep the full phase directory for recovery.

Once the beacon is available, seal the stopped coordinator's transcript or an immutable
copy with its schedule and closed marker. The seal replays the opening and contributions,
verifies the quicknet signature, and writes the keys and `ceremony-seal.json` together.

```sh
"$BIN" phase2-seal -ceremony enygma -srs "$SRS" -srs-sha256 "$SRS_SHA256" -r1cs "$R1CS" \
  -transcript "$PHASE" -head "$HEAD" -include "$RECEIPTS" -key "$PUBLIC_KEY" \
  -drand "$ROUND" -close-at "$CLOSE" -keys "$WORK/keys"
```

Independent reviewers repeat the seal from the published transcript and compare the
record and keys. Each phase needs at least one honest contributor who destroys their
secret. Keep keys from short test runs out of deployments. Publish the approved records
with the SRS and transcript, then verify the installed keys. [Key approval and deployment checks](README.md#approving-production-keys-and-verifiers)
