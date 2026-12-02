# Enygma DvP Private Swap Protocol

## System Entities

We assume a setting with three entities:

- Alice (the initiator)
- Blockchain (the verification and DvP coordination layer)
- Bob (the counterparty)
- Issuer (the administrator)
- Auditor (an authorized observer who can decrypt audit trails)
- Relayer (an authorized off-chain service that submits both proofs atomically)

```mermaid
flowchart LR
    A(["Alice"]) <-.-> C(["Blockchain"]) <-.-> B(["Bob"])
    I(["Issuer"]) <-.-> C
    AU(["Auditor"]) <-.-> C
    R(["Relayer"]) <-.-> C
```

### Adversarial Model

The adversary $$\mathcal{A}$$ aims to:

- break transactional privacy
- link inputs and outputs
- identify participants
- disrupt atomic settlement

We assume the blockchain correctly enforces the DvP smart contract logic and that the cryptographic primitives are secure.

---

## Key Generation

Each user generates:

- a **view keypair** using ML-KEM(post-quantum key encapsulation)
- a **spend keypair** using a hash-based construction (ZK-friendly)

$$
(pk^{\text{view}}, sk^{\text{view}}) \longleftarrow \mathrm{ML\text{-}KEM.KeyGen}()
$$

$$
sk^{\text{spend}} \longleftarrow {0,1}^{\lambda}, \qquad
pk^{\text{spend}} = \mathrm{H}(sk^{\text{spend}})
$$

where $\mathrm{H}$ is Poseidon (ZK-friendly hash).

**Key separation**: the spend key is used only inside ZK proofs;the view key is used only for key encapsulation.

---

## Registration

Each user publishes:

$$
(id, pk^{\text{view}}, pk^{\text{spend}})
$$

---

## Commitment Structure

Each note commitment has the following form:

$$
C= \mathrm{H}(pk^{\text{spend}}, salt, amount, token_{id})
$$

The owner can spend $Commitment$ by proving knowledge of $(sk^{\text{spend}}, salt, amount, token_{id})$ inside a ZK circuit and publishing the corresponding nullifier.

Each commitment is associated with exactly one leaf position in a Merkle sub-tree. The nullifier is:

$$
nf = \mathrm{H}(sk^{\text{spend}},\ globalIdx,\ vault), \qquad globalIdx = treeNum \cdot 2^{d} + leafIndex
$$

where $vault$ is the address of the vault the note is spent in (a public input the vault checks against its own address: the Payment family's `ContractAddress`, the DvP legs' `Vault`), $leafIndex$ is the position of the commitment within sub-tree $treeNum$ and $d$ is the tree depth: 16, `MerkleTreeDepth` in `gnark_circuits/templates/deployed.go`, which every note-spending circuit is compiled at and both deployments' init require as their configured `tree-depth`. A sub-tree holds at most $2^{d} - 1$ notes: the vault starts the next one when a transaction's notes would reach its last slot. The DvP deployment's `EnygmaErc20CoinVault` is the exception: no proof spends its notes (Enygma redeems them by commitment), so init registers it at depth 8 (`EnygmaErc20CoinVaultTreeDepth`), and each `depositThroughEnygma` pays for 8 levels, not 16. Every circuit that spends from a vault, the Payment family as well as the DvP circuits, uses this formula (the retired Erc721 ownership circuit aside, see below) (`NullifierTree` in `gnark_circuits/primitives/Nullifier.go`). $treeNum$ is a public input: folding it in gives the same slot in two sub-trees two different nullifiers, and the contract also uses it to route the nullifier check to the right sub-tree's map.

$vault$ gives one key's notes at the same $globalIdx$ in two vaults two unrelated nullifiers (see [Nullifiers across vaults](#nullifiers-across-vaults)).

The vault logs each leaf's position as it inserts it: `insertLeaves`, which every insert goes through, emits `LeafInserted(vaultId, commitment, treeNumber, leafIndex)` for each leaf. It decides once per call whether the call's leaves start a new sub-tree, and one transaction can make several calls, so a wallet rebuilds the sub-trees from these positions, not from the `Commitment` events, which carry none.

## Private Issuance

Before a user can participate in a DvP they need a private balance: a
commitment inserted into the on-chain Merkle tree that only they can spend.

Issuer steps:

1. Receives $(pk^{\text{spend}},\ amount,\ token_{id})$ from the recipient out-of-band.
2. Generates a random, non-zero $salt \longleftarrow {0,1}^{\lambda}$. With
   $salt = 0$, anyone could compute the tag of step 4 for every registered
   $pk^{\text{spend}}$ and so find the recipient, then find the amount by
   trying values against $C$. The reference client (`core.GnarkClient`'s
   `Erc20PrivateMintProof` and `PrivateMintProof`) refuses a salt that is
   missing or 0.
3. Computes:

$$
C = \mathrm{H}(pk^{\text{spend}},\ salt,\ amount,\ token_{id})
$$

4. Generates a ZK proof $\pi$ (PrivateMint circuit) attesting:

- $C$ is well-formed for the given inputs
- $0 \le amount < 10^{36}$ (range check)
- a note tag $tag = \mathrm{H}(pk^{\text{spend}},\ salt,\ contractAddress)$
  binds the proof to this deployment

   Its public signals are $(C,\ contractAddress,\ token_{id},\ tag)$: the
   amount stays private.

5. Calls `privateMint(vaultId, C, π)`, which verifies $\pi$, inserts $C$ into
   the Merkle tree of a mint-only vault (below) and emits
   `PrivateMint(vaultId, C, tag)`.
6. Delivers $salt$ and $amount$ privately to the recipient (out-of-band).

The recipient can now spend $C$ by proving knowledge of
$(sk^{\text{spend}},\ salt,\ amount,\ token_{id})$.

The tag is not an encryption. The chain carries only $C$ and $tag$, from which
nobody can recover $salt$ or $amount$, so the recipient learns them only
out-of-band (steps 1 and 6). No wallet in this repository scans `PrivateMint`
events, so the recipient cannot find or spend the note until the issuer
sends $salt$ and $amount$ again; the issuer keeps them for each mint. Mints carry no audit ciphertext, so the
auditor does not see them either.

### What `privateMint` enforces

A minted note has no deposit behind it: its value is only the issuer's
promise. `EnygmaDvp` keeps such notes apart from deposits.

