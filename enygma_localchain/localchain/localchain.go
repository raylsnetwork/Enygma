// Package localchain tells a local development chain from any other, and
// refuses this repository's committed development accounts anywhere else.
//
// The deploy and init commands of enygma_dvp, enygma_retail_payments and
// enygma_dvp_auctions sign with the first account of their config. The
// committed configs hold development accounts whose private keys this
// repository publishes, so a deployment signed with one of them is owned by
// a key anyone can use. RefuseDevKeyOffLocal stops such a run before it
// sends anything, unless the node is a local development chain: a loopback
// host whose node reports chain id 1337 or 31337.
package localchain

import (
	"context"
	"fmt"
	"math/big"
	"net"
	"strings"
)

// ChainIDReader is the one call these checks make to a node: eth_chainId.
// go-ethereum's ethclient.Client and simulated.Client implement it.
type ChainIDReader interface {
	ChainID(ctx context.Context) (*big.Int, error)
}

// localChainIDs are the chain ids of local development chains: 1337, the
// Hardhat node the enygma_dvp and retail stacks run, and 31337, Hardhat's
// default, which enygma_dvp_auctions' config names.
var localChainIDs = []int64{1337, 31337}

// IsLocalChainID reports whether id is a local development chain's.
func IsLocalChainID(id *big.Int) bool {
	if id == nil {
		return false
	}
	for _, local := range localChainIDs {
		if id.Cmp(big.NewInt(local)) == 0 {
			return true
		}
	}
	return false
}

// IsLoopbackHost reports whether host, as a config's network.host gives it,
// names this machine: "localhost" or a loopback IP address (127.0.0.0/8,
// ::1, with or without brackets).
func IsLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	return ip != nil && ip.IsLoopback()
}

// IsLocal reports whether the node at host is a local development chain:
// host is a loopback host and the node itself reports a local chain id. It
// asks the node only when host is a loopback host.
func IsLocal(ctx context.Context, host string, node ChainIDReader) (bool, error) {
	if !IsLoopbackHost(host) {
		return false, nil
	}
	id, err := node.ChainID(ctx)
	if err != nil {
		return false, fmt.Errorf("read the node's chain id: %w", err)
	}
	return IsLocalChainID(id), nil
}

// RefuseDevKeyOffLocal returns an error when signer is one of this
// repository's development accounts (IsDevAccount) and the node at host is
// not a local development chain (IsLocal), or cannot be confirmed as one.
// Any other signer passes without a call to the node.
func RefuseDevKeyOffLocal(ctx context.Context, host string, node ChainIDReader, signer [20]byte) error {
	if !IsDevAccount(signer) {
		return nil
	}
	local, err := IsLocal(ctx, host, node)
	if err != nil {
		return fmt.Errorf("refusing to sign with development account %s, whose key this repository publishes, before the node confirms a local chain: %w", hexAddress(signer), err)
	}
	if !local {
		return fmt.Errorf("refusing to sign with development account %s, whose key this repository publishes, on a node that is not a local development chain (a loopback network.host whose node reports chain id 1337 or 31337): put a key of your own in network.accounts[0]", hexAddress(signer))
	}
	return nil
}
