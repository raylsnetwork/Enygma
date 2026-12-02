#!/usr/bin/env bash
# setup.sh — run from enygma_retail_payments/ root after:
#   1. npx hardhat node          (Terminal 1, keep running — run from enygma_dvp/)
#   2. cd gnark_circuits && go run ./cmd/keygen   (run once when circuit changes)
#   3. bash setup.sh             (this script)
# Then separately:
#   4. cd gnark_circuits && go run ./cmd/server         (Terminal 2, keep running)
#   5. cd test && CC=/usr/bin/clang go test ./... -v -timeout 600s

set -e

ROOT="$(cd "$(dirname "$0")" && pwd)"
DVP_ROOT="$(cd "$ROOT/../enygma_dvp" && pwd)"
cd "$ROOT"

# The deploy and init binaries are built into a private directory of this
# run's own, never to fixed names in the shared /tmp, where another user
# could swap what is run.
WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/retail-setup.XXXXXX")"
trap 'rm -rf "$WORK_DIR"' EXIT

echo "==> [1/5] Writing enygma_dvp's PrivateMintVerifier.sol from the PrivateMint VK..."
# The verifier the deploy ships is enygma_dvp's build of this file, which must
# be the committed PrivateMintVK.key's verifier: after a PrivateMint keygen
# this rewrites it, to be committed with the keys (the export_verifier unit
# test fails until it is).
(cd gnark_circuits && go run ./cmd/export_verifier/ "$DVP_ROOT/contracts/core/contracts/PrivateMintVerifier.sol")

echo "==> [2/5] Compiling Solidity contracts (enygma_dvp)..."
cd "$DVP_ROOT"
npx hardhat compile
node "$DVP_ROOT/regen_poseidon.mjs"

echo "==> [3/5] Copying updated ABIs to retail payments..."
bash "$ROOT/scripts/copy_dvp_abis.sh"
cd "$ROOT"

echo "==> [4/5] Exporting VKs..."
(cd gnark_circuits && go run ./cmd/export_vk/ ../build)

echo "==> [5/5] Deploying and initialising contracts..."
CC=/usr/bin/clang go build -C scripts -o "$WORK_DIR/rp_deploy" ./cmd/deploy && "$WORK_DIR/rp_deploy"
CC=/usr/bin/clang go build -C scripts -o "$WORK_DIR/rp_init" ./cmd/init   && "$WORK_DIR/rp_init"

echo ""
echo "Setup complete."
echo ""
echo "Next steps:"
echo "  Terminal A: cd gnark_circuits && go run ./cmd/server"
echo "  Terminal B: cd test && CC=/usr/bin/clang go test ./... -v -timeout 600s"
