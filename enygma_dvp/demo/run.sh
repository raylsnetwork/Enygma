#!/usr/bin/env bash
# Enygma DvP · NFT ↔ ERC20 Swap Demo — build and launch script.
#
# Prerequisites (start each in a separate terminal before running this):
#
#   1. Hardhat node
#        cd enygma_dvp && npx hardhat node
#
#   2. Deploy + init contracts (writes build/receipts.json)
#        make dvp-deploy dvp-init        (from the repository root)
#
#   3. Gnark server (port 8081) — must include DvP Initiator/Destination keys
#        cd enygma_dvp/gnark_circuits && go run ./cmd/server
#
# Usage:
#   cd demo && bash run.sh
#   open http://localhost:9092

set -euo pipefail
cd "$(dirname "$0")"

# Use the system clang (not Homebrew) because go-ethereum requires CGo and
# Homebrew clang has a hardcoded MacOSX26.sdk path that does not exist.
export CC=/usr/bin/clang

# The binary is built in a private directory of this run's own, never at a
# fixed name in the shared /tmp, where another user could leave a program
# that go build keeps and this script would then run. The script waits for
# the demo, passing on INT, TERM and HUP to it, and removes the directory
# when it stops.
BIN_DIR="$(mktemp -d "${TMPDIR:-/tmp}/dvp-demo.XXXXXX")"
trap 'rm -rf "$BIN_DIR"' EXIT

echo "[run.sh] building demo binary…"
go build -o "$BIN_DIR/dvp_swap_demo" .

echo "[run.sh] starting demo server on http://localhost:9092"
"$BIN_DIR/dvp_swap_demo" "$@" &
demo=$!
trap 'kill "$demo" 2>/dev/null' INT TERM HUP
wait "$demo"
