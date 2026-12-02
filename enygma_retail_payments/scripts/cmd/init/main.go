// cmd/init initializes the retail deployment (see cmd/deploy): registers the
// Payment-family VKs straight on the Verifier, freezes it, registers the
// PrivateMintVerifier if the config turns "private-mint" on, registers both
// vaults (main payment token + USDr) on EnygmaDvp, sets the fixed fees from
// the config's "owner" object, and hands the owner roles to owner.governance
// if the config names one (owner.go). Each step checks the chain first and
// skips a change already made, so a run that stopped part-way can be run
// again, once the node has mined or dropped every transaction it sent.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"strings"

	"enygma_vkslots/vkslots"

	"enygma_localchain/localchain"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"

	"enygma_retail_payments/layout"
)

// InitConfig represents enygmapayment.config.json for the init script.
type InitConfig struct {
	Network struct {
		Host     string `json:"host"`
		Port     string `json:"port"`
		ChainID  string `json:"chain-id"`
		Accounts []struct {
			Address string `json:"address"`
			Private string `json:"private"`
		} `json:"accounts"`
	} `json:"network"`
	Circom struct {
		MetaParameters struct {
			TreeDepth int `json:"tree-depth"`
		} `json:"meta-parameters"`
		Circuits []struct {
			ID       int      `json:"id"`
			Filename string   `json:"filename"`
			Tags     []string `json:"tags"`
		} `json:"circuits"`
	} `json:"circom"`
	Owner initOwnerConfig `json:"owner"`
	// PrivateMint ("private-mint"): register the PrivateMintVerifier cmd/deploy
	// deployed under the same switch. Off when absent.
	PrivateMint bool `json:"private-mint"`
}

// ReceiptData represents deployment receipt information.
type InitReceiptData struct {
	ContractAddress string `json:"contractAddress"`
	BlockNumber     uint64 `json:"blockNumber"`
}

// InitReceipts holds all deployment receipts.
type InitReceipts map[string]InitReceiptData

// VerificationKeyJSON represents the circom-format VK JSON.
type VerificationKeyJSON struct {
	Protocol    string       `json:"protocol"`
	Curve       string       `json:"curve"`
	VkAlpha1    []string     `json:"vk_alpha_1"`
	VkBeta2     [][]string   `json:"vk_beta_2"`
	VkGamma2    [][]string   `json:"vk_gamma_2"`
	VkDelta2    [][]string   `json:"vk_delta_2"`
	VkAlphabeta [][][]string `json:"vk_alphabeta_12"`
	IC          [][]string   `json:"IC"`
}

// G1Point represents a point on the G1 curve.
type G1Point struct {
	X *big.Int `abi:"x"`
	Y *big.Int `abi:"y"`
}

// G2Point represents a point on the G2 curve.
type G2Point struct {
	X [2]*big.Int `abi:"x"`
	Y [2]*big.Int `abi:"y"`
}

// VerifyingKey represents the formatted VK for on-chain submission.
type VerifyingKey struct {
	Alpha1 G1Point   `abi:"alpha1"`
	Beta2  G2Point   `abi:"beta2"`
	Gamma2 G2Point   `abi:"gamma2"`
	Delta2 G2Point   `abi:"delta2"`
	Ic     []G1Point `abi:"ic"`
}

var initProjectRoot string

