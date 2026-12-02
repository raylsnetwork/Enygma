# Gnark Server — Proof Endpoints

Base URL: `http://localhost:8081`

All proof endpoints accept a JSON body, compile the circuit on the fly, generate a Groth16 proof over BN254, verify it locally, and return the proof and public signal in Solidity/Remix-compatible format.

All numeric values are **decimal strings** (big integers).

Every request, to `/proof/*` and `/util/*` alike, must carry `Content-Type: application/json` (a `charset` parameter may follow); any other content type gets `415`. A witness that does not satisfy the circuit gets `500` with `{"error": "prove: constraint #N is not satisfied"}`: the number of the failing constraint, never the values in it.

---

## POST /proof/privateMint

Generates a proof that a privately minted commitment is correctly formed from the owner's public key, token ID, amount, and salt — without revealing the private inputs. The proof binds the EnygmaDvp deployment (`contractAddress`), not a vault.

### Request

```json
{
  "commitment":      "string (required) — Poseidon4(pkSpend, salt, amount, tokenId)",
  "contractAddress": "string (required) — address of the EnygmaDvp contract (as uint256)",
  "tokenId":         "string (required) — ERC-20 token identifier",
  "salt":            "string (required) — random, non-zero salt (private)",
  "amount":          "string (required) — token amount being minted, below 10^36 (private)",
  "publicKey":       "string (required) — owner's spend public key",
  "cipherText":      "string (required) — the note tag, Poseidon(publicKey, salt, contractAddress)"
}
```

| Field | Visibility | Description |
|---|---|---|
| `commitment` | public | Output leaf inserted into the vault Merkle tree |
| `contractAddress` | public | EnygmaDvp contract address as a field element |
| `tokenId` | public | Token ID |
| `cipherText` | public | Note tag `Poseidon(publicKey, salt, contractAddress)`. It is not an encryption: the recipient gets the salt and the amount from the issuer, offchain |
| `salt` | private | Random blinding factor. Never 0 (the client refuses it; this endpoint does not): with salt 0, anyone can compute the tag for every registered spend key and find the recipient |
| `amount` | private | Minted amount |
| `publicKey` | private | Owner's spend public key |

### Response

```json
{
  "proof": [
    "Ar.X", "Ar.Y",
    "Bs.X.A1", "Bs.X.A0",
    "Bs.Y.A1", "Bs.Y.A0",
    "Krs.X", "Krs.Y"
  ],
  "publicSignal": [
    "commitment",
    "contractAddress",
    "tokenId",
    "cipherText"
  ]
}
```

| Field | Type | Description |
|---|---|---|
| `proof` | `[8]string` | Groth16 proof in Remix/Solidity order: `[Ar.X, Ar.Y, Bs.X.A1, Bs.X.A0, Bs.Y.A1, Bs.Y.A0, Krs.X, Krs.Y]` |
| `publicSignal` | `[4]string` | Public inputs in circuit order |

---

## POST /proof/payment

Generates a proof for a 2-input / 2-output private ERC-20 transfer. Input 0 is Alice's real note; input 1 is a dummy note (value = 0, Merkle check skipped by the circuit). Output 0 is the payment to Bob; output 1 is change back to Alice.

### Request

```json
{
  "stMessage":        "string (required) — public message / transaction hash",
  "stTreeNumbers":    ["string", "string"],
  "stMerkleRoots":    ["string", "string"],
  "stNullifiers":     ["string", "string"],
  "stCommitmentsOut": ["string", "string"],

  "wtPrivateKeysIn":      ["string", "string"],
  "wtValuesIn":           ["string", "string"],
  "wtSaltsIn":            ["string", "string"],
  "wtPathElements":       [["string x16"], ["string x16"]],
  "wtPathIndices":        ["string", "string"],
  "wtTokenId":            "string",
  "wtSpendPublicKeysOut": ["string", "string"],
  "wtValuesOut":          ["string", "string"],
  "wtSaltsOut":           ["string", "string"]
}
```

**Public inputs (`st` prefix):**

| Field | Size | Description |
|---|---|---|
| `stMessage` | 1 | Arbitrary public message (e.g. tx intent hash) |
| `stTreeNumbers` | [2] | Merkle tree number for each input note |
| `stMerkleRoots` | [2] | Merkle root for each input note |
| `stNullifiers` | [2] | Nullifier for each input note |
| `stCommitmentsOut` | [2] | Output commitments (leaves to insert) |

**Private witnesses (`wt` prefix):**

| Field | Size | Description |
|---|---|---|
| `wtPrivateKeysIn` | [2] | Spend private keys for input notes |
| `wtValuesIn` | [2] | Values of input notes |
| `wtSaltsIn` | [2] | Salts of input notes |
| `wtPathElements` | [2][16] | Merkle sibling paths for each input |
| `wtPathIndices` | [2] | Packed path direction bits for each input |
| `wtTokenId` | 1 | Token ID (same for all inputs/outputs) |
| `wtSpendPublicKeysOut` | [2] | Recipient spend public keys |
| `wtValuesOut` | [2] | Output note values |
| `wtSaltsOut` | [2] | Output note salts |

