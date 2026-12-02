# The SRS is imported from Hermez's powers of tau, and the ceremony runs no Phase 1

Supersedes ADR 0006 where it ties the SRS to a Phase 1 of the ceremony's own; a Phase 2 still starts only from the SRS announced for it, by its sha256.

A ceremony that ran its own Phase 1 asked every participant to run the program twice, days apart: once in Phase 1, and again in a Phase 2 that could only open after Phase 1 closed, its beacon round came out, and independent parties resealed it, which replays every contribution (about 45 s each at 2^18). A participant who came once added nothing to the other phase. The organizers want a participant to run the program once.

Phase 1, the powers of τ, is the same for every circuit up to its domain, and public ones already exist, run by large ceremonies with a beacon, in snarkjs's `.ptau` format.

- **The SRS is imported from Hermez's `powersOfTau28_hez_final_18.ptau`**: 54 contributions and a beacon, prepared for 2^18 constraints, the file snarkjs's README links with its BLAKE2b. The program pins it by its sha256 (`e970efa7…`) and BLAKE2b (`7e6a9c2e…`) (`ceremony.Hermez`), and `rayls-ceremony srs-import -ptau FILE -out SRS` refuses any other file, but in a rehearsal (`-rehearsal`).
- **The import checks what any file must be to hold powers of one τ** before writing: a `.ptau` of BN254, its sections whole; every point canonical, on its curve, in its subgroup and not at infinity; τ⁰ each group's generator and τ¹ not; the powers of τ in G1 and G2, and α's and β's in G1, powers of one τ (gnark-crypto's `SameRatioMany`), and β in G2 the β of β in G1 (a pairing); and the powers the file's last contribution names. These say the file is a powers of tau; that nobody knows its τ is what its contributions are for, and `snarkjs powersoftau verify` checks those, every proof and the beacon.
- **The SRS names its origin.** The file format's version is 3: an SRS is either imported, carrying the `.ptau`'s sha256, BLAKE2b and count of contributions, or sealed from a Phase 1 of the ceremony's own (rehearsals only, until a later change removes Phase 1). Its sha256, which every Phase 2 state records, names the import as it named the Phase 1. `srs-import` writes `<out>.json` beside it.
- **The import is deterministic**: anyone importing the file gets the same SRS, byte for byte (`982e90fd…` with this program). `verify` and `phase2-seal` take `-ptau FILE` in place of `-srs-sha256`: they import the file again and use the SRS only if the import gives the same file. `-phase1`, the reseal of a Phase 1 transcript, is gone.
- **`verify-keys` takes only an SRS imported from Hermez's file** (`-srs-record-sha256`, the approved digest of the SRS's record, replacing `-phase1-seal-sha256`), and a Phase 2 record that names the same import. An SRS sealed from the ceremony's own Phase 1 is a rehearsal's.
- **Before a Phase 2 opens, parties independent of the operator** download the file, check its sha256 and BLAKE2b, run `snarkjs powersoftau verify` on it once, import it, and publish the SRS's sha256 they got. The operator announces that sha256, and every Phase 2 command pins it.
- **The program pins the SRS too** (`ceremony.HermezSRS`, `982e90fd…`), as the import is deterministic: a participant's program contributes to no Phase 2 on another SRS, with nothing to add to its command (`join -srs-sha256` names a rehearsal's); `phase2-new` starts a production Phase 2 from no other, whatever an SRS file says it was imported from; `verify-keys` takes no other SRS record; and `srs-import` refuses to write an import of Hermez's file that is not those bytes. A test pins a toy import's sha256, so a change to the SRS's encoding fails it before a release.

## Considered Options

- **Keep a Phase 1 of the ceremony's own.** Rejected: participants run twice, and a Phase 1 needs its own crowd, close, beacon and reseal before any Phase 2 can open.
- **The Perpetual Powers of Tau (`ppot_0080_18.ptau`).** It holds more contributions, and its file checks the same way. The organizers chose Hermez's.
- **Phase 1 and Phase 2 in one run of the program.** Rejected: a Phase 2 starts from a sealed Phase 1, so one participant cannot contribute to both in one sitting.
- **Taking the `.ptau` as it is, without checking its powers, since its digests are pinned.** Rejected: the checks cost about 4 s at 2^18, and they make any file the import takes, a rehearsal's too, one that is a powers of tau.

## Consequences

- **A protocol's keys are sound if one of Hermez's contributors discarded their randomness, and one participant in that protocol's Phase 2 discarded theirs.** The ceremony's own participants contribute to Phase 2 only.
- **The domain is 2^18**: no circuit of more than 262,144 constraints can be set up. The payments circuits' largest, Withdraw6, has 105,371 constraints.
- **State files of formats 1 and 2 are refused**, every kind: the header's version byte changed with the SRS's layout. No ceremony had run.
- **`enygma_payments/run_scripts/verify_production_keys.sh` takes `CEREMONY_SRS_RECORD_SHA256`** in place of `CEREMONY_PHASE1_SEAL_SHA256`.
