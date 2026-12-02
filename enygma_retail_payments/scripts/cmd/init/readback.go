package main

// What init reads back before it reports a deployment initialized or hands
// it over. A vault takes the verifier and the auction address EnygmaDvp
// holds when the vault is registered, and keeps them for good, so init reads
// each vault's own record, whether it registered the vault or found it
// registered. AccessControl keeps no list of a role's holders, so init
// replays each contract's RoleGranted and RoleRevoked logs from the block
// the contract was deployed in. Around the handover, init refuses any role
// holder, relayer or mintable vault it did not set up itself.

import (
	"bytes"
	"context"
	"fmt"
	"math/big"
	"slices"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
)

// The roles a coin vault defines besides the owner role: EnygmaDvp's, and
// the auction address's.
var (
	vaultDvpRole     = crypto.Keccak256Hash([]byte("DvpRole"))
	vaultAuctionRole = crypto.Keccak256Hash([]byte("AuctionRole"))
)

// describeRole names role in init's messages.
func describeRole(role common.Hash) string {
	switch role {
	case adminRole:
		return "DEFAULT_ADMIN_ROLE"
	case ownerRole:
		return "DEFAULT_OWNER_ROLE"
	case vaultDvpRole:
		return "DEFAULT_DVP_ROLE"
	case vaultAuctionRole:
		return "DEFAULT_AUCTION_ROLE"
	}
	return "role " + role.Hex()
}

// roleGrant is one account holding one role.
type roleGrant struct {
	role    common.Hash
	account common.Address
}

// contractLogs returns every log contract emitted from block from on.
func contractLogs(client initChain, contract common.Address, from uint64) ([]types.Log, error) {
	logs, err := client.FilterLogs(context.Background(), ethereum.FilterQuery{
		FromBlock: new(big.Int).SetUint64(from),
		Addresses: []common.Address{contract},
	})
	if err != nil {
		return nil, fmt.Errorf("read the logs of %s from block %d: %w", contract.Hex(), from, err)
	}
	return logs, nil
}

// replayRoleHolders replays the RoleGranted and RoleRevoked logs among
// logs, in order, and returns the grants still in place, in the order they
// were first made.
func replayRoleHolders(contractABI abi.ABI, logs []types.Log) ([]roleGrant, error) {
	granted, revoked := contractABI.Events["RoleGranted"], contractABI.Events["RoleRevoked"]
	held := map[roleGrant]bool{}
	var order []roleGrant
	for _, l := range logs {
		if len(l.Topics) == 0 || (l.Topics[0] != granted.ID && l.Topics[0] != revoked.ID) {
			continue
		}
		fields := map[string]interface{}{}
		if err := abi.ParseTopicsIntoMap(fields, abi.Arguments{granted.Inputs[0], granted.Inputs[1], granted.Inputs[2]}, l.Topics[1:]); err != nil {
			return nil, fmt.Errorf("read the role log in transaction %s: %w", l.TxHash.Hex(), err)
		}
		g := roleGrant{common.Hash(fields["role"].([32]byte)), fields["account"].(common.Address)}
		if _, seen := held[g]; !seen {
			order = append(order, g)
		}
		held[g] = l.Topics[0] == granted.ID
	}
	var holders []roleGrant
	for _, g := range order {
		if held[g] {
			holders = append(holders, g)
		}
	}
	return holders, nil
}

// checkRoleHolders refuses any grant the logs of contract (named
// name, its logs from block from on) show in place that allowed does not
// list, saying why such a holder is refused. The logs must show each allowed
// grant hasRole says is in place: a node that keeps no logs from block from
// would otherwise show no holder at all, and pass.
func checkRoleHolders(client initChain, contractABI abi.ABI, name string, contract common.Address, from uint64, logs []types.Log, allowed []roleGrant, why string) error {
	holders, err := replayRoleHolders(contractABI, logs)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	for _, a := range allowed {
		held, err := hasRole(client, contractABI, contract, a.role, a.account)
		if err != nil {
			return err
		}
		if held && !slices.Contains(holders, a) {
			return fmt.Errorf("%s holds %s on %s, but the node returns no log of the grant from block %d on: init reads who holds a role from the logs, so it needs a node that keeps %s's logs from the block it was deployed in",
				a.account.Hex(), describeRole(a.role), name, from, name)
		}
	}
	for _, g := range holders {
		if !slices.Contains(allowed, g) {
			return fmt.Errorf("%s holds %s on %s: %s", g.account.Hex(), describeRole(g.role), name, why)
		}
	}
	return nil
}

// initVault is a vault init registers: its name, its vault id, its
// address, the asset init registers it with, and the block it was deployed
// in.
type initVault struct {
	name   string
	id     int64
	vault  common.Address
	asset  common.Address
	deploy uint64
}

