#!/usr/bin/env bash
# deploy.sh — Regenerate Poseidon artifacts, build and run the deploy script.
#
# Must be run from the project root:
#   cd /path/to/enygma_dvp && bash scripts/deploy.sh

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

cd "$PROJECT_ROOT"

# The binary is built in a private directory of this run's own, never at a
# fixed name in the shared /tmp, where another user could leave a program
# that go build keeps and this script would then run.
BIN_DIR="$(mktemp -d "${TMPDIR:-/tmp}/dvp-deploy.XXXXXX")"
trap 'rm -rf "$BIN_DIR"' EXIT

echo "==> [1/3] Regenerating Poseidon artifacts..."
node scripts/regen_poseidon.js

echo "==> [2/3] Building deploy binary..."
cd scripts
CC=/usr/bin/clang go build -o "$BIN_DIR/deploy_contracts" ./cmd/deploy
cd "$PROJECT_ROOT"

echo "==> [3/3] Deploying contracts..."
"$BIN_DIR/deploy_contracts"

echo ""
echo "Done. Contract addresses saved to build/receipts.json"
