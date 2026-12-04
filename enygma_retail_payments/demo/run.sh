#!/usr/bin/env bash
# Enygma Retail Payments Demo — build and launch script.
#
# Prerequisites (start each in a separate terminal before running this):
#
#   1. Hardhat node
#        cd ../enygma_dvp && npx hardhat node
#
#   2. Deploy + init contracts  (also deploys TagChannelRegistry)
#        cd enygma_retail_payments && bash setup.sh
#
#   3. Gnark server (port 8082)
#        cd gnark_circuits && go run ./cmd/server
#
#   4. Relayer (port 8090) — plain mode only:
#        cd relayer
#        RELAYER_PRIVATE_KEY=9883c26cc126a37158c4ffcc9d401d3ffa41187d9b1a18ce4912398d22597cda \
#        RELAYER_API_KEY=test-api-key-dev-only \
#        go run main.go
#
#        For "With Tag" mode, also pass the tag channel registry (printed below):
#        RELAYER_TAG_CHANNEL_REGISTRY_ADDR=<TagChannelRegistry addr>
#        RELAYER_REGISTRY_SPEND_LIMIT_WEI=1000000000000000000
#        RELAYER_REGISTRY_GAS_PRICE_WEI=1000000000
#
# Usage:
#   cd demo && bash run.sh
#   open http://localhost:9091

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
BIN_DIR="$(mktemp -d "${TMPDIR:-/tmp}/retail-demo.XXXXXX")"
trap 'rm -rf "$BIN_DIR"' EXIT

echo "[run.sh] running go mod tidy…"
go mod tidy

echo "[run.sh] building demo binary…"
go build -o "$BIN_DIR/retail_payments_demo" .

# Print the tag channel registry from receipts.json for "With Tag" relayer setup.
RECEIPTS="$(pwd)/../build/receipts.json"
if [ -f "$RECEIPTS" ]; then
    TAG_CH=$(python3 -c "import json,sys; d=json.load(open('$RECEIPTS')); print(d.get('TagChannelRegistry',{}).get('contractAddress','<not deployed>'))" 2>/dev/null || echo "<error>")
    echo ""
    echo "[run.sh] For 'With Tag' mode, start the relayer with:"
    echo "  cd ../relayer"
    echo "  RELAYER_PRIVATE_KEY=9883c26cc126a37158c4ffcc9d401d3ffa41187d9b1a18ce4912398d22597cda \\"
    echo "  RELAYER_API_KEY=test-api-key-dev-only \\"
    echo "  RELAYER_REGISTRY_SPEND_LIMIT_WEI=1000000000000000000 \\"
    echo "  RELAYER_REGISTRY_GAS_PRICE_WEI=1000000000 \\"
    echo "  RELAYER_TAG_CHANNEL_REGISTRY_ADDR=$TAG_CH \\"
    echo "  go run main.go"
    echo ""
fi

echo "[run.sh] starting demo server on http://localhost:9091"
"$BIN_DIR/retail_payments_demo" "$@" &
demo=$!
trap 'kill "$demo" 2>/dev/null' INT TERM HUP
wait "$demo"