// checkVaults reads each vault's own record back and refuses one
// bound to anything but the deployment's: it must verify against verifier,
// hold the asset init registers it with, and, by its role logs, have
// EnygmaDvp (dvp) as its one DEFAULT_DVP_ROLE holder and no
// DEFAULT_AUCTION_ROLE holder but address(0). Its DEFAULT_OWNER_ROLE, which
// no Erc20CoinVault function checks, stays with deployer, which deployed it.
// A vault takes these when it is registered and keeps them for good, and
// its roles have no admin, so no one can revoke one.
func checkVaults(client initChain, vaultABI abi.ABI, dvp, verifier, deployer common.Address, vaults ...initVault) error {
	for _, v := range vaults {
		got, err := view[common.Address](client, vaultABI, v.vault, "getVerifierContractAddress")
		if err != nil {
			return err
		}
		if got != verifier {
			return fmt.Errorf("%s (vault id %d) verifies against %s, not the deployment's Verifier %s: a vault keeps the verifier it was registered with, so it settles whatever that one accepts",
				v.name, v.id, got.Hex(), verifier.Hex())
		}
		asset, err := view[common.Address](client, vaultABI, v.vault, "getAssetContractAddress")
		if err != nil {
			return err
		}
		if asset != v.asset {
			return fmt.Errorf("%s (vault id %d) holds the asset %s, not the deployment's %s", v.name, v.id, asset.Hex(), v.asset.Hex())
		}
		logs, err := contractLogs(client, v.vault, v.deploy)
		if err != nil {
			return err
		}
		allowed := []roleGrant{{ownerRole, deployer}, {vaultDvpRole, dvp}, {vaultAuctionRole, common.Address{}}}
		if err := checkRoleHolders(client, vaultABI, fmt.Sprintf("%s (vault id %d)", v.name, v.id), v.vault, v.deploy, logs, allowed,
			"a vault's DEFAULT_AUCTION_ROLE inserts notes into it and marks nullifiers spent without a proof, and no one can revoke a vault's role"); err != nil {
			return err
		}
	}
	return nil
}

// checkNoRelayerOrMint refuses a relayer registered on EnygmaDvp, or
// vault id 0 or 1 flagged mintable: init registers no relayer and flags no
// vault, and both outlive the handover (a relayer locks DvP legs' notes, and
// privateMint adds notes no deposit backs to a mintable vault). logs are
// EnygmaDvp's from the block it was deployed in on; registerRelayer logs
// OwnerCall with its calldata.
func checkNoRelayerOrMint(client initChain, dvpABI abi.ABI, dvp common.Address, logs []types.Log) error {
	ownerCall, register := dvpABI.Events["OwnerCall"], dvpABI.Methods["registerRelayer"]
	var relayers []common.Address
	for _, l := range logs {
		if len(l.Topics) == 0 || l.Topics[0] != ownerCall.ID {
			continue
		}
		out, err := ownerCall.Inputs.NonIndexed().Unpack(l.Data)
		if err != nil {
			return fmt.Errorf("read the OwnerCall log in transaction %s: %w", l.TxHash.Hex(), err)
		}
		data := out[0].([]byte)
		if len(data) < 4 || !bytes.Equal(data[:4], register.ID) {
			continue
		}
		args, err := register.Inputs.Unpack(data[4:])
		if err != nil {
			return fmt.Errorf("read the registerRelayer call in transaction %s: %w", l.TxHash.Hex(), err)
		}
		relayers = append(relayers, args[0].(common.Address))
	}
	for _, r := range relayers {
		authorized, err := view[bool](client, dvpABI, dvp, "authorizedRelayers", r)
		if err != nil {
			return err
		}
		if authorized {
			return fmt.Errorf("%s is a registered relayer on EnygmaDvp: init registers none, and a relayer outlives the handover; deregister it (deregisterRelayer) before the handover, and have governance register the relayers it wants", r.Hex())
		}
	}
	for id := int64(0); id <= 1; id++ {
		mintable, err := view[bool](client, dvpABI, dvp, "mintableVaults", big.NewInt(id))
		if err != nil {
			return err
		}
		if mintable {
			return fmt.Errorf("vault id %d is flagged mintable on EnygmaDvp: init flags no vault, and privateMint adds notes no deposit backs to a mintable vault; clear the flag (setVaultMintable(%d, false)) before the handover", id, id)
		}
	}
	return nil
}

// roleGrants lists each of roles held by each of accounts.
func roleGrants(roles []common.Hash, accounts ...common.Address) []roleGrant {
	var grants []roleGrant
	for _, r := range roles {
		for _, a := range accounts {
			grants = append(grants, roleGrant{r, a})
		}
	}
	return grants
}

// handOverChecked hands the roles over as handOver does,
// between two reads of every role holder the logs show. Before: the roles on
// each holder are held by the deployer and governance alone (and by the
// holder's owners, its owner role), no relayer is registered on EnygmaDvp
// (dvp) and neither vault is flagged mintable. After: by governance alone
// (and the holder's owners). dvp comes first among the holders.
func handOverChecked(client initChain, auth *bind.TransactOpts, governance common.Address, dvp roleHolder, others ...roleHolder) error {
	holders := append([]roleHolder{dvp}, others...)
	both := []common.Hash{ownerRole, adminRole}
	fmt.Println("Reading every role holder back before the handover...")
	for _, h := range holders {
		logs, err := contractLogs(client, h.contract, h.deploy)
		if err != nil {
			return err
		}
		allowed := append(roleGrants(both, auth.From, governance), roleGrants([]common.Hash{ownerRole}, h.owners...)...)
		if err := checkRoleHolders(client, h.abi, h.name, h.contract, h.deploy, logs, allowed,
			"the handover leaves governance in control only if no one else holds a role; revoke it first"); err != nil {
			return fmt.Errorf("refusing the handover: %w", err)
		}
		if h.contract == dvp.contract {
			if err := checkNoRelayerOrMint(client, h.abi, h.contract, logs); err != nil {
				return fmt.Errorf("refusing the handover: %w", err)
			}
		}
	}
	if err := handOver(client, auth, governance, holders...); err != nil {
		return err
	}
	fmt.Println("Reading every role holder back after the handover...")
	for _, h := range holders {
		logs, err := contractLogs(client, h.contract, h.deploy)
		if err != nil {
			return err
		}
		allowed := append(roleGrants(both, governance), roleGrants([]common.Hash{ownerRole}, h.owners...)...)
		if err := checkRoleHolders(client, h.abi, h.name, h.contract, h.deploy, logs, allowed,
			"it holds the role beside governance, which must revoke it"); err != nil {
			return fmt.Errorf("after the handover: %w", err)
		}
	}
	return nil
}
