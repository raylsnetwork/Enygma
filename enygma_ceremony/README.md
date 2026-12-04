# Enygma setup ceremony

The ceremony runs Phase 2 for the retail and institutional payment circuits. It starts from
Hermez's published Powers of Tau and seals the transcript with a verified drand quicknet round. [Operator runbook](RUNBOOK.md)

## Join from source

Install [Git](https://git-scm.com/install/) and [Go 1.26 or later](https://go.dev/doc/install).
Open a new terminal and check `git --version` and `go version`. Check that the repository's
`main` points to the reviewed commit in the independent ceremony announcement. Set
`PUBLIC_KEY` and `ROUND` to the signing key and drand round in that announcement.

### macOS or Linux

```sh
git clone --depth 1 https://github.com/raylsnetwork/Enygma &&
cd Enygma &&
./join-ceremony https://enygma-ceremony.rayls.com/ "$PUBLIC_KEY" -drand "$ROUND"
```

### Windows Terminal (PowerShell)

```powershell
git clone --depth 1 https://github.com/raylsnetwork/Enygma
cd .\Enygma\enygma_ceremony
go run -buildvcs=true ./cmd/rayls-ceremony join -url https://enygma-ceremony.rayls.com/ -sign-key "$PUBLIC_KEY" -drand "$ROUND"
```

The source-built client requires both independent pins before it contacts the coordinator.
It refuses a coordinator that publishes another signing key or drand round before registration.

Enter a display name or press Return to stay anonymous. If prompted, sign in using the
announced GitHub app. Keep the terminal open through acceptance. Save the contribution
SHA-256 and the signed acceptance JSON outside the checkout. Publish your receipt through
your own channel.

For release binaries, including Windows, verify the SHA-256 of `COMMANDS.txt` and your
binary against the independent announcement. Then follow the commands for your platform. [Ceremony status](https://enygma-ceremony.rayls.com/)

## Verify your contribution

Use the head, signing key and drand round from the independent announcement. Check that
the head was published before the round using `rayls-ceremony beacon -when "$ROUND"`.
Download the transcript from the published mirror and check your receipt.

```sh
rayls-ceremony verify -static "$MIRROR" -dir "$TRANSCRIPT" -ceremony enygma \
  -head "$HEAD" -key "$PUBLIC_KEY" -drand "$ROUND" -mine "$RECEIPT" \
  -accepted "$HOME/enygma-acceptance.json" -srs "$SRS" -srs-sha256 "$SRS_SHA256" -r1cs "$R1CS"
```

Use the independently imported SRS and the reviewed circuit export described in the
runbook. Once you've saved and verified your receipt, you can remove the clone. [Prepare the inputs](RUNBOOK.md#prepare)

## Approving production keys and verifiers

Independent reviewers replay the seal and compare the circuit and key hashes. Approve the
SHA-256 of `ceremony.srs.json` and `ceremony-seal.json` through the release approval channel.
Keep those pins separate from the key bundle.

Run this on the sealed protocol directory and again on the installed key directory.
`PROTOCOL` is `enygma_retail_payments` or `enygma_payments`. Use that protocol's fresh
circuit export and keep the seal record at the key directory's root.

```sh
rayls-ceremony verify-keys -ceremony enygma -protocol "$PROTOCOL" -srs "$SRS" \
  -r1cs "$R1CS/$PROTOCOL" -keys "$KEY_DIR" \
  -srs-record-sha256 "$APPROVED_SRS_RECORD_SHA256" \
  -phase2-seal-sha256 "$APPROVED_PHASE2_SEAL_SHA256"
```

Generate verifier artifacts from the approved verifying keys. Confirm the deployed
verifier or registry entry against those artifacts. [Payments deployment checks](../enygma_payments/run_scripts/README.md#register-or-replace-proof-verifiers)

## Repository layout

| Path | Purpose |
| --- | --- |
| `cmd/rayls-ceremony/` | Participant, operator and verification commands |
| `ceremony/` | State formats, SRS import, contributions and key derivation |
| `coordinator/` and `participant/` | Contribution service and client |
| `transcript/` and `drand/` | Transcript checks and beacon verification |

Run `go test ./...` from this directory.
