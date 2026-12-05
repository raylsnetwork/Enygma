#!/usr/bin/env bash
# Enygma Retail Shield Demo — one-command launcher.
#
# Compiles the contracts (and regenerates Poseidon), starts a fresh Hardhat
# node, runs the retail setup (deploy, init, USDr fixed fee = 1), starts the
# gnark server and the relayer, then builds and serves the demo on
# http://127.0.0.1:9092.
# Ctrl-C (or any failure) stops everything this script started.
#
# Usage:
#   cd enygma_retail_payments/shield_demo && bash run.sh
#   bash run.sh --no-demo     # bring up the stack only (e.g. for the integration test)
#   make shield-stack         # the same, detached: returns once the stack is up
#
# Service logs go to $LOG_DIR (default: a fresh temp directory), which the
# demo tails into its terminal's hardhat, gnark and relayer tabs. The relayer
# keeps its fee-note openings in build/relayer_fee_notes.jsonl, where the
# integration test reads them; each run starts it afresh with the chain.
#
# Checking a page change: the demo runs with -dev, so it serves index.html
# from disk on every request — edit it and refresh the browser, no rebuild or
# restart. Open http://127.0.0.1:9092/?fast to play every hop at the minimum
# hold, so the hop queue keeps up with the run and its end (owner tints,
# replaying a finished step) can be checked as soon as the engine finishes.
# Hand-checking a page ticket in the browser: see HAND_CHECK.md.
# An engine (Go) change: make shield-demo-restart. A gnark_circuits/server
# change: make shield-gnark-restart. Both keep the chain and the other services.

set -euo pipefail

DEMO_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$DEMO_DIR/.." && pwd)"
DVP_ROOT="$(cd "$ROOT/../enygma_dvp" && pwd)"
. "$ROOT/../scripts/stack_lib.sh"
use_log_dir shield_demo
use_node "$(cat "$DVP_ROOT/.nvmrc")"

START_DEMO=1
[ "${1:-}" = "--no-demo" ] && START_DEMO=0

