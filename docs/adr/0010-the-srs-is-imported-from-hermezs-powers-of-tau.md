# The SRS is imported from Hermez's powers of tau, and the ceremony runs no Phase 1

Supersedes ADR 0006 where it ties the SRS to a Phase 1 of the ceremony's own; a Phase 2 still starts only from the SRS announced for it, by its sha256.

A ceremony that ran its own Phase 1 asked every participant to run the program twice, days apart: once in Phase 1, and again in a Phase 2 that could only open after Phase 1 closed, its beacon round came out, and independent parties resealed it, which replays every contribution (about 45 s each at 2^18). A participant who came once added nothing to the other phase. The organizers want a participant to run the program once.

Phase 1, the powers of τ, is the same for every circuit up to its domain, and public ones already exist, run by large ceremonies with a beacon, in snarkjs's `.ptau` format.

- **The SRS is imported from Hermez's `powersOfTau28_hez_final_18.ptau`**. The file has 54 contributions and a beacon and supports up to 2^18 constraints. `srs-import` checks its pinned SHA-256 (`e970efa7…`) and BLAKE2b (`7e6a9c2e…`).
- **The import checks what any file must be to hold powers of one τ** before writing: a `.ptau` of BN254, its sections whole; every point canonical, on its curve, in its subgroup and not at infinity; τ⁰ each group's generator and τ¹ not; the powers of τ in G1 and G2, and α's and β's in G1, powers of one τ (gnark-crypto's `SameRatioMany`), and β in G2 the β of β in G1 (a pairing); and the powers the file's last contribution names. These say the file is a powers of tau; that nobody knows its τ is what its contributions are for, and `snarkjs powersoftau verify` checks those, every proof and the beacon.
- **The SRS names its origin.** Version 3 records the imported `.ptau`'s SHA-256, BLAKE2b and contribution count, and can still decode older locally sealed SRS files. Each Phase 2 state names the SRS by SHA-256. `srs-import` writes `<out>.json` beside it.
- **The import is deterministic**: anyone importing the file gets the same SRS, byte for byte (`982e90fd…` with this program). `verify` and `phase2-seal` take `-ptau FILE` in place of `-srs-sha256`: they import the file again and use the SRS only if the import gives the same file. `-phase1`, the reseal of a Phase 1 transcript, is gone.
- **`verify-keys` checks the approved SRS record and Phase 2 seal**. The two records must identify the same pinned Hermez import.
- **Before a Phase 2 opens, parties independent of the operator** download the file, check its sha256 and BLAKE2b, run `snarkjs powersoftau verify` on it once, import it, and publish the SRS's sha256 they got. The operator announces that sha256, and every Phase 2 command pins it.
- **The program pins the resulting SRS** (`ceremony.HermezSRS`, `982e90fd…`). Both short runs and the public ceremony use that import and an announced drand quicknet round. See the [operator runbook](../../enygma_ceremony/RUNBOOK.md).

## Considered Options

- **Keep a Phase 1 of the ceremony's own.** Rejected: participants run twice, and a Phase 1 needs its own crowd, close, beacon and reseal before any Phase 2 can open.
- **The Perpetual Powers of Tau (`ppot_0080_18.ptau`).** It holds more contributions, and its file checks the same way. The organizers chose Hermez's.
- **Phase 1 and Phase 2 in one run of the program.** Rejected: a Phase 2 starts from a sealed Phase 1, so one participant cannot contribute to both in one sitting.
- **Relying on the pinned digests alone.** Rejected. The import also checks the powers.

## Consequences

- **A protocol's keys are sound if one of Hermez's contributors discarded their randomness, and one participant in that protocol's Phase 2 discarded theirs.** The ceremony's own participants contribute to Phase 2 only.
- **The domain is 2^18**: no circuit of more than 262,144 constraints can be set up. The payments circuits' largest, Withdraw6, has 105,371 constraints.
- **State files of formats 1 and 2 are refused**, every kind: the header's version byte changed with the SRS's layout. No ceremony had run.
- **`enygma_payments/run_scripts/verify_production_keys.sh` takes `CEREMONY_SRS_RECORD_SHA256`** in place of `CEREMONY_PHASE1_SEAL_SHA256`.