func init() {
	cwd, err := os.Getwd()
	if err != nil {
		log.Fatal("Failed to get working directory:", err)
	}
	// Walk up until we find enygmapayment.config.json (handles running from scripts/).
	dir := cwd
	for {
		if _, err := os.Stat(filepath.Join(dir, "enygmapayment.config.json")); err == nil {
			initProjectRoot = dir
			return
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	initProjectRoot = cwd
}

func main() {
	if err := initializePayment(); err != nil {
		log.Fatal("Initialization failed:", err)
	}
}

func initializePayment() error {
	config, err := loadInitConfig()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	treeDepth := big.NewInt(int64(config.Circom.MetaParameters.TreeDepth))
	fmt.Printf("Merkle tree depth: %d\n", treeDepth)

	receipts, err := loadReceipts()
	if err != nil {
		return fmt.Errorf("failed to load receipts: %w", err)
	}
	// cmd/deploy deploys a PrivateMintVerifier only under the same switch, so
	// receipts with none cannot be finished: refused before init sends
	// anything.
	if _, deployed := receipts["PrivateMintVerifier"]; config.PrivateMint && !deployed {
		return fmt.Errorf(`the config turns "private-mint" on, but build/receipts.json has no PrivateMintVerifier: run cmd/deploy with it on, or turn it off`)
	}

	vkeys, err := getVerificationKeys(config.Circom.Circuits)
	if err != nil {
		return fmt.Errorf("failed to load verification keys: %w", err)
	}
	fmt.Printf("Loaded %d verification key(s)\n", len(vkeys))
	// Erc20CoinVault and EnygmaDvp name their circuits by slot number, and the
	// Verifier numbers keys in registration order: vk_slots.json pins which
	// circuit, and which key, each slot holds.
	slotKeys := make([]vkslots.Key, len(vkeys))
	named := make([]vkslots.NamedKey, len(vkeys))
	for i, vkey := range vkeys {
		slotKeys[i] = vkey.slotKey()
		named[i] = vkslots.NamedKey{Circuit: config.Circom.Circuits[i].Filename, Key: slotKeys[i]}
	}
	if err := vkslots.CheckFile(filepath.Join(initProjectRoot, "vk_slots.json"), named); err != nil {
		return fmt.Errorf("refusing to register the verification keys: %w", err)
	}

	rpcURL := fmt.Sprintf("http://%s:%s", config.Network.Host, config.Network.Port)
	client, err := dialInitChain(rpcURL)
	if err != nil {
		return fmt.Errorf("failed to connect to Ethereum client: %w", err)
	}
	defer client.Close()

	chainID, ok := new(big.Int).SetString(config.Network.ChainID, 10)
	if !ok {
		return fmt.Errorf("invalid chain ID: %s", config.Network.ChainID)
	}

	auth, err := getInitTransactOpts(config.Network.Accounts[0].Private, chainID)
	if err != nil {
		return fmt.Errorf("failed to create transact opts: %w", err)
	}
	if err := localchain.RefuseDevKeyOffLocal(context.Background(), config.Network.Host, client, auth.From); err != nil {
		return err
	}
	owner, err := config.Owner.settings(auth.From)
	if err != nil {
		return fmt.Errorf("refusing the config's owner settings: %w", err)
	}

	enygmaDvpABI, err := loadContractABI("EnygmaDvp")
	if err != nil {
		return fmt.Errorf("failed to load EnygmaDvp ABI: %w", err)
	}
	verifierABI, err := loadContractABI("Verifier")
	if err != nil {
		return fmt.Errorf("failed to load Verifier ABI: %w", err)
	}
	vaultABI, err := loadContractABI("Erc20CoinVault")
	if err != nil {
		return fmt.Errorf("failed to load Erc20CoinVault ABI: %w", err)
	}

	enygmaDvpAddress := common.HexToAddress(receipts["EnygmaDvp"].ContractAddress)
	verifierAddress := common.HexToAddress(receipts["Verifier"].ContractAddress)
	g16VerifierAddress := common.HexToAddress(receipts["G16Verifier"].ContractAddress)
	fmt.Printf("EnygmaDvp:  %s\n", enygmaDvpAddress.Hex())
	fmt.Printf("Verifier:   %s\n", verifierAddress.Hex())

	if err := requireNothingPending(client, auth.From); err != nil {
		return fmt.Errorf("refusing to start: %w", err)
	}

	dvpHolder := roleHolder{name: "EnygmaDvp", abi: enygmaDvpABI, contract: enygmaDvpAddress, deploy: receipts["EnygmaDvp"].BlockNumber}
	verifierHolder := roleHolder{name: "Verifier", abi: verifierABI, contract: verifierAddress, deploy: receipts["Verifier"].BlockNumber}
	vaults := []initVault{
		{"Erc20CoinVault", 0, common.HexToAddress(receipts["Erc20CoinVault"].ContractAddress), common.HexToAddress(receipts["ERC20"].ContractAddress), receipts["Erc20CoinVault"].BlockNumber},
		{"UsdrCoinVault", 1, common.HexToAddress(receipts["UsdrCoinVault"].ContractAddress), common.HexToAddress(receipts["UsdrERC20"].ContractAddress), receipts["UsdrCoinVault"].BlockNumber},
	}
	if owner.governance != nil {
		if err := requireGovernanceCode(client, *owner.governance); err != nil {
			return fmt.Errorf("refusing the config's owner settings: %w", err)
		}
		// The deployer renounces EnygmaDvp's owner role only in the handover,
		// which comes after every other step.
		owns, err := hasRole(client, enygmaDvpABI, enygmaDvpAddress, ownerRole, auth.From)
		if err != nil {
			return fmt.Errorf("failed to read EnygmaDvp's roles: %w", err)
		}
		if !owns {
			fmt.Println("The deployer no longer holds EnygmaDvp's owner role: an earlier run got to the handover. Finishing it...")
			if err := checkVaults(client, vaultABI, enygmaDvpAddress, verifierAddress, auth.From, vaults...); err != nil {
				return fmt.Errorf("refusing the handover: %w", err)
			}
			return handOverChecked(client, auth, *owner.governance, dvpHolder, verifierHolder)
		}
	}

	// Verifier grants its deployer DEFAULT_OWNER_ROLE at construction, and only
	// that role may call initializeVerifier, once, to store the G16 verifier.
	fmt.Println("Initializing Verifier (groth16 backend)...")
	if err := ensureBackend(client, auth, verifierABI, verifierAddress, g16VerifierAddress); err != nil {
		return fmt.Errorf("failed to initialize Verifier: %w", err)
	}

	fmt.Println("Initializing EnygmaDvp...")
	if err := ensureDvpVerifier(client, auth, enygmaDvpABI, enygmaDvpAddress, verifierAddress); err != nil {
		return fmt.Errorf("failed to initialize EnygmaDvp: %w", err)
	}

	// Register VKs directly on Verifier (bypassing EnygmaDvp): the deployer holds
	// DEFAULT_OWNER_ROLE from Verifier's constructor. Keys only ever get
	// appended: carry on after the ones an earlier run registered, and refuse
	// a Verifier holding any other.
	held, err := vkslots.Resume(storageReader(client, verifierAddress), slotKeys)
	if err == nil {
		held, err = keysToRegister(client, verifierABI, verifierAddress, held, len(vkeys))
	}
	if err != nil {
		return fmt.Errorf("cannot register the verification keys on this Verifier: %w", err)
	}
	for i := held; i < len(vkeys); i++ {
		vkey := vkeys[i]
		fmt.Printf("Registering verification key %d...\n", i+1)
		_, err = callContractMethod(client, auth, verifierABI, verifierAddress, "addVerificationKey", vkey)
		if err != nil {
			return fmt.Errorf("failed to register verification key %d: %w", i, err)
		}
	}
	fmt.Println("Reading the verification keys back from the Verifier...")
	if err := vkslots.ReadBack(storageReader(client, verifierAddress), slotKeys); err != nil {
		return fmt.Errorf("the Verifier does not hold the keys init registered: %w", err)
	}
	if err := checkKeyHashes(client, verifierABI, verifierAddress, slotKeys); err != nil {
		return fmt.Errorf("the Verifier does not report the keys init registered: %w", err)
	}
	// The vaults take the Verifier for good when they are registered below, so
	// its key table is closed first: no slot past the last key, such as the
	// DvpInitiator slot 23 Erc20CoinVault reads, can ever hold one.
	fmt.Println("Freezing the Verifier's keys...")
	if err := ensureFrozen(client, auth, verifierABI, verifierAddress); err != nil {
		return fmt.Errorf("failed to freeze the Verifier: %w", err)
	}

	// A private mint adds a note that no deposit backs, and both vaults
	// registered below take deposits: init registers a mint verifier only
	// when the config asks for one. EnygmaDvp has no getter for it, so a run
	// with the switch on sends this step each time, setting the same address.
	if config.PrivateMint {
		privateMintVerifierAddress := common.HexToAddress(receipts["PrivateMintVerifier"].ContractAddress)
		fmt.Printf("Registering PrivateMintVerifier (%s)...\n", privateMintVerifierAddress.Hex())
		_, err = callContractMethod(client, auth, enygmaDvpABI, enygmaDvpAddress, "registerPrivateMintVerifier", privateMintVerifierAddress)
		if err != nil {
			return fmt.Errorf("failed to register PrivateMintVerifier: %w", err)
		}
	} else {
		fmt.Println("No PrivateMintVerifier registered: private-mint is off in enygmapayment.config.json")
	}

	fmt.Println("Registering Erc20CoinVault...")
	err = ensureVault(client, auth, enygmaDvpABI, enygmaDvpAddress, 0, vaults[0].vault, vaults[0].asset, treeDepth)
	if err != nil {
		return fmt.Errorf("failed to register Erc20CoinVault: %w", err)
	}

	// USDr — a second, independent relayer-fee asset. registerVault assigns
	// vaultId=1 automatically (it's the 2nd vault registered on this
	// EnygmaDvp instance). See EnygmaDvp.paymentWithUsdrFee.
	fmt.Println("Registering UsdrCoinVault...")
	err = ensureVault(client, auth, enygmaDvpABI, enygmaDvpAddress, 1, vaults[1].vault, vaults[1].asset, treeDepth)
	if err != nil {
		return fmt.Errorf("failed to register UsdrCoinVault: %w", err)
	}

	// A vault found registered was bound when it was registered, perhaps to
	// another verifier or auction address: each is read back.
	fmt.Println("Reading the vaults' bindings back...")
	if err := checkVaults(client, vaultABI, enygmaDvpAddress, verifierAddress, auth.From, vaults...); err != nil {
		return fmt.Errorf("refusing the deployment: %w", err)
	}

	// usdrTokenId defaults to 0 — the same fixed convention value every other
	// circuit in this codebase uses (see EnygmaDvp.sol's usdrTokenId doc
	// comment). The step names the intent; it sends nothing while the value
	// is already 0.
	fmt.Println("Setting usdrTokenId = 0...")
	err = ensureValue(client, auth, enygmaDvpABI, enygmaDvpAddress, "usdrTokenId", "setUsdrTokenId", big.NewInt(0))
	if err != nil {
		return fmt.Errorf("failed to set usdrTokenId: %w", err)
	}

	// paymentWithUsdrFee only accepts its USDr leg against the pinned vault; the
	// UsdrCoinVault registered above is vaultId 1. Without this the relayer's
	// USDr fee route reverts InvalidUsdrVault.
	fmt.Println("Pinning the USDr fee vault (vaultId 1)...")
	err = ensureUsdrVault(client, auth, enygmaDvpABI, enygmaDvpAddress, big.NewInt(1))
	if err != nil {
		return fmt.Errorf("failed to set the USDr fee vault: %w", err)
	}

	// The fixed fees the relayer-fee and USDr-fee calls check every proof's
	// fee against. A relayer whose RELAYER_MIN_FEE is above one relays none of
	// the calls that pay it.
	fmt.Printf("Setting the relayer fixed fee to %s...\n", owner.relayerFixedFee)
	if err := ensureValue(client, auth, enygmaDvpABI, enygmaDvpAddress, "relayerFixedFeeAmount", "setRelayerFixedFee", owner.relayerFixedFee); err != nil {
		return fmt.Errorf("failed to set the relayer fixed fee: %w", err)
	}
	fmt.Printf("Setting the USDr fixed fee to %s...\n", owner.usdrFixedFee)
	if err := ensureValue(client, auth, enygmaDvpABI, enygmaDvpAddress, "usdrFixedFeeAmount", "setUsdrFixedFee", owner.usdrFixedFee); err != nil {
		return fmt.Errorf("failed to set the USDr fixed fee: %w", err)
	}

	if owner.governance == nil {
		fmt.Println("The config names no owner.governance: the deployer keeps EnygmaDvp's and the Verifier's roles.")
	} else if err := handOverChecked(client, auth, *owner.governance, dvpHolder, verifierHolder); err != nil {
		return err
	}

	fmt.Println("EnygmaDvp initialized for retail payments.")
	return nil
}

// loadInitConfig reads enygmapayment.config.json and refuses a tree-depth
// other than the one the circuits are compiled at (layout.MerkleTreeDepth):
// both vaults are registered at the configured depth, and a vault at another
// depth takes deposits no proof can spend.
func loadInitConfig() (*InitConfig, error) {
	configPath := filepath.Join(initProjectRoot, "enygmapayment.config.json")
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, err
	}
	var config InitConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	if depth := config.Circom.MetaParameters.TreeDepth; depth != layout.MerkleTreeDepth {
		return nil, fmt.Errorf("%s sets tree-depth %d, but the circuits are compiled at depth %d (layout.MerkleTreeDepth): a vault registered at depth %d would take deposits that no proof can spend",
			configPath, depth, layout.MerkleTreeDepth, depth)
	}
	return &config, nil
}

func loadReceipts() (InitReceipts, error) {
	receiptsPath := filepath.Join(initProjectRoot, "build", "receipts.json")
	data, err := os.ReadFile(receiptsPath)
	if err != nil {
		return nil, err
	}
	var receipts InitReceipts
	return receipts, json.Unmarshal(data, &receipts)
}

// loadContractABI reads from contracts/abis/<name>.json (flat layout).
func loadContractABI(contractName string) (abi.ABI, error) {
	artifactPath := filepath.Join(initProjectRoot, "contracts", "abis", contractName+".json")
	data, err := os.ReadFile(artifactPath)
	if err != nil {
		return abi.ABI{}, err
	}
	var artifact struct {
		ABI json.RawMessage `json:"abi"`
	}
	if err := json.Unmarshal(data, &artifact); err != nil {
		return abi.ABI{}, err
	}
	return abi.JSON(strings.NewReader(string(artifact.ABI)))
}

func getInitTransactOpts(privateKeyHex string, chainID *big.Int) (*bind.TransactOpts, error) {
	privateKeyHex = strings.TrimPrefix(privateKeyHex, "0x")
	privateKey, err := crypto.HexToECDSA(privateKeyHex)
	if err != nil {
		return nil, err
	}
	return bind.NewKeyedTransactorWithChainID(privateKey, chainID)
}

func getVerificationKeys(circuits []struct {
	ID       int      `json:"id"`
	Filename string   `json:"filename"`
	Tags     []string `json:"tags"`
}) ([]VerifyingKey, error) {
	var vkeys []VerifyingKey
	for _, circuit := range circuits {
		filePath := filepath.Join(initProjectRoot, "build", circuit.Filename+".json")
		fmt.Println("Loading VK from:", filePath)
		data, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("read VK file %s: %w", filePath, err)
		}
		var vkJSON VerificationKeyJSON
		if err := json.Unmarshal(data, &vkJSON); err != nil {
			return nil, fmt.Errorf("parse VK JSON %s: %w", filePath, err)
		}
		vkeys = append(vkeys, formatVKey(vkJSON))
	}
	return vkeys, nil
}