# preflight — fails in a second, with the fix, on what otherwise fails minutes
# in: an unsupported Node (Hardhat 2 runs on 20, 22 or 24), enygma_dvp's npm
# packages not installed, or Groth16 keys still Git LFS pointers.
preflight() {
    local ok=1 major
    major=$(node_major)
    if [ "$major" -lt 20 ]; then
        say "Node $(node -v 2>/dev/null || echo missing) is too old for Hardhat; use 20 or later: cd $DVP_ROOT && nvm install && nvm use" >&2
        ok=0
    fi
    if [ ! -x "$DVP_ROOT/node_modules/.bin/hardhat" ]; then
        say "enygma_dvp's npm packages are not installed: cd $DVP_ROOT && npm ci" >&2
        ok=0
    fi
    local pointers
    pointers=$(grep -l '^version https://git-lfs' "$ROOT"/gnark_circuits/scripts/keys/*.key 2>/dev/null || true)
    if [ -n "$pointers" ]; then
        say "these keys are Git LFS pointers, not keys: git lfs pull --include='enygma_retail_payments/**'" >&2
        echo "$pointers" | sed 's/^/    /' >&2
        ok=0
    fi
    [ "$ok" = 1 ] || exit 1
}
preflight

# Hardhat account[2] — the relayer's signing key (demo only).
RELAYER_KEY=9883c26cc126a37158c4ffcc9d401d3ffa41187d9b1a18ce4912398d22597cda
RELAYER_API_KEY=test-api-key-dev-only

require_free_ports 8545 8082 8090 9092

say "logs: $LOG_DIR"
FEE_NOTES="$ROOT/build/relayer_fee_notes.jsonl"
REGISTRY_SPEND="$ROOT/build/relayer_registry_spend.jsonl"
mkdir -p "$ROOT/build"
rm -f "$FEE_NOTES" "$REGISTRY_SPEND"

# Compile before the node starts: the node reads the artifacts once, at
# start, to name the contracts' custom errors in reverts. Started on a checkout
# with no artifacts (CI's), it reports each one as "unrecognized custom
# error", and every test that matches an error name fails.
say "[1/7] compiling contracts and regenerating Poseidon…"
# Poseidon.sol is a placeholder: compile overwrites the real artifacts.
step compile "$DVP_ROOT" bash -c 'npx hardhat compile && node regen_poseidon.mjs'
bash "$ROOT/scripts/copy_dvp_abis.sh"

say "[2/7] starting a fresh Hardhat node…"
start hardhat "$DVP_ROOT" npx hardhat node
wait_port hardhat 8545

say "[3/7] deploying and initialising the retail contracts…"
step setup "$ROOT" bash -c "(cd gnark_circuits && go run ./cmd/export_vk/ ../build) &&
    go build -C scripts -o '$BIN_DIR/deploy' ./cmd/deploy && go build -C scripts -o '$BIN_DIR/init' ./cmd/init &&
    '$BIN_DIR/deploy' && '$BIN_DIR/init'"

say "[4/7] setting the USDr fixed fee to 1…"
step usdr-fee "$DEMO_DIR" go run ./cmd/set_usdr_fee -root "$ROOT" -fee 1

receipt_addr() {
    python3 -c "import json,sys; print(json.load(open('$ROOT/build/receipts.json'))['$1']['contractAddress'])"
}

say "[5/7] starting the gnark server…"
step build-gnark "$ROOT/gnark_circuits" go build -o "$BIN_DIR/gnark_server" ./cmd/server
start gnark "$ROOT/gnark_circuits" "$BIN_DIR/gnark_server"
wait_port gnark 8082

say "[6/7] starting the relayer…"
step build-relayer "$ROOT/relayer" go build -o "$BIN_DIR/relayer" .
# RELAYER_TAG_REGISTRY_ADDR: TagRegistry is unused for shield payments (those
# settle over the tag channel), but /relay/tag still publishes non-payment
# messages (dummy tags) through it, so the address stays configured.
start relayer "$ROOT/relayer" env \
    RELAYER_PRIVATE_KEY="$RELAYER_KEY" \
    RELAYER_API_KEY="$RELAYER_API_KEY" \
    RELAYER_FEE_SPEND_PRIVATE_KEY=123456789 \
    RELAYER_MIN_FEE=1 \
    RELAYER_FEE_NOTES_PATH="$FEE_NOTES" \
    RELAYER_REGISTRY_SPEND_LIMIT_WEI=1000000000000000000 \
    RELAYER_REGISTRY_GAS_PRICE_WEI=1000000000 \
    RELAYER_REGISTRY_SPEND_PATH="$REGISTRY_SPEND" \
    RELAYER_TAG_REGISTRY_ADDR="$(receipt_addr TagRegistry)" \
    RELAYER_TAG_CHANNEL_REGISTRY_ADDR="$(receipt_addr TagChannelRegistry)" \
    "$BIN_DIR/relayer"
wait_port relayer 8090

# Once up, wait (not watch_services, which stops the stack when a service
# exits): make shield-demo-restart and shield-gnark-restart replace a service
# under a running stack, and list the new one in $LOG_DIR/services.pids, so
# the stop stops it too.
if [ "$START_DEMO" = 0 ]; then
    mark_stack_ready
    say "stack is up (no demo). Ctrl-C to stop."
    wait
    exit 0
fi

say "[7/7] building and starting the demo…"
step build-demo "$DEMO_DIR" go build -o "$BIN_DIR/shield_demo" .
# What it was built from, for make shield-demo-stale.
"$DEMO_DIR/../../scripts/shield_demo_src.sh" >"$BIN_DIR/shield_demo.src"
start demo "$DEMO_DIR" "$BIN_DIR/shield_demo" -root "$ROOT" -logs "$LOG_DIR" -dev
wait_port demo 9092
mark_stack_ready
say "demo: http://127.0.0.1:9092  (Ctrl-C to stop everything)"
DEMO_CAPABILITY=$(sed -n 's/.*CLI capability (X-Demo-Capability): //p' "$LOG_DIR/demo.log" | tail -n 1)
say "CLI: add -H 'X-Demo-Capability: $DEMO_CAPABILITY' to protected demo requests"
# macOS's open only: on Debian/Ubuntu, open is openvt. Only for a person at a
# terminal: an agent's run is checking the stack, and a tab would open in the
# user's browser. stdin tells them apart, not stdout: a person who pipes the
# log (bash run.sh | tee run.log) still types at a terminal, while an agent's
# shell has no terminal on stdin, stdout or stderr.
[ "$(uname -s)" != Darwin ] || [ ! -t 0 ] || open http://127.0.0.1:9092 || true
wait
