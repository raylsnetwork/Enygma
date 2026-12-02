package server

import (
	"context"
	"fmt"
	"math"

	enygma "enygma_payments/relayer/contracts"
	"enygma_payments/relayer/gas"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
)

// headroomBackend is the chain backend the Enygma binding transacts through.
// With TransactOpts.GasLimit at 0, go-ethereum's bind signs with whatever
// EstimateGas returns; this EstimateGas returns the node's estimate raised by
// gas.Limit, so a ledger write estimated before an epoch roll and mined after
// it does not run out of gas. The node's eth_estimateGas still runs first, as
// the pre-flight that rejects a reverting payload before anything is signed.
type headroomBackend struct {
	bind.ContractBackend
	registry *enygma.EnygmaCaller
}

// EstimateGas returns the node's estimate for msg raised by the epoch-roll
// headroom for the registry's current size.
func (b headroomBackend) EstimateGas(ctx context.Context, msg ethereum.CallMsg) (uint64, error) {
	estimate, err := b.ContractBackend.EstimateGas(ctx, msg)
	if err != nil {
		return 0, err
	}
	registered, err := b.registry.TotalRegisteredBanks(&bind.CallOpts{Context: ctx})
	if err != nil {
		return 0, fmt.Errorf("read the registered account count: %w", err)
	}
	n := uint64(math.MaxUint64)
	if registered.IsUint64() {
		n = registered.Uint64()
	}
	return gas.Limit(estimate, n), nil
}

// newEnygmaBinding binds the Enygma contract at addr over backend, sending
// transactions through headroomBackend.
func newEnygmaBinding(addr common.Address, backend bind.ContractBackend) (*enygma.Enygma, error) {
	registry, err := enygma.NewEnygmaCaller(addr, backend)
	if err != nil {
		return nil, err
	}
	return enygma.NewEnygma(addr, headroomBackend{ContractBackend: backend, registry: registry})
}
