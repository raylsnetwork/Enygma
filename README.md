# Enygma
At Rayls, we have created a new suite of privacy protocols, which we call Enygma. There are four variants: 

* [Enygma Institutional Payments](./enygma_payments) (Account-based)
* [Enygma Retail Payments](./enygma_retail_payments) (UTXO-based)
* [Enygma Delivery-vs-Payment (DvP)](./enygma_dvp) (UTXO-based)
* [Enygma Delivery-vs-Payment (DvP) Auctions](./enygma_dvp_auctions) (UTXO-based)

There is also an [interactive demo](./enygma_demo) — one self-contained HTML file, no build step.
You generate a keypair, choose which of the four protocols to run it through, and watch the
cryptography happen: real commitments, real AEAD payloads, real trial decryption. Institutional
Payments additionally lets you view the same ledger as a bank, as the chain, as the regulator and
as the operator.

> **Usage policy:** every Enygma deployment must use $RLS as its fee token, unless agreed with
> the Rayls Foundation. See [`USAGE-POLICY.md`](./USAGE-POLICY.md).

## Join the setup ceremony

Before joining from source, install [Git](https://git-scm.com/install/) and
[Go 1.26 or later](https://go.dev/doc/install). Open a new terminal and check
`git --version` and `go version`. Set `PUBLIC_KEY` and `ROUND` to the signing key
and drand round from the independent ceremony announcement. [Check ceremony status](https://enygma-ceremony.rayls.com/)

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

Compare the commit printed by the client with the commit published by the ceremony organizers.
Keep the terminal open until the coordinator accepts your contribution. Save the contribution
SHA-256 and signed acceptance JSON. [Participant guide](./enygma_ceremony/README.md#join-from-source) · [Operator runbook](./enygma_ceremony/RUNBOOK.md)

## Repository layout

Each variant is a self-contained set of Go modules plus Solidity contracts; nothing outside
`enygma_dvp/src` is imported across variants. See each project's own README for its full layout
and manual run steps.

| Project | Model | Contains |
|---|---|---|
| [`enygma_payments`](./enygma_payments) | Account-based | contracts, gnark proof server, relayer, Go client/CLI |
| [`enygma_retail_payments`](./enygma_retail_payments) | UTXO-based | contracts, gnark proof server, relayer, private tags, demo |
| [`enygma_dvp`](./enygma_dvp) | UTXO-based | contracts, gnark proof server, relayer, deploy/init scripts, demo |
| [`enygma_dvp_auctions`](./enygma_dvp_auctions) | UTXO-based | contracts, gnark proof server, deploy/init scripts |
| [`enygma_demo`](./enygma_demo) | — | single-file interactive HTML demo (no build step) |

### Relayer deployment

Deploy the DvP, retail and account-based payments relayers behind TLS termination
on any non-loopback network. Restrict the relayer's plaintext HTTP port to the
TLS terminator so clients cannot bypass it and expose their bearer tokens and
request bodies. Set `RELAYER_RPC_URL` to a trusted Ethereum RPC endpoint. The
relayer relies on it for transaction inputs such as the nonce and gas prices.

Each DvP or retail relayer uses one `RELAYER_API_KEY` for all of its clients.
By default their per-IP limit uses the TCP peer address. Behind a reverse proxy,
set `RELAYER_TRUSTED_PROXIES` to a comma-separated list of the proxy IP addresses
or CIDRs and configure those proxies to replace or sanitize incoming forwarding
headers. An empty list ignores forwarded addresses.

The public `GET /health` endpoint returns HTTP 200 for a running relayer. Check
`chainReachable` in the response to see whether its RPC endpoint is serving chain data.

### Protocol docs index

| Doc | Covers |
|---|---|
| [`source_of_true.md`](./source_of_true.md) | Design rationale shared across all four variants — why Poseidon, why Groth16, why BN254, and where each primitive appears in code. |
| [`enygma_dvp/protocol_description.md`](./enygma_dvp/protocol_description.md) | DvP protocol overview: the swap flow step by step, then deposit, payment and withdrawal; points to `dvp_protocol.md` for the formal definitions. |
| [`enygma_dvp/dvp_protocol.md`](./enygma_dvp/dvp_protocol.md) | DvP's formal definitions: commitment structure, nullifiers, key generation, ZK proof statements, what deposits, spends and exits reveal on chain, security goals. |
| [`enygma_dvp/docs/`](./enygma_dvp/docs/) | DvP's own doc set: gnark proof API, Merkle API, per-flow walkthroughs — see its own [README](./enygma_dvp/docs/README.md). |
| [`enygma_payments/protocol_description.md`](./enygma_payments/protocol_description.md) | Institutional (account-based) payments protocol. |
| [`enygma_retail_payments/protocol_description.md`](./enygma_retail_payments/protocol_description.md) | Retail (UTXO-based) payments protocol. |
| [`enygma_dvp_auctions/docs/protocol_description.md`](./enygma_dvp_auctions/docs/protocol_description.md) | Auction protocol overview. |
| [`enygma_dvp_auctions/docs/auction_protocol_v2.md`](./enygma_dvp_auctions/docs/auction_protocol_v2.md) | Changes from the v1 auction protocol. |
| [`enygma_dvp_auctions/docs/docs.md`](./enygma_dvp_auctions/docs/docs.md) | Auction technical reference (contract/circuit-level). |

## Development

The repo is ~25 independent Go modules (`git ls-files '*go.mod'` lists them) — there is no single
`go build ./...` at the root. The [`Makefile`](./Makefile) loops over all of them:

```bash
make help       # list every target
make hooks      # once per clone: gofmt + gitleaks checks before every commit
make ci         # what CI runs: gofmt check + build + vet + unit tests, every module
make ci MODULE=enygma_dvp/src   # the same, scoped to one module
```

`make hooks` also installs a copy of the primer diff driver in the Git common
directory. Rerun it from a trusted checkout to update that copy.

Detached stacks record their PIDs and log directories under
`${TMPDIR:-/tmp}/enygma-$(id -u)`, a private directory for the current user.

CI (`.github/workflows/ci.yml`) runs `make ci` per module on every push and pull request against
`main`. Dependency updates are managed by [Dependabot](./.github/dependabot.yml); every Go module
must be listed there, and CI fails if a new one is added without a matching entry.

`make ci` does not include integration tests — those need a running chain and gnark proof server,
and skip themselves when those aren't reachable. `make dvp-chain`, `make dvp-gnark`, etc. give the
DvP local dev loop (`make help` lists the retail and auctions equivalents); `enygma_payments` isn't
wired into the Makefile yet — see its `demo_instructions.md` and `gnark-server/README.md`.

## System Architecture

* **Users**: Traditional users of the system who want to transact with other users. 

* **Privacy Node(s)**: High-performance single node EVM blockchain(s) designed to support the needs of financial institutions and high-throughput. 

* **Private Network Hub**: Underlying blockchain that acts as a global ledger, (ZK) verifier, and bulletin board for Privacy Nodes to use for transactions and (encrypted) communications. 

* **Auditor** (optional): The auditor is an entity that oversees the transactions that take place in the system. This exists solely in case the system is deployed in a permissioned setting with the involvement of financial institutions. We note that the auditor only has a complete view of transactions that happen in the network iff the participants share the 'view' key with the auditor. We note that the auditor has no ability to spend funds on behalf of any system entity.

* **Issuer**: Entity that issues and is the admin of a specific token. In specific settings, the issuer may also be the auditor (e.g., a government entity issues a token that must follow strict compliance rules). 

```mermaid

flowchart LR
a["User A"]
pl_a["Privacy<br>Node A "]
sh("Private Network Hub")
pl_b["Privacy<br>Node B "]
b["User B"]

auditor["Auditor<br>(Optional)"]
issuer["Issuer"]

a <-->pl_a <--> sh
auditor <-.-> sh
sh <--> pl_b <--> b
sh <-.-> issuer
```

### Adversarial Model
We assume that the Private Network Hub runs a Byzantine Fault Tolerant consensus and provides both safety and liveness. 

We assume an active network adversary with complete view of the network. Therefore, the adversary actively tries to infer which parties are transacting given the inboud/outbound messages in the system. 

We assume every Privacy Node runs a full node of the underlying blockchain (i.e., the Private Network Hub). As a result, Privacy Nodes can always have access to the latest block(s) of the Private Network Hub. As a result, Privacy Nodes can also perform a trivial Private Information Retrieval (PIR) protocol that downloads the latest block and executes lookups locally on their own database. This ensures that, when trying to obtain information for a specific transaction, the Privacy Nodes do not reveal which item is being queried, thus ensuring that any sensitive information involving which data is being queried is never leaked to external parties. 

Additionally, if present, we assume that the auditor is honest/trusted. In other words, the auditor will ensure the privacy of all the key material and sensitive data that falls under their responsibility. 

## Helpful Mental Model
If the reader is familiar with the Ethereum ecosystem, the easiest way to think about our approach is probably the following:

The Private Network Hub is equivalent to an underlying L1. The Privacy Nodes are effectively high-performance custom (validium) L2s. The balance (aka TVL) of each L2 is in the underlying L1 in a shielded manner to ensure the privacy of each institution. Moreover, all of the different shielded balances are recorded in a single L1 contract to ensure the liquidity is unified, as opposed to fragmented across different contracts. This approach ensures that entities can quickly transact with each other without very expensive operations on the underlying L1. 
