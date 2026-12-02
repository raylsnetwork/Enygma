#!/usr/bin/env bash
# Verify the installed keys (scripts/verify_production_keys.sh) and the reviewed
# main verifier before a remote deploy.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
bash "$root/scripts/verify_production_keys.sh" enygma_payments
go -C "$root/enygma_payments/gnark-server" run ./cmd/verify_deployed_verifier -vk keys/EnygmaVk.key -artifact "$1"
