#!/usr/bin/env bash
# Verify a protocol's installed keys against its approved setup ceremony seals:
# the check every deploy and init runs before it sends anything to a chain that
# is not a local development chain.
#
#   scripts/verify_production_keys.sh <module> [<export> <vk dir>]
#
# <module> is enygma_payments, enygma_retail_payments, enygma_dvp or
# enygma_dvp_auctions. The script compiles the module's circuits afresh
# (cmd/export_r1cs) and runs `ceremony verify-keys` on its gnark module, the
# key root, which holds the Phase 2 seal record (ceremony-seal.json). It
# fails on the first difference.
#
# enygma_dvp's key root also holds enygma_retail_payments' PrivateMint and
# Payment-family keys, which retail's Phase 2 seals: for enygma_dvp it
# verifies retail's key root too, requires DvP's copies to be retail's byte
# for byte, and requires the committed PrivateMintVerifier.sol, which the DvP
# deploys compile, to be the verifier of retail's verified PrivateMint key.
#
# With <export> and <vk dir> (new or empty), it then runs the module's
# <export> command from the verified key root into <vk dir>: the verifying-key
# JSON files an init registers. export_vk_init exports only the keys a
# ceremony seals (-sealed-only) and gives every other slot the unprovable
# placeholder.
#
# Settings, all required:
#   CEREMONY_SRS                        absolute path of the approved Phase 1 SRS, its seal record beside it (<SRS>.json)
#   CEREMONY_PHASE1_SEAL_SHA256         approved SHA-256 of that Phase 1 seal record
#   CEREMONY_PHASE2_SEAL_SHA256         approved SHA-256 of <module>'s Phase 2 seal record
#   CEREMONY_RETAIL_PHASE2_SEAL_SHA256  enygma_dvp only: approved SHA-256 of enygma_retail_payments' Phase 2 seal record
set -euo pipefail

usage() {
    echo "usage: scripts/verify_production_keys.sh <enygma_payments|enygma_retail_payments|enygma_dvp|enygma_dvp_auctions> [<export> <vk dir>]" >&2
    exit 2
}
[ $# -eq 1 ] || [ $# -eq 3 ] || usage
module=$1 export=${2:-} out=${3:-}
case "$module" in
    enygma_payments) gnark=enygma_payments/gnark-server exports="" ;;
    enygma_retail_payments) gnark=enygma_retail_payments/gnark_circuits exports="export_vk" ;;
    enygma_dvp) gnark=enygma_dvp/gnark_circuits exports="export_vk_init export_vk_payment" ;;
    enygma_dvp_auctions) gnark=enygma_dvp_auctions/gnark_circuits exports="export_vk_init_auction" ;;
    *) usage ;;
esac
if [ -n "$export" ] && [[ " $exports " != *" $export "* ]]; then
    echo "verify_production_keys.sh: $module has no export $export (it has: ${exports:-none})" >&2
    exit 2
fi

: "${CEREMONY_SRS:?set CEREMONY_SRS to the absolute path of the approved Phase 1 SRS}"
: "${CEREMONY_PHASE1_SEAL_SHA256:?set CEREMONY_PHASE1_SEAL_SHA256 to the approved Phase 1 seal digest}"
: "${CEREMONY_PHASE2_SEAL_SHA256:?set CEREMONY_PHASE2_SEAL_SHA256 to the approved $module Phase 2 seal digest}"
if [ "$module" = enygma_dvp ]; then
    : "${CEREMONY_RETAIL_PHASE2_SEAL_SHA256:?set CEREMONY_RETAIL_PHASE2_SEAL_SHA256 to the approved enygma_retail_payments Phase 2 seal digest (enygma_dvp registers retail keys)}"
fi
if [ -n "$out" ]; then
    mkdir -p "$out"
    if [ -n "$(ls -A "$out")" ]; then
        echo "verify_production_keys.sh: $out is not empty" >&2
        exit 2
    fi
fi

root="$(cd "$(dirname "$0")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# verify <protocol> <gnark module> <approved Phase 2 seal digest>
verify() {
    go -C "$root/$2" run ./cmd/export_r1cs -out "$tmp/$1"
    go -C "$root/enygma_ceremony" run ./cmd/ceremony verify-keys \
        -ceremony "$1" -srs "$CEREMONY_SRS" -r1cs "$tmp/$1" -keys "$root/$2" \
        -phase1-seal-sha256 "$CEREMONY_PHASE1_SEAL_SHA256" -phase2-seal-sha256 "$3"
}

verify "$module" "$gnark" "$CEREMONY_PHASE2_SEAL_SHA256"

if [ "$module" = enygma_dvp ]; then
    retail=enygma_retail_payments/gnark_circuits
    verify enygma_retail_payments "$retail" "$CEREMONY_RETAIL_PHASE2_SEAL_SHA256"
    for c in PrivateMint Payment Payment2in PaymentFee PaymentRelayerFeePublic UsdrFee; do
        for k in PK VK; do
            cmp -s "$root/$gnark/scripts/keys/$c$k.key" "$root/$retail/scripts/keys/$c$k.key" || {
                echo "$gnark/scripts/keys/$c$k.key is not the verified $retail/scripts/keys/$c$k.key" >&2
                exit 1
            }
        done
    done
    go -C "$root/$retail" run ./cmd/export_verifier/ "$tmp/PrivateMintVerifier.sol"
    sed 's/^contract Verifier {$/contract PrivateMintVerifier {/' "$tmp/PrivateMintVerifier.sol" |
        cmp -s - "$root/enygma_dvp/contracts/core/contracts/PrivateMintVerifier.sol" || {
        echo "enygma_dvp/contracts/core/contracts/PrivateMintVerifier.sol is not the verifier of the verified PrivateMintVK.key" >&2
        exit 1
    }
fi

case "$export" in
    "") ;;
    export_vk_init) go -C "$root/$gnark" run ./cmd/export_vk_init -sealed-only "$out" ;;
    *) go -C "$root/$gnark" run "./cmd/$export" "$out" ;;
esac
echo "Verified $module's installed keys against the approved ceremony seals${out:+; their verifying keys are in $out}."