### Response

```json
{
  "proof": ["Ar.X", "Ar.Y", "Bs.X.A1", "Bs.X.A0", "Bs.Y.A1", "Bs.Y.A0", "Krs.X", "Krs.Y"],
  "publicSignal": [
    "stMessage",
    "stTreeNumbers[0]", "stTreeNumbers[1]",
    "stMerkleRoots[0]", "stMerkleRoots[1]",
    "stNullifiers[0]", "stNullifiers[1]",
    "stCommitmentsOut[0]",
    "stCommitmentsOut[1]"
  ]
}
```

| Field | Type | Description |
|---|---|---|
| `proof` | `[8]string` | Groth16 proof in Remix/Solidity order |
| `publicSignal` | `[9]string` | Public inputs, grouped by field: `[msg, treeNum0, treeNum1, root0, root1, nf0, nf1, cmt0, cmt1]` |

> **Note:** `publicSignal` is in the circuit's public-input order, which is also the statement layout the on-chain contracts expect (`[msg, treeNums..., roots..., nullifiers..., commitments..., ...]`), so it can be submitted as is. Every Payment-family endpoint (`/proof/payment`, `/proof/payment2in`, `/proof/paymentFee`, `/proof/paymentRelayerFeePublic`, `/proof/usdrFee`) returns this layout. The Go client's `PaymentResult` keeps `publicSignal` as returned, and its `ContractStatement()` returns it unchanged. The offsets of each field are generated from the retail circuits: `enygma_retail_payments/layout` (Go) and `PaymentStatementLayout.sol` (Solidity).

> **Note:** these endpoints prove enygma_retail_payments' Payment-family circuits, which require input 0 to be a real note (a non-zero `stNullifiers[0]`) and the change salt `wtSaltsOut[1]` to be `Poseidon(wtPrivateKeysIn[0], stNullifiers[0])`, so the owner can rebuild the change note from their key and the spent nullifier. A witness that breaks either rule is not proved: the endpoint returns an error.

---

## POST /proof/dvpInitiator

Generates a proof for the initiator side of a Delivery-vs-Payment (DvP) swap. Alice locks her ERC-20 note and creates three output commitments: one for Bob (payment), one for the counterparty's payment to Alice, and one refund commitment for Alice at timeout.

### Request

```json
{
  "stMessage":       "string (required)",
  "stTreeNumber":    "string (required)",
  "stMerkleRoot":    "string (required)",
  "stNullifier":     "string (required)",
  "stCommitB":       "string (required) — output commitment for Bob",
  "stCommitA":       "string (required) — change commitment for Alice",
  "stRevertCommitA": "string (required) — revert commitment for Alice",
  "stCounterVault":  "string (required) — address (decimal) of the vault Alice must be paid from",
  "stDeadline":      "string (required) — Unix timestamp in seconds",
  "stGroupId":       "string (required) — group ID of Alice's input vault",
  "stVault":         "string (required) — address (decimal) of the vault Alice's input note is spent in",

  "wtSpendKeyIn":   "string (required)",
  "wtValueIn":      "string (required)",
  "wtSaltIn":       "string (required)",
  "wtTokenIdIn":    "string (required)",
  "wtPathElements": ["string x16"],
  "wtPathIndex":    "string (required)",

  "wtSpendPkBob": "string (required) — Bob's spend public key",
  "wtSaltB":      "string (required)",
  "wtValueBob":   "string (required)",
  "wtTokenIdBob": "string (required)",
  "wtSaltA":      "string (required)",
  "wtRevertSalt": "string (required)"
}
```

**Public inputs (`st` prefix):**