func formatVKey(vkey VerificationKeyJSON) VerifyingKey {
	var ic []G1Point
	for _, point := range vkey.IC {
		x, _ := new(big.Int).SetString(point[0], 10)
		y, _ := new(big.Int).SetString(point[1], 10)
		ic = append(ic, G1Point{X: x, Y: y})
	}
	alpha1X, _ := new(big.Int).SetString(vkey.VkAlpha1[0], 10)
	alpha1Y, _ := new(big.Int).SetString(vkey.VkAlpha1[1], 10)
	beta2X0, _ := new(big.Int).SetString(vkey.VkBeta2[0][0], 10)
	beta2X1, _ := new(big.Int).SetString(vkey.VkBeta2[0][1], 10)
	beta2Y0, _ := new(big.Int).SetString(vkey.VkBeta2[1][0], 10)
	beta2Y1, _ := new(big.Int).SetString(vkey.VkBeta2[1][1], 10)
	gamma2X0, _ := new(big.Int).SetString(vkey.VkGamma2[0][0], 10)
	gamma2X1, _ := new(big.Int).SetString(vkey.VkGamma2[0][1], 10)
	gamma2Y0, _ := new(big.Int).SetString(vkey.VkGamma2[1][0], 10)
	gamma2Y1, _ := new(big.Int).SetString(vkey.VkGamma2[1][1], 10)
	delta2X0, _ := new(big.Int).SetString(vkey.VkDelta2[0][0], 10)
	delta2X1, _ := new(big.Int).SetString(vkey.VkDelta2[0][1], 10)
	delta2Y0, _ := new(big.Int).SetString(vkey.VkDelta2[1][0], 10)
	delta2Y1, _ := new(big.Int).SetString(vkey.VkDelta2[1][1], 10)

	return VerifyingKey{
		Alpha1: G1Point{X: alpha1X, Y: alpha1Y},
		Beta2:  G2Point{X: [2]*big.Int{beta2X0, beta2X1}, Y: [2]*big.Int{beta2Y0, beta2Y1}},
		Gamma2: G2Point{X: [2]*big.Int{gamma2X0, gamma2X1}, Y: [2]*big.Int{gamma2Y0, gamma2Y1}},
		Delta2: G2Point{X: [2]*big.Int{delta2X0, delta2X1}, Y: [2]*big.Int{delta2Y0, delta2Y1}},
		Ic:     ic,
	}
}