- **Mint-only vaults.** `privateMint` takes only a vault the owner has
  flagged with `setVaultMintable(vaultId, true)`. Flagging calls the vault's
  `closeDeposits`, which closes it to every deposit path for good
  (`Erc20CoinVault.deposit` and `depositV2`, `Erc721CoinVault.deposit`,
  `EnygmaErc20CoinVault.depositThroughEnygma` revert `DepositsClosed`), and
  which the vault refuses (`VaultHoldsNotes`) once it holds a note while still
  open to deposits. Clearing the flag stops mints and leaves deposits closed.
  So a vault takes mints or deposits, never both, and a minted note is never
  paid out of other users' deposits. The issuer funds its mint-only vault
  itself, by transferring tokens to it, before minted notes are withdrawn. A
  vault is flagged best right after it is registered: one deposit in between
  makes it a deposit vault for good (see
  [Front-running that blocks a call](#front-running-that-blocks-a-call)).
- **One mint per commitment.** `privateMint` records each commitment it
  inserts and refuses it again, in any vault (`CommitmentAlreadyMinted`). The
  proof binds the deployment but not the vault, and a Groth16 proof can be
  re-randomized, so the record is keyed on the commitment, not on the proof.
- **A registered verifier.** `privateMint` reverts
  `PrivateMintVerifierNotRegistered` until the owner registers one.
  `registerPrivateMintVerifier` takes only an address that holds code
  (`PrivateMintVerifierHasNoCode`) and logs `OwnerCall`, whose calldata names
  the verifier, as the owner's other setup calls do.

### The owner's mint power

The owner (`DEFAULT_OWNER_ROLE` on `EnygmaDvp`) is the issuer, and is trusted
with what it mints. It chooses the verifier, the mint-only vaults and every
minted note, amount included, which no signal or event shows. Nothing onchain
records how much has been minted, so the holders of minted notes rely on the
issuer to back them. What the contract bounds is where minted notes go: never
into a vault that takes deposits. `privateMint` has no role of its own: every
holder of the owner role can mint, and with the role held by a
`TimelockController` each mint waits out the timelock's delay, as every owner
call does (see [Who holds the owner role](#who-holds-the-owner-role)). Other
owner calls carry their own trust (see
[Setup and owner calls](#setup-and-owner-calls)).

The dedicated Payment deployments (`scripts/cmd/deploy_payment` with
`init_payment`, and `enygma_retail_payments`' `deploy` with `init`) have two
vaults, and both take deposits. They deploy and register no
`PrivateMintVerifier` unless their config turns `"private-mint"` on, which the
committed configs do not. The owner can still register one later, and the
rules above hold for it too: freezing the Verifier's keys does not cover the
mint verifier, a contract of its own that the owner can register or replace at
any time. `scripts/cmd/init` registers one for the main deployment.

---

## DvP Overview

Alice and Bob agree on trade parameters:

- Alice sends $amount_{1}$ of $token_{id_{1}}$
- Bob sends $amount_{2}$ of $token_{id_{2}}$

We assume they each already hold input commitments:

$$
C^{\text{in}}A = \mathrm{H}(pk_A^{\text{spend}},\ salt_A^{\text{in}},\ amount_1,\ token{id_1})
$$

$$
C^{\text{in}}B = \mathrm{H}(pk_B^{\text{spend}},\ salt_B^{\text{in}},\ amount_2,\ token{id_2})
$$

The protocol enforces **atomic Delivery-versus-Payment (DvP)**:

- either both transfers occur
- or Alice recovers her funds through a revert commitment

---

## Transaction Structure (Alice → Blockchain)

<div align="center">

| $\pi_{A}$ | CTXT | $C^{\text{out}}_B$ | $C^{\text{out}}_A$ | ENC_TX_DATA | $C^{\text{rev}}_A$ | $nf_{A}$ | deadline |
| :-------: | :--: | :----------------: | :----------------: | :---------: | :----------------: | :------: | :------: |

</div>

---

## Transaction Creation (Alice)

### Step 1 — ML-KEM Encapsulation

Alice encapsulates to Bob's view public key:

$$
(ss_{B}, \mathrm{CTXT}) \longleftarrow \mathrm{ML\text{-}KEM.Encaps}(pk_{B}^{\text{view}})
$$

---

### Step 2 — Key Derivation

Alice derives an encryption key:

$$
k = \mathrm{HKDF}(ss_{B}, \text{"encryption key"})
$$

Alice derives Bob's output salt:

$$
salt_{B}^{\text{out}} = \mathrm{HKDF}(ss_{B}, \text{"note salt"})
$$

Alice derives her own output salt:

$$
salt_{A}^{\text{out}} = \mathrm{HKDF}(ss_{B}, \text{"Init Salt"})
$$

Alice derives her own output salt for revert commitment:

$$
salt_A^{\text{rev}} \longleftarrow {0,1}^{\lambda}
$$

The circuit does not constrain how this salt is made, only that $C^{\text{rev}}_A$ opens with it. The reference client derives it as `SwapRevertSalt(sk_A, nf_A)`, a Poseidon hash of Alice's spend key, $nf_A$ and a domain constant, so after `claimSwapTimeout` her wallet rebuilds the refund note (`SwapRevertNote`) without having stored the salt.

---

### Step 3 — Output Commitments

Bob's output commitment is:

$$
C^{\text{out}}B = \mathrm{H}(pk_B^{\text{spend}},\ salt_B^{\text{out}},\ amount_1,\ token{id_1})
$$

Alice's output commitment is:

$$
C^{\text{out}}A = \mathrm{H}(pk_A^{\text{spend}},\ salt_A^{\text{out}},\ amount_2,\ token{id_2})
$$

Revert commitment (Alice reclaims her asset if Bob times out):

$$

C^{\text{rev}}A = \mathrm{H}(pk_A^{\text{spend}},\ salt_A^{\text{rev}},\ amount_1,\ token{id_1})


$$

---

### Step 4 — Encrypt Transaction Data

Alice sets:

$$
m = token*{id*{1}} \parallel amount\_{1}
$$

and encrypts it as:

$$
\mathrm{[[TX_{ENC_TX_DATA}]]\_{k}} = \mathrm{AES\text{-}GCM.Enc}(k, m)


$$

This lets Bob verify what he will receive without Alice publishing plaintext on-chain.

---

### Step 5 — Nullifier

Let $leafIndex_A$ be Alice's leaf position in her sub-tree $treeNum_A$, and $globalIdx_A = treeNum_A \cdot 2^{d} + leafIndex_A$, and $vault_A$ the address of the vault her note is spent in.

$$
nf_A = \mathrm{H}(sk_A^{\text{spend}},\ globalIdx_A,\ vault_A)
$$

---

### Step 6 — Zero-Knowledge Proof (DvPInitiator circuit)

Alice generates $\pi_A$ proving (see §ZK Proof Statements for the full list).

---

Step 7 — Submission

$$
(\pi_A,\ \mathrm{CTXT},\ C^{\text{out}}_B,\ \mathrm{ENC_TX_DATA},\ C^{\text{out}}_A,\ C^{\text{rev}}_A,\ nf_A,\ treeNum_A,\ deadline)
$$

---

## Transaction Processing (Blockchain)

- the deadline is well-formed
- $block.timestamp \le deadline$
- $nf_A$ is not locked in sub-tree $treeNum_A$
- $nf_A$ is not spent in sub-tree $treeNum_A$
- $\mathrm{Verify}(\pi_A) = \mathrm{TRUE}$

If all checks pass:

$$
swap_{id} = \mathrm{H}(C^{\text{out}}_A,\ C^{\text{rev}}_A,\ nf_A,\ C^{\text{out}}_B,\ deadline)
$$

The blockchain:

- marks $nf_A$ as locked in sub-tree $treeNum_A$
- registers $swap_{id}$ as active with its deadline
- emits $(\mathrm{CTXT},\ C^{\text{out}}_B,\ \mathrm{ENC_TX_DATA},\ C^{\text{out}}A,\ swap{id})$

---

## Transaction Retrieval (Bob)

Bob receives: $\mathrm{CTXT},\ C^{\text{out}}_B,\ \mathrm{ENC_TX_DATA},\ C^{\text{out}}A,\ swap{id}$

---

### Step 1 — ML-KEM Decapsulation

Bob decapsulates:

$$

ss_B \leftarrow \mathrm{ML\text{-}KEM.Decaps} (sk_B^{\text{view}},\ \mathrm{CTXT})


$$

---

### Step 2 — Key and Salt Derivation

Bob derives the encryption key:

$$

k = \mathrm{HKDF}(ss_B,\ \text{"encryption key"})


$$

Bob derives his output salt and Alice's salt:

$$

\quad salt_B^{\text{out}} = \mathrm{HKDF}(ss_B,\ \text{"note salt"})




$$

Bob derives Alice's output salt:

$$

\quad salt_A^{\text{out}} = \mathrm{HKDF}(ss_B,\ \text{"Init Salt"})


$$

---

### Step 3 — Decryption

Bob decrypts:

$$

(token_{id_1},\ amount_1) = \mathrm{AES\text{-}GCM.Dec}(k,\ \mathrm{ENC_TX_DATA})


$$

If decryption fails, Bob aborts — the message was not addressed to him.

---

### Step 4 — Commitment Recompute

Bob recomputes his expected output commitment:

$$
\hat{C}B = \mathrm{H}(pk_B^{\text{spend}},\ salt_B^{\text{out}},\ amount_1,\ token{id_1}), \quad \hat{C}A = \mathrm{H}(pk_A^{\text{spend}},\ salt_A^{\text{out}},\ amount_2,\ token{id_2})
$$

Bob accepts if $\hat{C}_B = C^{\text{out}}_B$ and $\hat{C}_A = C^{\text{out}}_A$. Otherwise he aborts.

---

## Bob Completion

### Step 1 — Nullifier

Let $leafIndex_B$ be the leaf index of Bob's input commitment in sub-tree $treeNum_B$, and $globalIdx_B = treeNum_B \cdot 2^{d} + leafIndex_B$, and $vault_B$ the address of the vault his note is spent in.

Bob computes:

$$
nf_B = \mathrm{H}(sk_B^{\text{spend}},\ globalIdx_B,\ vault_B)
$$

---

### Step 2 — Zero-Knowledge Proof

Bob generates $\pi_B$ proving (see §ZK Proof Statements for the full list).

---

### Step 3 — Submission

$$
(\pi_B,\ C^{\text{out}}A,\ nf_B,\ treeNum_B,\ swap{id})
$$

---

## Finalization (Blockchain)

### Success Case

$$
(block.timestamp < deadline) ;\wedge; (block.timestamp \le deadline_B) ;\wedge; (\mathrm{Verify}(\pi_B) = \mathrm{TRUE}) ;\wedge; (nf_B\ \text{fresh in}\ treeNum_B) ;\wedge; (swap_{id}\ \text{active})
$$

The blockchain:

- marks $nf_A$ as spent in sub-tree $treeNum_A$
- marks $nf_B$ as spent in sub-tree $treeNum_B$
- inserts $C^{\text{out}}_A$ into the Merkle tree — Alice receives Bob's asset
- inserts $C^{\text{out}}_B$ into the Merkle tree — Bob receives Alice's asset
- marks $swap_{id}$ as completed

---

### Timeout / Failure Case

If Bob does not complete before the deadline, Alice triggers the revert path. The blockchain checks: $swap_{id}$ active, $block.timestamp \ge deadline$, $nf_A$ locked and not spent in sub-tree $treeNum_A$.

If valid:

- marks $nf_A$ as spent in sub-tree $treeNum_A$
- inserts $C^{\text{rev}}_A$ into the Merkle tree — Alice reclaims her asset
- marks $swap_{id}$ as failed

---

## Relayer Path (Optional)

When a relayer is registered, Alice and Bob submit their proofs off-chain to the relayer instead of directly to the blockchain. The relayer either submits both proofs atomically in one transaction, through $\mathrm{EnygmaDvp.swapOnGroupPair}()$ (or $\mathrm{exchangeOnGroupPair}()$):

$$
\text{Relayer} \xrightarrow{\;\pi_A,\;\pi_B,\;\text{all associated data}\;} \text{Blockchain}
$$

The off-chain relayer service (`relayer/`) takes this path, through $\mathrm{swap}()$ and $\mathrm{exchange}()$, which call these two with the fungible / non-fungible (or fungible / fungible) group pair fixed.

The owner registers and deregisters relayers at any time ($\mathrm{registerRelayer}$ / $\mathrm{deregisterRelayer}$). A relayer cannot forge proofs, and a lock it takes expires $\mathrm{MAX\_SWAP\_DURATION}$ after it is taken: from then on anyone can release it ($\mathrm{releaseExpiredRelayerLock}$), whether or not the relayer is still registered.

### SwapRelayer is test-only

The $\mathrm{SwapRelayer}$ contract files each leg as it arrives ($\mathrm{SwapRelayer.submitReceipt}()$): the first leg's note is locked ($\mathrm{EnygmaDvp.lockReceiptNullifiers}()$) until the second leg settles the swap through $\mathrm{EnygmaDvp.swap}()$, or until the swap's expiry (15 minutes to 30 days after the first leg), when anyone can cancel it ($\mathrm{SwapRelayer.cancelSwap}()$).

Only the Go tests deploy it; no deploy or init script deploys it or registers it, and the relayer service does not use it. **SwapRelayer must never be registered with $\mathrm{registerRelayer}$.** Registered, it would open these gaps:

- **Anyone can lock a published leg** (reconciled audit R-057). `submitReceipt` is permissionless and calls EnygmaDvp's relayer-only `lockReceiptNullifiers`, so anyone holding a published leg can lock its note until an expiry they pick, up to 30 days. That includes the counterparty's completing leg of a swap pending in EnygmaDvp.
- **Cancelling does not end the swap** (R-058). `cancelSwap` closes the swap only in SwapRelayer's own `closed` map and releases the lock. The cancelled leg is still a valid receipt, so the counterparty can still settle it through `EnygmaDvp.submitPartialSettlement`.
- **The expiry is not bound** (R-059). The first leg's `expiry` is a plain argument, checked only against the 15-minute and 30-day bounds; neither leg's proof binds it (the SwapRelayer form of #431).
- **The ciphertexts are not bound** (R-060). `ctI` and `ctII`, which the counterparty scans to discover the swap, are free arguments the leg proof does not bind, so a front-runner can file the leg first with false ciphertexts.
- **A cancel links the note's next spend** (R-061). `cancelSwap` releases the lock instead of spending the note into a fresh commitment, so the nullifier published with the cancelled leg is the one the note's next spend reveals. That links the spend to the leg and to whoever submitted it.

## What the chain sees: deposits, spends and exits

A note's commitment hides its owner, amount and token id, and a spend publishes a nullifier that only the owner can link to the note. The paths that move assets into or out of a vault are public, and spending in more than one vault can link notes. This section lists what each path publishes, as the code does it today.

### Deposits

`Erc20CoinVault.deposit(params)` and `depositV2(params, ciphertextI, ciphertextII)` take

$$
params = [amount,\ pk^{\text{spend}},\ salt,\ token_{id}]
$$

and `Erc721CoinVault.deposit(params)` takes $[token_{id},\ pk^{\text{spend}},\ salt]$ (amount 1). The vault pulls the asset from the caller and computes the commitment itself, $C = \mathrm{H}(pk^{\text{spend}},\ salt,\ amount,\ token_{id})$, so that the deposited amount and token are bound to the note (the C-1 fix: a commitment the caller computed could encode any amount).

As a result a deposit publishes the whole note opening in its calldata: the owner's spend public key, the salt, the amount and the token id, next to the depositor's address and the token transfer. The `UserRegistry` maps each registered account to its spend public key, so the deposited note's owner is public too. **Deposits do not hide the owner.** `depositV2` also emits `EncryptedNote(vaultId, C, ciphertextI, ciphertextII)` so that the owner's wallet can find the note by scanning; the ciphertext adds nothing the calldata does not already show.

What stays private is which spend is the note's: the nullifier that spends it needs $sk^{\text{spend}}$, so only its owner can link the two. That hides the note only among the notes of its own tree. Every spend publishes the number of its note's tree and the Merkle root it proves against, so the deposited note can be spent only by a spend that names its tree, and such a spend hides among the leaves that tree held at that root: at most $2^{d} - 1$, and few in a tree that has just started or in a quiet vault. Anyone who pays for deposits can add leaves of their own to a tree, which leaves fewer of a spend's candidates other users' notes; the depth sets what filling a tree costs. A [private mint](#private-issuance) creates a note without revealing its opening.

`Erc20CoinVault` takes only a note a proof can spend: an amount above 0 and below $10^{36}$ (`MAX_VALUE`, the bound the circuits put on every note value; a proof takes a zero-value input only as padding) and the vault's token id, `TOKEN_ID` (0), since the vault holds one ERC-20. Anything else reverts (`ZeroDepositAmount`, `AmountOutOfRange`, `InvalidTokenId`). Every Payment-family proof gives its outputs its inputs' token id, so a deposit of another id would pass that id on to every note paid from it, and each withdrawal of those notes would publish it.

### Nullifiers across vaults

Each vault numbers its own leaves from 0, so one key can hold notes at the same $globalIdx$ in two vaults (an Erc20 vault and the USDr vault, say): its own change notes do whenever a payment adds two leaves to each vault, and anyone can put a note for a registered key at a chosen position of a vault, since deposits take any $pk^{\text{spend}}$ and the next leaf index is public. The nullifier hashes the vault's address in, $\mathrm{H}(sk^{\text{spend}},\ globalIdx,\ vault)$, so the two notes' nullifiers are unrelated: a spend in one vault cannot be matched to a spend in the other, and a note planted at a victim's position in another vault does not mark the victim's spend. Each vault records its own spent nullifiers, so neither note can be spent twice. The formula does not name the chain: a key used on two deployments whose vaults share an address publishes the same nullifier for notes at the same position of each.

### Exits

An ERC20 withdrawal publishes its recipient address and amount. They are call arguments, and the vault pays the recipient with an ordinary token transfer. They also open output 0 of the proof, which the vault recomputes as $\mathrm{H}(\mathrm{uint160}(recipient),\ 0,\ amount,\ token_{id})$. The amount must be below $10^{36}$, the circuits' bound on every note value, and the token id must be the vault's `TOKEN_ID` (`AmountOutOfRange`, `InvalidTokenId`), as for a deposit. The onchain Poseidon reduces its inputs mod $p$, and with these bounds the amount it hashes is the amount the vault pays out.

| Function (`Erc20CoinVault`) | Receipt | Public | Change note |
| --- | --- | --- | --- |
| `withdrawV2(params, recipient, receipt)` | Payment or Payment2in, `StMessage = WITHDRAW_MESSAGE` | recipient, amount, token id; `PartialWithdrawal` event | inserted; no `EncryptedNote` |
| `partialWithdraw(params, recipient, receipt, ciphertextI, ciphertextII)` | as `withdrawV2` | as `withdrawV2` | inserted; `EncryptedNote` with the caller's ciphertexts |
| `partialWithdrawWithRelayerFee(...)` | PaymentRelayerFeePublic, `StMessage = WITHDRAW_MESSAGE` | as `withdrawV2`, plus the public fee | inserted, with the relayer's fee note; `EncryptedNote` with the caller's ciphertexts |

The VK slots these functions use (Payment 0, Payment2in 1, PaymentRelayerFeePublic 3) are the dedicated Payment deployment's. The main deployment registers other circuits in slots 1-3, so there only the 1-input `withdrawV2`/`partialWithdraw` verifies; a Payment2in or relayer-fee receipt reverts.

The change note itself stays private: its commitment hides the remainder, and the spent inputs are hidden behind their nullifiers.

**The change note's ciphertexts are not bound to the proof.** The Payment-family statements have a `CiphertextHash` slot, which every payment path checks against the ciphertexts it publishes (`CiphertextHash.sol`), but `_settlePartialWithdraw` does not check it: it emits whatever `ciphertextI`/`ciphertextII` its caller passes. Anyone who sees a pending `partialWithdraw` or `partialWithdrawWithRelayerFee` can settle the same receipt first with other ciphertexts, or with none. The recipient, amount and outputs are fixed by the proof, so nothing can be redirected, but the owner's scan finds a false or missing ciphertext for the change note. The circuit fixes the change note's salt to $\mathrm{H}(sk^{\text{spend}},\ nf_0)$, so the owner can always rebuild the note from its key and the transaction's `Nullifier` and `PartialWithdrawal` events (`core.WithdrawChangeNote`), without the ciphertexts.

**The legacy `withdraw` and `verifyOwnership` are retired** ([ADR 0012](../docs/adr/0012-retire-the-erc20-vault-legacy-paths.md)). They opened output 0 as $\mathrm{H}(\mathrm{H}(asset,\ amount),\ recipient)$ and $\mathrm{H}(\mathrm{H}(asset,\ amount),\ 0)$, two-input Poseidon hashes that no Payment-family circuit produces: each constrains every output to a four-input note commitment. So no receipt could reach them. They also checked less than `withdrawV2`: `withdraw` took a payment receipt (`StMessage = 0`) and inserted no change note. Both now revert `Erc20LegacyPathRetired`. `withdrawV2` and the partial withdrawals take only receipts whose `StMessage` is `WITHDRAW_MESSAGE`, and the payment paths refuse that value, so a withdrawal receipt settles only as a withdrawal.

### Erc721 vault: legacy paths

The ERC721 vault takes token IDs below the BN254 scalar field modulus in `deposit` and `withdraw`.

`Erc721CoinVault.transfer`, `withdraw` and `verifyOwnership` verify against VK slot 1 (`VK_ID_ERC721_1`), which the main deployment's config assigns to `OwnershipErc721`. That circuit's template is gone and its keygen is commented out (`gnark_circuits/cmd/keygen`), so no proof for these paths can be made. (Its nullifier was the old $\mathrm{H}(sk^{\text{spend}},\ leafIndex)$, which is why `checkReceiptConditions` takes these receipts only in tree 0.) NFTs move into the vault through `deposit` and leave it only as DvP legs (`checkDvpReceiptConditions`, VK slot 24), so an NFT never leaves the shielded pool for a public address.

---

## Setup and owner calls

### Setup call order

`scripts/cmd/init` makes the owner's setup calls in this order.
`scripts/cmd/init_payment` makes the subset the Payment deployment needs
(`initializeDvp`, its keys, then its two vaults) in the same order, freezes
the Verifier between its keys and its vaults, registers a mint verifier only
when its config asks for one, and ends with the owner settings and an
optional handover (see [Init for the Payment
deployment](#init-for-the-payment-deployment)).

1. `Verifier.initializeVerifier`, then `Verifier.grantRole` so that
   `EnygmaDvp` may register verification keys.
2. `EnygmaDvp.initializeDvp(verifier)`, **once**.
3. `registerNewVerificationKey` for each key, then `registerPrivateMintVerifier`.
4. `registerVault` for each vault, then `registerAssetGroup`, the group pairs
   and `addVaultToGroup`.
5. `EnygmaErc20CoinVault.addEnygma`, only when the config names an
   `enygma-contract` (see below), then `registerRelayer` if one is
   configured.

Never call `registerEnygmaAuction`: the auction in this module is legacy, and
the maintained one is [`enygma_dvp_auctions`](../enygma_dvp_auctions), which
uses its own vaults.

The order matters because a vault takes its addresses once and keeps them.
`registerVault` passes the verifier and auction addresses `EnygmaDvp` holds at
that moment to the vault's `initializeVault`, which runs only once.
`registerAssetGroup` reads the verifier from `EnygmaDvp` the same way. So:

- **`registerVault` before `initializeDvp` reverts.** The vault would keep
  verifier address 0, so deposits would go in and nothing could come out:
  `initializeVault` refuses it (`ZeroVerifierAddress`).
- **A second `initializeDvp` does not reach registered vaults.** It changes
  only the address `EnygmaDvp` holds. Vaults and asset groups registered
  earlier keep verifying against the old verifier. Keys registered from then
  on go to the new one, so those vaults never see them. Vaults registered
  later use the new one. The call emits `OwnerCall` but checks no state. To
  undo a mistaken call, call `initializeDvp` again with the first verifier's
  address.
- **A vault trusts the auction address that was stored when it was
  registered.** It grants that address `DEFAULT_AUCTION_ROLE` for good. While
  none is stored (address 0, as nothing calls `registerEnygmaAuction`), it
  grants the role to no account.

### `addEnygma`'s powers

`EnygmaErc20CoinVault.addEnygma(addr)` is owner-only and succeeds once per
vault; a second call reverts with `EnygmaAlreadyAdded`. The call:

- grants `addr` the vault's `DEFAULT_ENYGMA_ROLE`. No account can revoke it,
  because the vault has no role admin (only a holder can renounce its own
  role).
- sets the vault's asset address to `addr`. The asset address is an input to
  the note's unique id.

The holder of the role can call `depositThroughEnygma`, which inserts a
bridge note for any amount and key without moving any tokens, and
`withdrawThroughEnygma`, which spends one. So the role belongs to the Enygma
(institutional payments) contract of the same deployment, and a vault whose
first `addEnygma` named another address has to be replaced.

`scripts/cmd/init` takes that address from the config's top-level
`enygma-contract` (a 0x address; a mixed-case one must pass its EIP-55
checksum). It has no default: with none named, init makes no `addEnygma`
call and the vault stays unbridged, so the owner can make the one call later.
Before it sends anything, init refuses an `enygma-contract` with no code on
the chain.

### Who holds the owner role

Every owner call needs `DEFAULT_OWNER_ROLE` on `EnygmaDvp`.
`DEFAULT_ADMIN_ROLE` administers that role (OpenZeppelin's default), and the
constructor grants both to the deployer. So the role can move: an admin
grants it to another account and revokes it, and each holder can renounce
its own. The admin role is a power of its own, since its holder can grant the
owner role to anyone, so both belong with the same account.

The owner role is trusted with:

- **Settings:** the two fixed fees, the USDr token id and the USDr fee vault
  (see [Fee parameters](#fee-parameters)).
- **Relayers:** `registerRelayer` and `deregisterRelayer`. A registered relayer
  may lock a DvP leg's note (`lockReceiptNullifiers`) and settle swaps.
- **Keys and the verifier:** `registerNewVerificationKey` appends a key to the
  Verifier while `EnygmaDvp` holds the Verifier's owner role and the Verifier
  is not frozen, and `initializeDvp` re-points `EnygmaDvp` at another verifier
  for the vaults and groups registered after it (see above). The Verifier's
  own owner role is a second way in: its holder appends keys directly. On
  the main deployment, `scripts/cmd/init` neither freezes the Verifier nor
  hands its roles over, so the deployer can still append keys, after slot
  24, the last one init registers there (no contract reads those slots
  today).
- **The auction:** `registerEnygmaAuction` stores an auction address, and
  every vault registered after it grants that address `DEFAULT_AUCTION_ROLE`
  for good. The role lets it call the vault's `registerCoins`, `lockCoin`,
  `unlockCoin` and `nullifyCoin` (see [Deprecated: enygma_dvp's
  `EnygmaAuction`](README.md#deprecated-enygma_dvps-enygmaauction)).
- **Vaults and groups:** `registerVault`, `registerAssetGroup`, the group and
  vault pairs, `addVaultToGroup` and `addTokenToGroup`.
- **Minting:** `registerPrivateMintVerifier`, `setVaultMintable` and
  `privateMint`, which adds a note no deposit backs to a vault flagged
  mintable. Flagging a vault closes it to deposits for good (see [What
  `privateMint` enforces](#what-privatemint-enforces)).
- **Auditors:** `registerAuditor` and `unregisterAuditor`.

Payments, deposits and withdrawals need no role.

Every owner call leaves a log: its own event (`VaultMintableSet`,
`PrivateMint`, `AuditorRegistered`, `AuditorUnregistered`,
`TokenAddedToGroup`, `VaultAddedToGroup`) or `OwnerCall(caller, selector,
data)`, whose `data` is the call's whole calldata, so the ABI decodes it as
the call. Role changes emit OpenZeppelin's `RoleGranted` and `RoleRevoked`.

The contract has no delay of its own: each owner call takes effect in its own
transaction. For a delay, the roles go to an OpenZeppelin
`TimelockController`. Every owner call is then an operation the timelock
schedules in public and runs only after its delay
(`test/hardhat/OwnerGovernance.test.js` runs one). A Safe gives several
signers without a delay, and can be the timelock's proposer.

A coin vault's roles have no admin. A vault grants `DEFAULT_DVP_ROLE` to the
`EnygmaDvp` it is deployed for and takes its addresses in `initializeVault`,
once, so nobody can move it to another `EnygmaDvp`: the binding is permanent
on purpose, as an administered role would let its admin add a contract that
inserts notes. Moving to a new `EnygmaDvp` means users withdraw from the old
vaults and deposit into new ones. The vault's own `DEFAULT_OWNER_ROLE`, which
its deployer holds, gates only `EnygmaErc20CoinVault.addEnygma`.

### Init for the Payment deployment

`scripts/cmd/init_payment` and `enygma_retail_payments/scripts/cmd/init`
initialize the Payment deployment. The retail init registers the keys on the
Verifier directly, as its deployer, and grants `EnygmaDvp` no Verifier role.
Both read the config's `owner` object:

```json
"owner": {
  "relayer-fixed-fee": "0",
  "usdr-fixed-fee": "0",
  "governance": ""
}
```

- **The fixed fees** are required, in the token's base units: init refuses a
  config that leaves one out, so a fee of 0 is written as `"0"`. Init refuses
  one at or above 10^36 before it sends anything.
- **`governance`** is optional. Left empty, the deployer keeps every role, as
  the local stacks do. Set to a contract (a Safe or a `TimelockController`),
  init ends by granting it `DEFAULT_OWNER_ROLE` and `DEFAULT_ADMIN_ROLE` on
  `EnygmaDvp` and then on the Verifier, checks that it holds them, renounces
  the deployer's (the admin role last), and checks that the deployer holds
  neither. Roles handed to a mistyped address would be lost for good, so
  init refuses, before it sends anything, an address with no code and a
  mixed-case one that fails its EIP-55 checksum.

Both also read the config's top-level `"private-mint"` switch, which is off
when absent and `false` in the committed configs. Both vaults take deposits,
and a private mint adds a note no deposit backs, so with the switch off the
deploy script deploys no `PrivateMintVerifier` and init registers none. With
it on, the deploy script deploys one, and init registers it after the freeze
and before the vaults; init refuses, before it sends anything, receipts that
hold no `PrivateMintVerifier` (see [The owner's mint
power](#the-owners-mint-power)).

**The Verifier is frozen before the vaults are registered.** The vaults take
the Verifier for good at registration, so init first checks every slot's key
against the exported keys, twice: as stored (read from the Verifier's
storage) and as the Verifier reports it (`verificationKeyCount` and
`verificationKeyHash`). Then it calls `Verifier.freeze`, owner-only and once,
after which `addVerificationKey`, `initializeVerifier` and `freeze` revert
`VerifierFrozen`. The Verifier logs each key (`VerificationKeyAdded(slot,
keyHash)`) and the freeze (`KeysFrozen(keyCount)`). So the Payment
deployment's vaults verify against slots 0 to 4 for good. Slot 23, where
`Erc20CoinVault` looks for the DvpInitiator key, stays empty: every DvP leg
against these vaults reverts "Verifier: VK not registered". No DvP entry
point takes such a leg, whatever groups, pairs and relayers the owner
registers, as each checks a leg with its own vault: `submitPartialSettlement`,
`lockReceiptNullifiers`, and `swap` and `exchange` with their `*OnGroupPair`
forms (`test/hardhat/VerifierFreeze.test.js` tries the first four).
`EnygmaDvp` keeps the Verifier's owner role, which a frozen Verifier leaves
nothing to do: `registerNewVerificationKey` reverts. The main deployment's
`scripts/cmd/init` does not freeze its Verifier.

**Init reads back what a vault and the roles are bound to.** A vault takes
the verifier and the auction address `EnygmaDvp` holds when it is
registered, and keeps them. So after the vault step, whether init registered
a vault or found it registered, it reads the vault's
`getVerifierContractAddress` and `getAssetContractAddress` and refuses a
vault on another verifier or asset. `AccessControl` cannot list a role's
holders, so init replays each contract's `RoleGranted` and `RoleRevoked`
logs from the block the receipts say it was deployed in. It refuses a vault
whose `DEFAULT_AUCTION_ROLE` is held by anyone but `address(0)` (an auction
registered before the vault) or whose `DEFAULT_DVP_ROLE` is held by anyone
but `EnygmaDvp`: a vault's roles have no admin, so no one could revoke
either. Before the handover it refuses any holder of a role on `EnygmaDvp`
or the Verifier other than the deployer and governance (and `EnygmaDvp`,
for the Verifier's owner role in `init_payment`), a registered relayer
(the `registerRelayer` calls in `OwnerCall` logs, checked against
`authorizedRelayers`) and vault 0 or 1 flagged mintable: init sets up none of
these, and each would outlive the handover. Governance registers relayers
after it. After the handover init reads the role holders again and refuses
any but governance (and `EnygmaDvp`). The logs must show every grant
`hasRole` confirms for an account init expects, so init refuses a node that
keeps no logs from the deployment blocks rather than find no holder there.

**Init can be run again.** Each step reads the chain first and sends nothing
when its change is already made, so a run that stopped part-way (a failed
send, or a send the node took although init saw an error) is finished by a
later run, once the node has mined or dropped what the stopped run sent.
Until then init refuses to start: it reads the chain to decide what to send,
so it would send a step still waiting to be mined a second time, and a key
sent twice takes two slots. For the keys, which only ever get appended, init
reads the key count, checks that each registered slot holds the key it would
register there, and registers only the rest. It refuses a Verifier holding
any other key, more keys than it registers, or fewer keys and frozen: the fix
is a new Verifier, before the vaults are registered. It also refuses a
Verifier on another Groth16 backend, or frozen with none, an `EnygmaDvp`
already pointed at another verifier, and another vault under a vault id it
registers. Each of these refusals comes before init registers a vault. A run
after the deployer renounced its `EnygmaDvp` owner role reads the vaults back
and only finishes the handover, which comes after every other step. With
`"private-mint"` on, any other run sends `registerPrivateMintVerifier` again,
as `EnygmaDvp` has no getter for it: it sets the same address.

### Fee parameters

Each fee amount the contract checks is an owner-set value that starts at 0.
`scripts/cmd/init_payment` and `enygma_retail_payments/scripts/cmd/init` set
both fixed fees from the config's `owner` object, which must give them (see
[Init for the Payment deployment](#init-for-the-payment-deployment)). The
local configs give 0, and the retail shield demo sets `usdrFixedFeeAmount` for
its own run. A fixed fee must be below 10^36, the circuits' bound on a note
value (`Erc20CoinVault.MAX_FEE_AMOUNT`): no proof can carry a larger fee, so
both setters revert `FeeOutOfRange` at or above it. The owner
(`DEFAULT_OWNER_ROLE`) changes each value with its setter, which emits
`OwnerCall`:

| Parameter | Default | Setter | Checked by |
|---|---|---|---|
| `relayerFixedFeeAmount` | 0 | `setRelayerFixedFee(amount)` | `paymentWithRelayerFee`, `channelPaymentWithRelayerFee` |
| `usdrFixedFeeAmount` | 0 | `setUsdrFixedFee(amount)` | `paymentWithUsdrFee`, `channelPaymentWithUsdrFee` (USDr leg) |
| `usdrTokenId` | 0 | `setUsdrTokenId(tokenId)` | the same two calls; both init scripts set it to 0, its default. The USDr vault takes deposits of its `TOKEN_ID` (0) only, so with any other value no deposited USDr note can pay a USDr leg |
| `usdrFeeVaultId` | unset | `setUsdrFeeVaultId(vaultId)` | the same two calls, which revert `InvalidUsdrVault` until it is set; both init scripts set it to 1 |

`paymentWithFee` and `channelPaymentWithFee` check against no stored value:
see R-049 below. Each `EnygmaDvp` payment entry point takes one receipt
shape, and reverts `InvalidStatementSize` on any other: `payment()`,
`channelPayment()` and the main leg of the `*WithUsdrFee` calls take a
Payment or Payment2in receipt, `paymentWithFee` and `channelPaymentWithFee`
a PaymentFee receipt, and the `*WithRelayerFee` calls a PaymentRelayerFee
receipt. So `EnygmaDvp` settles a PaymentRelayerFee receipt only where it
checks `relayerFixedFeeAmount`. The amount binds those relayer routes, not
the protocol: `Erc20CoinVault.transfer`, `transferV2` and
`partialWithdrawWithRelayerFee` settle a PaymentRelayerFee receipt with the
fee its prover chose, and a sender can pay a relayer any amount as output 0
of a plain payment, or pay none.

The off-chain relayers have their own floor, `RELAYER_MIN_FEE` (base units,
default 0). At 0 the relayer accepts any fee the contract accepts, so a relayer
that should be paid must set it, and both relayers (`relayer/` here and
`enygma_retail_payments/relayer/`) log a warning at startup when it is 0.

**The fixed fees bind the relayer routes, not the protocol.**
`relayerFixedFeeAmount` binds only the `*WithRelayerFee` calls and
`usdrFixedFeeAmount` only the `*WithUsdrFee` calls: no other payment call
reads them.

**A change applies at once.** The contract compares each fee receipt's public
fee with the value it holds when the transaction runs. So after a change, a
receipt proved for the old fee reverts (`InvalidRelayerFee`,
`InvalidUsdrFee`), and its sender proves it again; no funds move.
`setUsdrTokenId` and `setUsdrFeeVaultId` do the same to pending USDr legs. A
wallet should therefore read the fee (`relayerFixedFeeAmount`,
`usdrFixedFeeAmount`) for each payment it proves, rather than once. Both
relayers simulate each call before they send it, so they refuse such a
receipt without paying for it.

### Fee paths that bind less than they look

- **The USDr fee leg names its payment; the payment does not name its fee**
  (reconciled audit R-048). `paymentWithUsdrFee` and
  `channelPaymentWithUsdrFee` settle two receipts, the main payment and the
  USDr fee leg, each nullifying against its own vault. The fee leg's
  `StCiphertextHash` must be `CiphertextHash.ofUsdrFeeLeg`: keccak256 of a
  domain word, the hash of the main payment's statement (its public signals)
  and the fee note's ciphertexts, mod p. So the fee leg settles only in the
  same call as the payment it was proved for: `payment()`,
  `paymentWithFee()` and the channel calls refuse its shape, the vault's
  `transfer` and `transferV2` its ciphertext hash, and next to another
  payment the hash differs. The main receipt names no fee leg: anyone
  holding it can settle the payment alone, through `payment()` or
  `channelPayment()`, and the relayer's transaction then reverts unpaid.
  The payer keeps the USDr note, since its fee leg can no longer settle.
- **The PaymentFee fee is chosen by the prover and burned into the vault**
  (R-049). `paymentWithFee` and `channelPaymentWithFee` take only a
  PaymentFee receipt and compare its fee with their own `protocolFee`
  argument: the caller's expectation, which the caller also chooses, not a
  protocol policy, so the check enforces nothing. The PaymentFee circuit
  absorbs the fee into conservation
  (`Σ valuesIn = valOut[0] + valOut[1] + StFee`) rather than creating a note,
  so those tokens stay in the vault with no note to spend and no sweep to
  collect them.

### Front-running that blocks a call

Two calls can be blocked by anyone who copies a pending transaction
from the mempool, or sees it coming. Neither loses funds; the sender retries
with fresh input.

- **Channel ids.** `ChannelRegistry.openChannel` stores the first record
  written under a `channelId` and rejects later ones
  (`ChannelAlreadyExists`). A copier can therefore open the sender's
  `channelId` first with a false ciphertext, and the sender's call reverts.
  The recipient would find the copier's address in the record's `sender`
  field and a ciphertext whose decapsulated secret does not hash to the
  channel id. To recover, the sender encapsulates again, which gives a new shared secret
  and so a new channel id (`SHA256(0x01 || sharedSecret)`), and opens that
  channel instead.
- **Flagging a new vault mintable.** `setVaultMintable(vaultId, true)` is
  refused (`VaultHoldsNotes`) once the vault holds a note while still open to
  deposits. `deposit` is public, so anyone who sees `registerVault` for a new
  vault can deposit into it before the owner's `setVaultMintable` lands. The
  owner's call then reverts, and the vault stays a deposit vault for good. The
  depositor's note is a normal deposit and loses nothing. To recover, the
  owner registers a new vault and flags it; sending `registerVault` and
  `setVaultMintable` close together narrows the window but does not close it.

`EnygmaDvp.checkAndRegisterChallenge` is public too, and rejects a challenge
it has seen before (`RottenChallenge`), so a copier could register an
ownership proof's challenge first. Its one caller left,
`Erc721CoinVault.verifyOwnership`, takes no proof that can be made (see
[Erc721 vault: legacy paths](#erc721-vault-legacy-paths));
`Erc20CoinVault.verifyOwnership` is retired.

---

## Security Goals

- **Atomicity**: either both sides settle or Alice recovers her original asset
- **Privacy**: commitments hide owners, amounts, NFT token identifiers, and linkage (an ERC-20 vault takes deposits and withdrawals of its one token id, `TOKEN_ID`, only); deposits, exits and spends across vaults reveal what [What the chain sees](#what-the-chain-sees-deposits-spends-and-exits) lists
- **Fairness**: Bob cannot receive Alice's asset unless he spends his own input
- **Replay resistance**: nullifiers prevent double-spending
- **Timeout safety**: locked funds can be recovered after the deadline
- **Bounded griefing**: Bob can delay settlement only until the deadline

---

## Zero-Knowledge Proof Remarks

### Alice Proof: $\pi_{A}$

Alice's proof must enforce:

- $pk_A^{\text{spend}} = \mathrm{H}(sk_A^{\text{spend}})$
- $C^{\text{in}}A = \mathrm{H}(pk_A^{\text{spend}},\ salt_A^{\text{in}},\ amount_1,\ token{id_1})$
- $C^{\text{in}}_A$ is at $leafIndex_A$ in the Merkle tree with root $MerkleRoot_A$
- $nf_A = \mathrm{H}(sk_A^{\text{spend}},\ globalIdx_A,\ vault_A)$
- $C^{\text{out}}B = \mathrm{H}(pk_B^{\text{spend}},\ salt_B^{\text{out}},\ amount_1,\ token{id_1})$
- $C^{\text{out}}A = \mathrm{H}(pk_A^{\text{spend}},\ salt_A^{\text{out}},\ amount_2,\ token{id_2})$
- $C^{\text{rev}}A = \mathrm{H}(pk_A^{\text{spend}},\ salt_A^{\text{rev}},\ amount_1,\ token{id_1})$
- $\mathrm{StMessage} = C^{\text{out}}_A$
- $0 \le amount_1,\ amount_2 < 2^{128}$

---

### Bob Proof: $\pi_{B}$

#### Alice's Proof $\pi_A$ — DvPInitiator Circuit

Public inputs: $(\mathrm{StMessage},\ treeNum_A,\ MerkleRoot_A,\ nf_A,\ C^{\text{out}}_B,\ C^{\text{out}}_A,\ C^{\text{rev}}_A,\ vault_B,\ deadline,\ group_A,\ vault_A)$

The circuit enforces:

- $pk_A^{\text{spend}} = \mathrm{H}(sk_A^{\text{spend}})$
- $C^{\text{in}}A = \mathrm{H}(pk_A^{\text{spend}},\ salt_A^{\text{in}},\ amount_1,\ token{id_1})$
- $C^{\text{in}}_A$ is at $leafIndex_A$ in the Merkle tree with root $MerkleRoot_A$
- $nf_A = \mathrm{H}(sk_A^{\text{spend}},\ globalIdx_A,\ vault_A)$
- $C^{\text{out}}B = \mathrm{H}(pk_B^{\text{spend}},\ salt_B^{\text{out}},\ amount_1,\ token{id_1})$
- $C^{\text{out}}A = \mathrm{H}(pk_A^{\text{spend}},\ salt_A^{\text{out}},\ amount_2,\ token{id_2})$
- $C^{\text{rev}}A = \mathrm{H}(pk_A^{\text{spend}},\ salt_A^{\text{rev}},\ amount_1,\ token{id_1})$
- $\mathrm{StMessage} = C^{\text{out}}_A$
- $0 \le amount_1,\ amount_2 < 2^{128}$
- $vault_B \ne 0$ and $vault_A \ne 0$
- $0 \le deadline,\ group_A < 2^{64}$

$vault_B$ is the address of the vault Alice expects to be paid from (where $C^{\text{out}}_A$ is inserted). The commitments do not name a vault, so at settlement `EnygmaDvp` checks that Bob's leg really comes from $vault_B$ (and Bob's $vault_A$ symmetrically); otherwise it reverts with `CounterVaultMismatch`. Without this, a counterparty could pay from another vault in the same asset group.

$vault_A$ is the address of the vault Alice's input note is spent in. The vault that checks her leg (`checkDvpReceiptConditions`) requires it to be its own address and otherwise reverts with `DvpLegVaultMismatch`. The contract checks the leg's Merkle root against that vault's history, and two vaults of one group whose trees took the same leaves have the same roots; without $vault_A$ anyone could submit Alice's leg against such a look-alike vault, open the swap there and burn her proof. $deadline$ and $group_A$ must equal the call's (`SwapDeadlineMismatch`, `SwapGroupMismatch`).

Note: $globalIdx_A = treeNum_A \cdot 2^{d} + leafIndex_A$, so the circuit constrains the public $treeNum_A$ through the nullifier; the contract also uses it to route the nullifier check.

#### Bob's Proof $\pi_B$ — DvPDestination Circuit

Public inputs: $(\mathrm{StMessage},\ treeNum_B,\ MerkleRoot_B,\ nf_B,\ C^{\text{out}}_A,\ vault_A,\ deadline_B,\ group_B,\ vault_B)$

The circuit enforces:

- $pk_B^{\text{spend}} = \mathrm{H}(sk_B^{\text{spend}})$
- $C^{\text{in}}B = \mathrm{H}(pk_B^{\text{spend}},\ salt_B^{\text{in}},\ amount_2,\ token{id_2})$
- $C^{\text{in}}_B$ is at $leafIndex_B$ in the Merkle tree with root $MerkleRoot_B$
- $nf_B = \mathrm{H}(sk_B^{\text{spend}},\ globalIdx_B,\ vault_B)$
- $C^{\text{out}}A = \mathrm{H}(pk_A^{\text{spend}},\ salt_A^{\text{out}},\ amount_2,\ token{id_2})$
- $C^{\text{out}}B = \mathrm{H}(pk_B^{\text{spend}},\ salt_B^{\text{out}},\ amount_1,\ token{id_1})$
- $\mathrm{StMessage} = C^{\text{out}}_B$
- $0 \le amount_2,\ amount_1 < 2^{128}$
- $vault_A \ne 0$ (the vault Bob expects to be paid from, where $C^{\text{out}}_B$ is inserted)
- $vault_B \ne 0$ (the vault Bob's input note is spent in, checked like Alice's $vault_A$)
- $0 \le deadline_B,\ group_B < 2^{64}$

$deadline_B$ is the last time Bob's leg settles: `EnygmaDvp` refuses it afterwards (`SwapDeadlineExpired`) on the direct path and through a relayer alike, so a leg Bob handed over for one swap cannot complete another, later one with the same commitments. Bob normally proves Alice's $deadline$. $deadline_B$ and $group_B$ must equal the call's, as Alice's do.

Note: $globalIdx_B = treeNum_B \cdot 2^{d} + leafIndex_B$, as for Alice.

---

## Notes

- View keys are **ML-KEM keys**, not Diffie-Hellman keys.
- The DvP smart contract never learns the private salts.
- Bob verifies Alice's encrypted payload by AEAD authentication and commitment recomputation.
- Alice's input nullifier is first marked as locked, then later marked as spent.
- Bob's input nullifier is marked as spent only in the successful settlement path.
- The revert path consumes Alice's locked input and inserts $$\mathrm{REVERT_COMMIT}_{A}$$.
- Encryption correctness is not directly proven inside the zero-knowledge proof.
- Recipient-side validation is performed by decapsulation, decryption, and commitment recomputation.
  $$