| Field | Description |
|---|---|
| `stMessage` | Public message / swap ID |
| `stTreeNumber` | Alice's input note tree number |
| `stMerkleRoot` | Alice's input note Merkle root |
| `stNullifier` | Alice's input note nullifier |
| `stCommitB` | Output commitment for Bob's payment |
| `stCommitA` | Output change commitment for Alice |
| `stRevertCommitA` | Revert commitment returned to Alice on cancellation |
| `stCounterVault` | Address of the vault Alice expects to be paid from (the counterparty's vault). Must be non-zero; `EnygmaDvp` rejects a settlement from any other vault with `CounterVaultMismatch` |
| `stDeadline` | Proof-bound deadline in Unix seconds. When opening a swap, it must be 15 minutes to 30 days after the transaction's block timestamp. |
| `stGroupId` | Proof-bound asset group of Alice's input vault. Group zero is the default fungible group. |
| `stVault` | Address of the vault Alice's input note is spent in. Must be non-zero; that vault refuses a leg naming another one with `DvpLegVaultMismatch` |

**Private witnesses (`wt` prefix):**

| Field | Description |
|---|---|
| `wtSpendKeyIn` | Alice's spend private key |
| `wtValueIn` | Alice's input note value |
| `wtSaltIn` | Alice's input note salt |
| `wtTokenIdIn` | Input token ID |
| `wtPathElements` | Merkle sibling path (16 elements) |
| `wtPathIndex` | Packed path direction bits |
| `wtSpendPkBob` | Bob's spend public key |
| `wtSaltB` | Salt for Bob's output note |
| `wtValueBob` | Value for Bob's output note |
| `wtTokenIdBob` | Bob's token ID |
| `wtSaltA` | Salt for Alice's change note |
| `wtRevertSalt` | Salt for Alice's revert note |

### Response

```json
{
  "proof": ["Ar.X", "Ar.Y", "Bs.X.A1", "Bs.X.A0", "Bs.Y.A1", "Bs.Y.A0", "Krs.X", "Krs.Y"],
  "publicSignal": [
    "stMessage",
    "stTreeNumber", "stMerkleRoot", "stNullifier",
    "stCommitB", "stCommitA", "stRevertCommitA",
    "stCounterVault", "stDeadline", "stGroupId", "stVault"
  ]
}
```

| Field | Type | Description |
|---|---|---|
| `proof` | `[8]string` | Groth16 proof in Remix/Solidity order |
| `publicSignal` | `[11]string` | `[msg, treeNum, root, nullifier, commitB, commitA, revertCommitA, counterVault, deadline, groupId, vault]` |

---

## POST /proof/dvpDestination

Generates a proof for the destination side of a DvP swap. Bob proves ownership of the asset being exchanged and creates one output commitment for Alice.

### Request

```json
{
  "stMessage":    "string (required)",
  "stTreeNumber": "string (required)",
  "stMerkleRoot": "string (required)",
  "stNullifier":  "string (required)",
  "stCommitA":    "string (required) — output commitment for Alice",
  "stCounterVault": "string (required) — address (decimal) of the vault Bob must be paid from",
  "stDeadline":     "string (required) — Unix timestamp in seconds: the last time Bob's leg settles",
  "stGroupId":      "string (required) — group ID of Bob's input vault",
  "stVault":        "string (required) — address (decimal) of the vault Bob's input note is spent in",

  "wtSpendKeyIn":   "string (required)",
  "wtValueIn":      "string (required)",
  "wtSaltIn":       "string (required)",
  "wtTokenIdIn":    "string (required)",
  "wtPathElements": ["string x16"],
  "wtPathIndex":    "string (required)",

  "wtSpendPkAlice": "string (required) — Alice's spend public key",
  "wtSaltA":        "string (required)"
}
```

**Public inputs (`st` prefix):**

| Field | Description |
|---|---|
| `stMessage` | Public message / swap ID (must match initiator's) |
| `stTreeNumber` | Bob's input note tree number |
| `stMerkleRoot` | Bob's input note Merkle root |
| `stNullifier` | Bob's input note nullifier |
| `stCommitA` | Output commitment for Alice |
| `stCounterVault` | Address of the vault Bob expects to be paid from (Alice's vault). Must be non-zero; checked by `EnygmaDvp` at settlement |
| `stDeadline` | Proof-bound deadline in Unix seconds. `EnygmaDvp` settles the leg only up to it, on every path (`SwapDeadlineExpired` afterwards); Bob normally takes Alice's deadline. |
| `stGroupId` | Proof-bound asset group of Bob's input vault. |
| `stVault` | Address of the vault Bob's input note is spent in. Must be non-zero; that vault refuses a leg naming another one with `DvpLegVaultMismatch` |

**Private witnesses (`wt` prefix):**

| Field | Description |
|---|---|
| `wtSpendKeyIn` | Bob's spend private key |
| `wtValueIn` | Bob's input note value |
| `wtSaltIn` | Bob's input note salt |
| `wtTokenIdIn` | Input token ID |
| `wtPathElements` | Merkle sibling path (16 elements) |
| `wtPathIndex` | Packed path direction bits |
| `wtSpendPkAlice` | Alice's spend public key |
| `wtSaltA` | Salt for Alice's output note |

### Response

```json
{
  "proof": ["Ar.X", "Ar.Y", "Bs.X.A1", "Bs.X.A0", "Bs.Y.A1", "Bs.Y.A0", "Krs.X", "Krs.Y"],
  "publicSignal": [
    "stMessage",
    "stTreeNumber", "stMerkleRoot", "stNullifier",
    "stCommitA",
    "stCounterVault", "stDeadline", "stGroupId", "stVault"
  ]
}
```

| Field | Type | Description |
|---|---|---|
| `proof` | `[8]string` | Groth16 proof in Remix/Solidity order |
| `publicSignal` | `[9]string` | `[msg, treeNum, root, nullifier, commitA, counterVault, deadline, groupId, vault]` |

---

## Proof format

All proof endpoints return the Groth16 proof as 8 decimal strings in the order expected by Solidity verifiers:

```
[Ar.X, Ar.Y, Bs.X.A1, Bs.X.A0, Bs.Y.A1, Bs.Y.A0, Krs.X, Krs.Y]
```

Where `Bs` is a G2 point over Fp² — `A1` is the imaginary part and `A0` is the real part (EIP-197 convention).