func callContractMethod(client initChain, auth *bind.TransactOpts, contractABI abi.ABI, contractAddress common.Address, method string, args ...interface{}) (common.Hash, error) {
	contract := bind.NewBoundContract(contractAddress, contractABI, client, client, client)
	tx, err := contract.Transact(auth, method, args...)
	if err != nil {
		return common.Hash{}, fmt.Errorf("call %s: %w", method, err)
	}
	receipt, err := bind.WaitMined(context.Background(), client, tx)
	if err != nil {
		return common.Hash{}, fmt.Errorf("wait mined %s: %w", method, err)
	}
	if receipt.Status == 0 {
		return common.Hash{}, fmt.Errorf("transaction %s reverted", method)
	}
	return tx.Hash(), nil
}

// slotKey returns vk as the Verifier stores it, for vkslots' checks.
func (vk VerifyingKey) slotKey() vkslots.Key {
	k := vkslots.Key{
		Alpha1: [2]*big.Int{vk.Alpha1.X, vk.Alpha1.Y},
		Beta2:  [4]*big.Int{vk.Beta2.X[0], vk.Beta2.X[1], vk.Beta2.Y[0], vk.Beta2.Y[1]},
		Gamma2: [4]*big.Int{vk.Gamma2.X[0], vk.Gamma2.X[1], vk.Gamma2.Y[0], vk.Gamma2.Y[1]},
		Delta2: [4]*big.Int{vk.Delta2.X[0], vk.Delta2.X[1], vk.Delta2.Y[0], vk.Delta2.Y[1]},
	}
	for _, p := range vk.Ic {
		k.IC = append(k.IC, [2]*big.Int{p.X, p.Y})
	}
	return k
}

// storageReader reads addr's storage at the latest block.
func storageReader(client initChain, addr common.Address) vkslots.StorageReader {
	return func(slot *big.Int) (*big.Int, error) {
		word, err := client.StorageAt(context.Background(), addr, common.BigToHash(slot), nil)
		if err != nil {
			return nil, err
		}
		return new(big.Int).SetBytes(word), nil
	}
}

// dialInitChain connects to the node at url. The tests replace it.
var dialInitChain = func(url string) (initChain, error) { return ethclient.Dial(url) }
