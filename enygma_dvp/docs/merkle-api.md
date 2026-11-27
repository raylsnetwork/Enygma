# Gnark Server — Utility Endpoints

Base URL: `http://localhost:8081`

---

## POST /util/merkleStatus

Returns the Merkle tree status for **all vaults**, plus a cross-check that verifies the vault addresses registered in the EnygmaDvP contract match those in `build/receipts.json`.

### Request body (all fields optional)

```json
{
  "rpcUrl": "http://127.0.0.1:8545",
  "receiptsPath": "../build/receipts.json"
}
```

| Field          | Type   | Default                  | Description                      |
| -------------- | ------ | ------------------------ | -------------------------------- |
| `rpcUrl`       | string | `http://127.0.0.1:8545`  | Ethereum JSON-RPC endpoint       |
| `receiptsPath` | string | `../build/receipts.json` | Path to deployment receipts file |

### Response

```json
{
  "enygmaDvpRegistryCheck": {
    "enygmaDvpAddress": "0x6b01819C...",
    "allMatch": true,
    "entries": [
      {
        "vaultId": 0,
        "name": "Erc20CoinVault",
        "addressInDvP": "0x20c856d1...",
        "addressInReceipts": "0x20c856d1...",
        "match": true
      }
    ],
    "error": "string (omitted if no error)"
  },
  "vaults": [
    {
      "name": "Erc20CoinVault",
      "address": "0x20C856d1...",
      "onChainRoot": "19309031...",
      "localRoot": "19309031...",
      "match": true,
      "leafCount": 9,
      "treeNumber": 0,
      "localTreeNumber": 0,
      "tree": {
        "depth": 16,
        "root": "19309031...",
        "levels": [
          ["6081264...", "7393454...", "..."],
          ["1874983...", "7467260...", "..."],
          "...",
          ["19309031..."]
        ],
        "zeros": ["21786163...", "18548196...", "..."]
      },
      "error": "string (omitted if no error)"
    }
  ]
}
```

### Response fields

#### `enygmaDvpRegistryCheck`

| Field                         | Type   | Description                                                        |
| ----------------------------- | ------ | ------------------------------------------------------------------ |
| `enygmaDvpAddress`            | string | Address of the EnygmaDvP contract from receipts                    |
| `allMatch`                    | bool   | `true` if all vault addresses match between EnygmaDvP and receipts |
| `entries[].vaultId`           | uint64 | Vault index in EnygmaDvP (0–3)                                     |
| `entries[].name`              | string | Vault contract name                                                |
| `entries[].addressInDvP`      | string | Address returned by `vaultById(id)` on EnygmaDvP                   |
| `entries[].addressInReceipts` | string | Address from `build/receipts.json`                                 |
| `entries[].match`             | bool   | Whether the two addresses agree                                    |
| `error`                       | string | Set if the check could not be completed                            |

#### `vaults[]`

| Field             | Type         | Description                                                                                        |
| ----------------- | ------------ | -------------------------------------------------------------------------------------------------- |
| `name`            | string       | Vault contract name                                                                                |
| `address`         | string       | Vault contract address                                                                             |
| `onChainRoot`     | string       | Current Merkle root from `currentRoot()` on the vault contract                                     |
| `localRoot`       | string       | Root of the current tree rebuilt locally from onchain `LeafInserted` events                        |
| `match`           | bool         | `true` if `localTreeNumber == treeNumber` and `localRoot == onChainRoot`                           |
| `leafCount`       | int          | Total number of `LeafInserted` events found onchain, across all trees                              |
| `treeNumber`      | uint64       | Current onchain tree number, from `treeNumber()`                                                   |
| `localTreeNumber` | uint64       | Number of the last tree the rebuild placed a leaf in                                               |
| `tree.depth`      | int          | Depth init registers the vault at: 16 (`layout.MerkleTreeDepth`), or 8 for `EnygmaErc20CoinVault` (`layout.EnygmaErc20CoinVaultTreeDepth`) |
| `tree.root`       | string       | Same as `localRoot`                                                                                |
| `tree.levels`     | `[][]string` | The current tree's levels in decimal, from the leaves at level 0 to the root at level `tree.depth` |
| `tree.zeros`      | `[]string`   | Zero values per level. `zeros[i]` is the implicit sibling when a node at level `i` has no pair     |
| `error`           | string       | Set if this vault could not be checked                                                             |

