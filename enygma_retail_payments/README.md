# Enygma Retail Payments

> **WARNING: Demo purposes only.**
> `enygmapayment.config.json` contains private keys of this repository's own development mnemonic (the one in `enygma_dvp/hardhat.config.js`; they are not Hardhat's default accounts). They are public because this repository publishes them. Do **not** use these keys on any real network or to hold real funds. Replace them with your own keys before any non-local deployment: `scripts/cmd/deploy` and `scripts/cmd/init` refuse to sign with them unless the node is a local chain (a loopback `host` whose node reports chain id 1337 or 31337).

## Motivation

An anonymous payment system that is completely quantum-private and provides auditability. To make it quantum-secure end-to-end, one must simply update the ZK module to use a zero-knowledge proof scheme that is quantum-secure.

## Protocol Properties

## System Architecture

Our system is simple: **users** (e.g., a bank customers) are directly connected to **privacy nodes** (i.e., a high-performance single-node EVM blockchain). Each of the privacy nodes, is connected to a **private network hub**, which effectively acts as a bulletin board for all privacy nodes to leverage as a universal (encrypted) messaging layer and verification layer. **Issuer(s)** are the managers/admins of specific assets on the private network hub. Every registration also publishes the user's view key encrypted to an **auditor** (the audit ciphertexts). The contract cannot open them, so it takes a registration only with the auditor's signed attestation, which the auditor gives once the audit ciphertexts open, under its key, to the view key being registered. The auditor reads the notes of every user it attested (see [Audit ciphertexts](./protocol_description.md#audit-ciphertexts)). A more formal protocol description is documented [here](./protocol_description.md).

```mermaid
---
config:
  theme: normal
  layout: elk
  look: handDrawn
---
flowchart LR
    U(["User(s)"])
    B(["Blockchain"])
    I(["Issuer"])
    A(["Auditor"])


    U <-.-> B <-.-> I & A
```

## Protocol Overview

TBD

## Cryptographic Primitives

```mermaid
---
config:
  theme: normal
  layout: elk
  look: handDrawn
---
flowchart TD
    A(["Enygma Retail Payments"])

    Asymmetric("Asymmetric Crypto")
    Symmetric("Symmetric Crypto")
    ZK("Zero-Knowledge Proofs")
    Commits("Commitments")

    A -->  Asymmetric & Commits & Symmetric & ZK

    Symmetric --> aes("AES-GCM")

    Asymmetric --> View("View Keypair") & Spend("Spend Keypair")

    View --> MLKEM("Lattice-based<br>(ML-KEM)")
    Spend --> Hash("Hash-based<br>(Poseidon)")

    ZK --> snarks("ZK-SNARKs<br>(Groth16)")
    Commits --> Hash
```

Note: We intend to update the ZK module to use a quantum-secure ZK scheme once the schemes become more practical/usable. This change will make the entire system quantum-secure (as opposed to quantum-private). We also intend to leverage the ability of having [Single-Server Private Outsourcing of zk-SNARKs
](https://eprint.iacr.org/2025/2113) to allow clients to submit ZK proofs to the Private Network Hub component of the system without incurring in unnecessary hardware costs.

## Repository Layout

```
enygma_retail_payments/
├── gnark_circuits/     # Gnark ZK server (Go module: enygma_retail_payments/gnark_circuits, port 8082)
│   ├── scripts/keys/   # Proving/verifying keys (PaymentPK/VK, PrivateMintPK/VK)
│   └── cmd/export_vk/  # Exports VK to circom JSON format for on-chain init
├── src/                # Core Go library (module: enygma_retail_payments/src)
├── test/               # Integration tests (module: enygma_retail_payments/test)
├── scripts/            # Deployment and initialization scripts
│   ├── cmd/deploy      # Deploys all contracts; writes build/receipts.json
│   └── cmd/init        # Initializes EnygmaDvp on-chain with VKs and vault
├── contracts/          # Solidity contracts
│   └── abis/           # Copies of enygma_dvp's build (scripts/copy_dvp_abis.sh)
└── build/              # Deployment receipts + exported VK JSONs (gitignored)
```

> **The deployed bytecode** is built from source, and `enygma_dvp`'s
> `test/hardhat/RetailArtifacts.test.js` checks each artifact `scripts/cmd/deploy` loads:
> `contracts/abis/` holds copies of `enygma_dvp`'s build (`scripts/copy_dvp_abis.sh`), and
> `contracts/user_registry/UserRegistry.json`, `private_tags/contracts/TagChannelRegistry.json`
> and `TagRegistry.json` are builds of the `.sol` beside them. After changing one of those
> three sources, run `npx hardhat run scripts/retail_artifacts.js` in `enygma_dvp` and commit
> the JSON it writes.
>
> **Note on `PrivateMintPK.key` / `PrivateMintVK.key`:** `make dvp-keygen` copies these
> keys into `enygma_dvp`. `enygma_dvp`'s `PrivateMintVerifier.sol`, which both deployments
> deploy, has their VK baked in, so regenerating them means writing that file again
> (`setup.sh` step 1/5, `go run ./cmd/export_verifier/`), compiling and copying it, and
> rerunning `make dvp-keygen`; otherwise proof verification reverts on-chain. The
> `export_verifier` unit test fails while the committed file is another key's verifier.
>
> **The Payment-family keys** (`Payment`, `Payment2in`, `PaymentFee`,
> `PaymentRelayerFeePublic`, `UsdrFee`) are enygma_dvp's too: its gnark server proves
> these circuits from this module's `gnark_circuits/templates`, and `make dvp-keygen`
> copies these keys, which its deployments register. `make dvp-stack` and enygma_dvp's
> `export_vk_init` and `export_vk_payment` refuse any others. After regenerating them,
> rerun `make dvp-keygen`.

## Prerequisites

- Go 1.26+
- Node.js + npm (for Hardhat)
- A running instance of **[enygma_dvp](../enygma_dvp)** providing the Hardhat node on port 8545

> **Dependency on `enygma_dvp`:** `src/` and `test/` import `github.com/raylsnetwork/enygma_dvp/src`
> via a local `replace` directive. Both repos must be cloned **side-by-side** in the same
> parent directory:
> ```
> parent/
> ├── enygma_dvp/
> └── enygma_retail_payments/
> ```
> Once `enygma_dvp/src` is published as a versioned Go module the `replace` directives
> in `src/go.mod` and `test/go.mod` can be removed.

## How to Run

### 1. Start the Hardhat node (from `enygma_dvp/`, keep running)

```bash
cd ../enygma_dvp
npx hardhat node
```

### 2. Deploy, export VK, and initialize contracts

Run `setup.sh` from the `enygma_retail_payments/` root. It writes `enygma_dvp`'s
`PrivateMintVerifier.sol` from the PrivateMint VK, compiles contracts, regenerates
Poseidon artifacts, copies the updated ABIs, exports the VKs, deploys all contracts,
and initializes them on-chain.

```bash
bash setup.sh
```

<details>
<summary>Manual steps (equivalent to setup.sh)</summary>

```bash
# Write enygma_dvp's PrivateMintVerifier.sol from the PrivateMint VK
cd gnark_circuits
go run ./cmd/export_verifier/ ../../enygma_dvp/contracts/core/contracts/PrivateMintVerifier.sol

# Compile Solidity contracts and regenerate Poseidon artifacts
cd ../../enygma_dvp
npx hardhat compile
node regen_poseidon.mjs

# Copy updated ABIs to retail payments
bash ../enygma_retail_payments/scripts/copy_dvp_abis.sh

# Export Payment VK to build/Payment.json
cd ../enygma_retail_payments/gnark_circuits
go run ./cmd/export_vk/ ../build

# Deploy contracts (writes build/receipts.json), built in a private directory
cd ../enygma_retail_payments
bin=$(mktemp -d)
go build -C scripts -o "$bin/rp_deploy" ./cmd/deploy && "$bin/rp_deploy"

# Initialize contracts on-chain (registers VK and vault)
go build -C scripts -o "$bin/rp_init" ./cmd/init && "$bin/rp_init"
```

</details>

### 3. Start the gnark ZK server (port 8082, keep running)

```bash
cd gnark_circuits
go run ./cmd/server
```

The server loads proving/verifying keys from `./scripts/keys/` at startup. Pre-generated
keys are committed to the repo, so no key-generation step is needed for a standard run.
See [Regenerating Keys](#regenerating-provingverifying-keys) only if you change circuit parameters.

It listens on `127.0.0.1:8082`. Environment variables:

| Variable | Default | Effect |
|---|---|---|
| `GNARK_BIND_HOST` | `127.0.0.1` | Interface to listen on. Proof requests carry witness data in cleartext, so put TLS and access control in front of any other interface. The clients' default URL dials `127.0.0.1`: a `::1` bind needs an explicit `http://[::1]:8082` client URL. |
| `GNARK_AUTH_TOKEN` | unset | When set, every request needs `Authorization: Bearer <token>`. |
| `GNARK_MAX_CONCURRENT_PROOFS` | `GOMAXPROCS` | Proofs running at once; others wait up to 30 s, then get 503. |

Request bodies over 512 KiB are rejected.

### 4. Run integration tests

```bash
cd test
go test ./... -v -timeout 600s
```

Requires the Hardhat node (step 1), deployed+initialized contracts (step 2), and the
gnark server (step 3).

Run the private-tag integration tests from the repository root.

```bash
make shield-stack
make retail-tags-test
make shield-stack-stop
```

The on-chain workflow runs `make retail-tags-test` after `make retail-test`
so the tag tests also cover vault tree rollover. The target treats every
skipped test as a failure.

## Regenerating Proving/Verifying Keys

From the repo root:

```bash
make retail-keygen
```

It regenerates every circuit's keys and writes `scripts/keys/keys.src`, the fingerprint
of the circuit sources they were built from (`scripts/keys_src.sh`). Keys and stamp are
committed together: `make retail-keys-check` (part of `make check`, and run in CI) fails
when a circuit source or `enygma_gnark_shared` no longer matches the stamp. (`go run
./cmd/keygen -only Payment,PaymentFee` regenerates just those circuits, but writes no
stamp.)

After regenerating, re-run `setup.sh` (or the manual steps above) to export the new VKs,
write `enygma_dvp`'s `PrivateMintVerifier.sol` and copy its build, and re-initialize the
contracts; commit the `.sol` and `contracts/abis/PrivateMintVerifier.json` with the keys; then
`make dvp-keygen`, which copies the new PrivateMint and Payment-family keys (see the notes
above).

`make retail-keygen` runs a single-party setup: whoever runs it holds the randomness that
could forge proofs. Production keys come from the multi-party ceremony instead:
`go run ./cmd/export_r1cs -out <dir>` (from `gnark_circuits/`) writes every circuit the
server proves as `<Name>.r1cs`, with `keys.json`, the paths the server loads their keys from.
That is the input of [`enygma_ceremony`](../enygma_ceremony), which seals the keys at those
paths.

## Statement Layouts

Each Payment-family circuit's statement layout (the order, offsets and sizes of its
public signals) is derived from the circuit's own public fields at the config it is
deployed at (`gnark_circuits/templates/statement.go`; the configs are in
`templates/deployed.go`, which keygen and the prove handlers also read). Two committed
files are generated from the layouts:

- `layout/layout.go`: a dependency-free Go package imported by the relayer, the test
  suites and the demo;
- `../enygma_dvp/contracts/core/contracts/PaymentStatementLayout.sol`: the constants
  library `EnygmaDvp.sol` and `Erc20CoinVault.sol` read retail receipts through.

After changing any Payment-family circuit's public signals or deployed config,
regenerate both:

```bash
cd gnark_circuits
go generate ./cmd/genlayout
```

`go test ./cmd/genlayout` fails while either file is stale. It also pins each of
`Erc20CoinVault.sol`'s Payment-family statement length checks, and the verifying key
each length dispatches to, to its circuit's statement length.

enygma_dvp's Go package `../enygma_dvp/layout` holds these layouts too, derived from
the same templates; regenerate it with `cd ../enygma_dvp/gnark_circuits && go generate
./cmd/genlayout`, whose `go test ./cmd/genlayout` fails while it is stale.

## Implementation Details

TBD

## Performance

To show that our protocol runs on commodity hardware and does not come with extreme hardware requirements, we measured the performance of our design using a Mac mini M1 from 2020 with 16GB of memory. We obtained the following numbers:

- **Constraints:** TBD
- **(Groth16) Prover time:** TBD
- **(Groth16) Verifier cost:** TBD

## Peer-Reviewed Publications

TBD