DvP's `Merkle.insertLeaves` starts a new tree before inserting a batch when
`nextLeafIndex + batchSize >= 2^depth`. At depth 8, a tree filled one leaf at a
time therefore holds 255 leaves. The separate auction `AuctionCoinVault`
uses `> 2^depth`, so its depth-8 tree can hold all 256 leaves.

---

## POST /util/merkleVault

Returns the Merkle tree status for a **single vault**, identified by name or vault ID.

### Request body

Provide either `vault` or `vaultId` — not both required.

```json
{
  "vault": "Erc20CoinVault",
  "vaultId": 0,
  "rpcUrl": "http://127.0.0.1:8545",
  "receiptsPath": "../build/receipts.json"
}
```

| Field          | Type   | Required     | Description                                                         |
| -------------- | ------ | ------------ | ------------------------------------------------------------------- |
| `vault`        | string | one of these | Vault name (see table below)                                        |
| `vaultId`      | uint64 | one of these | Vault ID 0–3 (see table below)                                      |
| `rpcUrl`       | string | no           | Ethereum JSON-RPC endpoint (default `http://127.0.0.1:8545`)        |
| `receiptsPath` | string | no           | Path to deployment receipts file (default `../build/receipts.json`) |

#### Valid vault identifiers

| `vaultId` | `vault`                | Asset type                   |
| --------- | ---------------------- | ---------------------------- |
| `0`       | `Erc20CoinVault`       | ERC-20                       |
| `1`       | `Erc721CoinVault`      | ERC-721                      |
| `2`       | `Erc1155CoinVault`     | ERC-1155                     |
| `3`       | `EnygmaErc20CoinVault` | Enygma ERC-20 (private mint) |

### Response

Same shape as a single entry in `vaults[]` from `/util/merkleStatus`:

```json
{
  "name": "Erc20CoinVault",
  "address": "0x20C856d1...",
  "onChainRoot": "19309031...",
  "localRoot": "19309031...",
  "match": true,
  "leafCount": 9,
  "treeNumber": 0,
  "localTreeNumber": 0,
  "tree": {
    "depth": 16,
    "root": "19309031...",
    "levels": [
      ["6081264...", "7393454...", "..."],
      ["1874983...", "..."],
      "...",
      ["19309031..."]
    ],
    "zeros": ["21786163...", "18548196...", "..."]
  },
  "error": "string (omitted if no error)"
}
```

---

## How `match` is computed

For each vault the service:

1. Calls `currentRoot()` and `treeNumber()` on the vault contract via `eth_call` to get the onchain root and tree number.
2. Fetches all `LeafInserted(uint256 indexed vaultId, uint256 indexed commitment, uint256 treeNumber, uint256 leafIndex)` events emitted by the vault contract via `eth_getLogs`.
3. Places each commitment at the tree and index its event names, in a local Poseidon Merkle tree (at the depth init registers the vault at, `tree.depth`; zero value = `keccak256("ZkDvp") % SNARK_SCALAR_FIELD`), starting the next tree when an event names it. A position out of sequence (a missed or repeated event) is an `error`.
4. Compares the local tree number and root against the onchain ones.

The vault decides whether to start a new tree once per insert, and one transaction can make several inserts, so a leaf's place comes from its `LeafInserted` event: the `Commitment` events carry no position, and replaying them leaf by leaf or by transaction misplaces leaves at a tree boundary.

`match: true` means the local reconstruction agrees with the contract state.

---

## Example — check a single vault with Postman

- Method: `POST`
- URL: `http://localhost:8081/util/merkleVault`
- Body → raw → JSON:

```json
{
  "vaultId": 0
}
```

---

## Example — curl

```bash
# All vaults
curl -s -X POST http://localhost:8081/util/merkleStatus \
  -H 'Content-Type: application/json' \
  -d '{}' | python3 -m json.tool

# Single vault by ID
curl -s -X POST http://localhost:8081/util/merkleVault \
  -H 'Content-Type: application/json' \
  -d '{"vaultId": 0}' | python3 -m json.tool

# Single vault by name
curl -s -X POST http://localhost:8081/util/merkleVault \
  -H 'Content-Type: application/json' \
  -d '{"vault": "Erc721CoinVault"}' | python3 -m json.tool
```
