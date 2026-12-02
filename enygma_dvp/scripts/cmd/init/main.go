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

	"enygma_vkslots/keygate"
	"enygma_vkslots/vkslots"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"

	"enygma_dvp/layout"
)

// Config represents the enygmadvp.config.json structure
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
}

// ReceiptData represents deployment receipt information
type InitReceiptData struct {
	ContractAddress string `json:"contractAddress"`
	TransactionHash string `json:"transactionHash"`
	BlockNumber     uint64 `json:"blockNumber"`
	GasUsed         uint64 `json:"gasUsed"`
}

// InitReceipts holds all deployment receipts
type InitReceipts map[string]InitReceiptData

// VerificationKeyJSON represents the JSON structure of a verification key file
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

// G1Point represents a point on the G1 curve (field names must match Solidity struct)
type G1Point struct {
	X *big.Int `abi:"x"`
	Y *big.Int `abi:"y"`
}

// G2Point represents a point on the G2 curve (field names must match Solidity struct)
type G2Point struct {
	X [2]*big.Int `abi:"x"`
	Y [2]*big.Int `abi:"y"`
}

// VerifyingKey represents the formatted verification key for the contract
type VerifyingKey struct {
	Alpha1 G1Point   `abi:"alpha1"`
	Beta2  G2Point   `abi:"beta2"`
	Gamma2 G2Point   `abi:"gamma2"`
	Delta2 G2Point   `abi:"delta2"`
	Ic     []G1Point `abi:"ic"`
}

var (
	initProjectRoot string
	// repoRoot is the repository, the parent of the project root init() finds.
	repoRoot string
)

// sealedCircuits are the config's circuits whose keys a setup ceremony seals:
// Payment (enygma_retail_payments') and DvP's own two. Off a local
// development chain, gnark_circuits' export_vk_init -sealed-only exports
// these from the verified keys and gives every other slot its unprovable
// placeholder, and vk_slots.json must pin each one's vkHash.
var sealedCircuits = []string{"Payment", "DvPInitiator", "DvPDestination"}

func init() {
	defer func() { repoRoot = filepath.Dir(initProjectRoot) }()
	cwd, err := os.Getwd()
	if err != nil {
		log.Fatal("Failed to get working directory:", err)
	}
	dir := cwd
	for {
		if _, err := os.Stat(filepath.Join(dir, "enygmadvp.config.json")); err == nil {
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
	if err := initializeDvp(); err != nil {
		log.Fatal("Initialization failed:", err)
	}
}

// dvpInitializer holds the state every initializeDvp phase below needs —
// the chain connection, signer, contract ABI/address and deployment
// receipts — so each phase can be its own short method instead of one long
// function threading the same half-dozen values through by hand.
type dvpInitializer struct {
	client           *ethclient.Client
	auth             *bind.TransactOpts
	enygmaDvpABI     abi.ABI
	enygmaDvpAddress common.Address
	receipts         InitReceipts
	treeDepth        *big.Int
}

func initializeDvp() error {
	// Load config
	config, err := loadInitConfig()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	treeDepth := big.NewInt(int64(config.Circom.MetaParameters.TreeDepth))
	fmt.Printf("Merkle Tree depth: %d.\n", treeDepth)

	// Load receipts
	receipts, err := loadReceipts()
	if err != nil {
		return fmt.Errorf("failed to load receipts: %w", err)
	}

	// Load verification keys
	vkeys, err := getVerificationKeys(filepath.Join(initProjectRoot, "build"), config.Circom.Circuits)
	if err != nil {
		return fmt.Errorf("failed to load verification keys: %w", err)
	}
	fmt.Printf("Loaded %d verification keys\n", len(vkeys))
	// The vaults, EnygmaDvp and EnygmaAuction name their circuits by slot number, and the Verifier numbers keys in
	// registration order: vk_slots.json pins which circuit each slot holds.
	manifest := filepath.Join(initProjectRoot, "vk_slots.json")
	slotKeys, named := slotKeysOf(vkeys, config.Circom.Circuits)
	if err := vkslots.CheckFile(manifest, named); err != nil {
		return fmt.Errorf("refusing to register the verification keys: %w", err)
	}

	// Connect to Ethereum client
	rpcURL := fmt.Sprintf("http://%s:%s", config.Network.Host, config.Network.Port)
	client, err := ethclient.Dial(rpcURL)
	if err != nil {
		return fmt.Errorf("failed to connect to Ethereum client: %w", err)
	}
	defer client.Close()

	// Get chain ID
	chainID, ok := new(big.Int).SetString(config.Network.ChainID, 10)
	if !ok {
		return fmt.Errorf("invalid chain ID: %s", config.Network.ChainID)
	}

	// Set up owner transact opts
	auth, err := getInitTransactOpts(config.Network.Accounts[0].Private, chainID)
	if err != nil {
		return fmt.Errorf("failed to create transact opts: %w", err)
	}

	// Load EnygmaDvp contract ABI
	enygmaDvpABI, err := loadContractABI("core/contracts/EnygmaDvp.sol/EnygmaDvp")
	if err != nil {
		return fmt.Errorf("failed to load EnygmaDvp ABI: %w", err)
	}

	// Off a local development chain, register only the keys the production
	// key check verified (and placeholders), each sealed one pinned by its
	// vkHash.
	vkDir, err := keygate.VerifiedKeys(repoRoot, "enygma_dvp", "export_vk_init", config.Network.Host,
		func() (*big.Int, error) { return client.ChainID(context.Background()) })
	if err != nil {
		return err
	}
	if vkDir != "" {
		defer func() { _ = os.RemoveAll(vkDir) }()
		if vkeys, err = getVerificationKeys(vkDir, config.Circom.Circuits); err != nil {
			return fmt.Errorf("failed to load the verified verification keys: %w", err)
		}
		slotKeys, named = slotKeysOf(vkeys, config.Circom.Circuits)
		if err := vkslots.CheckProductionFile(manifest, named, sealedCircuits); err != nil {
			return fmt.Errorf("refusing to register the verified verification keys: %w", err)
		}
	}

	d := &dvpInitializer{
		client:           client,
		auth:             auth,
		enygmaDvpABI:     enygmaDvpABI,
		enygmaDvpAddress: common.HexToAddress(receipts["EnygmaDvp"].ContractAddress),
		receipts:         receipts,
		treeDepth:        treeDepth,
	}

	if err := d.initVerifierAndDvp(receipts); err != nil {
		return err
	}
	if err := d.registerVerificationKeys(vkeys); err != nil {
		return err
	}
	fmt.Println("Reading the verification keys back from the Verifier...")
	if err := vkslots.ReadBack(storageReader(client, common.HexToAddress(receipts["Verifier"].ContractAddress)), slotKeys); err != nil {
		return fmt.Errorf("the Verifier does not hold the keys init registered: %w", err)
	}
	if err := d.registerPrivateMintVerifier(); err != nil {
		return err
	}
	if err := d.registerVaults(); err != nil {
		return err
	}
	if err := d.registerAssetGroups(); err != nil {
		return err
	}
	if err := d.registerGroupPairs(); err != nil {
		return err
	}
	if err := d.addVaultsToGroups(); err != nil {
		return err
	}
	if err := d.addEnygmaToVault(); err != nil {
		return err
	}
	if err := d.registerRelayerIfConfigured(config.Network.Accounts); err != nil {
		return err
	}

	fmt.Println("EnygmaDvp has been initialized.")
	return nil
}

// initVerifierAndDvp initializes the Verifier with the G16 verifier address,
// grants EnygmaDvp the role it needs to register VKs on the Verifier, and
// initializes EnygmaDvp itself.
func (d *dvpInitializer) initVerifierAndDvp(receipts InitReceipts) error {
	verifierAddress := common.HexToAddress(receipts["Verifier"].ContractAddress)
	g16VerifierAddress := common.HexToAddress(receipts["G16Verifier"].ContractAddress)
	fmt.Printf("Verifier Address: %s\n", verifierAddress.Hex())

	// DVP-1 fix: Verifier is now initialized directly by the deployer rather than
	// indirectly through EnygmaDvp.initializeDvp. This closes the front-running
	// window that existed when initializeVerifier was world-callable between Verifier
	// deployment and the first initializeDvp call.
	verifierABI, err := loadContractABI("core/contracts/Verifier.sol/Verifier")
	if err != nil {
		return fmt.Errorf("failed to load Verifier ABI: %w", err)
	}

	fmt.Println("Initializing Verifier with G16 verifier address...")
	_, err = callContractMethod(d.client, d.auth, verifierABI, verifierAddress, "initializeVerifier", g16VerifierAddress)
	if err != nil {
		return fmt.Errorf("failed to initialize Verifier: %w", err)
	}

	// DVP-1 fix: Grant DEFAULT_OWNER_ROLE on Verifier to EnygmaDvp so it can
	// register verification keys via Verifier.addVerificationKey.
	// DEFAULT_OWNER_ROLE = keccak256(abi.encodePacked("ownerRole"))
	dvpOwnerRole := crypto.Keccak256Hash([]byte("ownerRole"))
	fmt.Println("Granting DEFAULT_OWNER_ROLE on Verifier to EnygmaDvp...")
	_, err = callContractMethod(d.client, d.auth, verifierABI, verifierAddress, "grantRole", dvpOwnerRole, d.enygmaDvpAddress)
	if err != nil {
		return fmt.Errorf("failed to grant Verifier owner role to EnygmaDvp: %w", err)
	}

	// Initialize EnygmaDvp
	fmt.Println("initializing EnygmaDvp smart contract...")
	_, err = callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "initializeDvp", verifierAddress)
	if err != nil {
		return fmt.Errorf("failed to initialize EnygmaDvp: %w", err)
	}
	return nil
}

// registerVerificationKeys registers each circuit's VK with EnygmaDvp, in order.
func (d *dvpInitializer) registerVerificationKeys(vkeys []VerifyingKey) error {
	for i, vkey := range vkeys {
		fmt.Printf("registering VerificationKey no %d\n", i)
		_, err := callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "registerNewVerificationKey", vkey)
		if err != nil {
			return fmt.Errorf("failed to register verification key %d: %w", i, err)
		}
	}
	return nil
}

func (d *dvpInitializer) registerPrivateMintVerifier() error {
	fmt.Println("Registering PrivateMintVerifier...")
	privateMintVerifierAddress := common.HexToAddress(d.receipts["PrivateMintVerifier"].ContractAddress)
	fmt.Printf("PrivateMintVerifier Address: %s\n", privateMintVerifierAddress.Hex())

	_, err := callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "registerPrivateMintVerifier", privateMintVerifierAddress)
	if err != nil {
		return fmt.Errorf("failed to register PrivateMintVerifier: %w", err)
	}
	fmt.Println("... Registered PrivateMintVerifier")
	return nil
}

// registerVaults registers the Erc20/Erc721/Erc1155/EnygmaErc20 coin vaults:
// the first three at the configured tree depth, EnygmaErc20CoinVault at
// layout.EnygmaErc20CoinVaultTreeDepth.
func (d *dvpInitializer) registerVaults() error {
	fmt.Println("Registering CoinVaults to EnygmaDvp smart contract address.")

	// Erc20CoinVault
	_, err := callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "registerVault",
		common.HexToAddress(d.receipts["Erc20CoinVault"].ContractAddress),
		common.HexToAddress(d.receipts["ERC20"].ContractAddress),
		big.NewInt(1),
		d.treeDepth,
	)
	if err != nil {
		return fmt.Errorf("failed to register Erc20CoinVault: %w", err)
	}
	fmt.Println("... Registered Erc20CoinVault")

	// Erc721CoinVault
	_, err = callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "registerVault",
		common.HexToAddress(d.receipts["Erc721CoinVault"].ContractAddress),
		common.HexToAddress(d.receipts["ERC721"].ContractAddress),
		big.NewInt(1),
		d.treeDepth,
	)
	if err != nil {
		return fmt.Errorf("failed to register Erc721CoinVault: %w", err)
	}
	fmt.Println("... Registered Erc721CoinVault")

	// Erc1155CoinVault
	_, err = callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "registerVault",
		common.HexToAddress(d.receipts["Erc1155CoinVault"].ContractAddress),
		common.HexToAddress(d.receipts["ERC1155"].ContractAddress),
		big.NewInt(2),
		d.treeDepth,
	)
	if err != nil {
		return fmt.Errorf("failed to register Erc1155CoinVault: %w", err)
	}
	fmt.Println("... Registered Erc1155CoinVault")

	// EnygmaErc20CoinVault, at its own depth: no proof spends from its tree,
	// and each of Enygma's depositThroughEnygma calls pays for every level
	// of it (layout.EnygmaErc20CoinVaultTreeDepth).
	_, err = callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "registerVault",
		common.HexToAddress(d.receipts["EnygmaErc20CoinVault"].ContractAddress),
		common.HexToAddress(d.receipts["ERC20"].ContractAddress),
		big.NewInt(1),
		big.NewInt(layout.EnygmaErc20CoinVaultTreeDepth),
	)
	if err != nil {
		return fmt.Errorf("failed to register EnygmaErc20CoinVault: %w", err)
	}
	fmt.Println("... Registered EnygmaErc20CoinVault")
	return nil
}

// registerAssetGroups registers the Fungible/NonFungible asset groups.
func (d *dvpInitializer) registerAssetGroups() error {
	fmt.Println("Registering AssetGroups to EnygmaDvp smart contract.")

	// FungibleAssetGroup
	_, err := callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "registerAssetGroup",
		common.HexToAddress(d.receipts["FungibleAssetGroup"].ContractAddress),
		"Fungibles",
		true,
		d.treeDepth,
	)
	if err != nil {
		return fmt.Errorf("failed to register FungibleAssetGroup: %w", err)
	}
	fmt.Println("... Registered FungibleAssetGroup")

	// NonFungibleAssetGroup
	_, err = callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "registerAssetGroup",
		common.HexToAddress(d.receipts["NonFungibleAssetGroup"].ContractAddress),
		"NonFungibles",
		false,
		d.treeDepth,
	)
	if err != nil {
		return fmt.Errorf("failed to register NonFungibleAssetGroup: %w", err)
	}
	fmt.Println("... Registered NonFungibleAssetGroup")
	return nil
}

// registerGroupPairs registers the valid exchange and swap group pairs.
func (d *dvpInitializer) registerGroupPairs() error {
	fmt.Println("Registering Fungible-Fungible groupPair to valid exchange groupPairs.")
	_, err := callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "registerExchangeGroupPair",
		big.NewInt(0),
		big.NewInt(0),
	)
	if err != nil {
		return fmt.Errorf("failed to register exchange group pair: %w", err)
	}

	fmt.Println("Registering Fungible-nonFungible groupPair to valid swap groupPairs.")
	_, err = callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "registerSwapGroupPair",
		big.NewInt(0),
		big.NewInt(1),
	)
	if err != nil {
		return fmt.Errorf("failed to register swap group pair: %w", err)
	}
	_, err = callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "registerVaultSwapPair",
		big.NewInt(0),
		big.NewInt(1),
	)
	if err != nil {
		return fmt.Errorf("failed to register ERC20/ERC721 swap vault pair: %w", err)
	}
	return nil
}

// addVaultsToGroups adds each registered vault to its asset group.
func (d *dvpInitializer) addVaultsToGroups() error {
	fmt.Println("Registering Erc20 vaultId in Fungibles assetGroup")
	_, err := callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "addVaultToGroup",
		big.NewInt(0),
		big.NewInt(0),
	)
	if err != nil {
		return fmt.Errorf("failed to add vault to group: %w", err)
	}

	fmt.Println("Registering Erc721 vaultId in NonFungibles assetGroup")
	_, err = callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "addVaultToGroup",
		big.NewInt(1),
		big.NewInt(1),
	)
	if err != nil {
		return fmt.Errorf("failed to add vault to group: %w", err)
	}

	fmt.Println("Registering Enygma ERC20 vaultId in Fungibles assetGroup")
	_, err = callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "addVaultToGroup",
		big.NewInt(3),
		big.NewInt(0),
	)
	if err != nil {
		return fmt.Errorf("failed to add vault to group: %w", err)
	}
	return nil
}

// addEnygmaToVault points EnygmaErc20CoinVault at the Enygma (institutional
// payments) contract address.
func (d *dvpInitializer) addEnygmaToVault() error {
	enygmaVaultABI, err := loadContractABI("core/contracts/vaults/EnygmaErc20CoinVault.sol/EnygmaErc20CoinVault")
	if err != nil {
		return fmt.Errorf("failed to load EnygmaErc20CoinVault ABI: %w", err)
	}

	enygmaVaultAddress := common.HexToAddress(d.receipts["EnygmaErc20CoinVault"].ContractAddress)
	enygmaAddress := EnygmaAddress()

	_, err = callContractMethod(d.client, d.auth, enygmaVaultABI, enygmaVaultAddress, "addEnygma", enygmaAddress)
	if err != nil {
		return fmt.Errorf("failed to add Enygma to vault: %w", err)
	}
	fmt.Println("enygma was added into EnygmaErc20CoinVault")
	return nil
}

// registerRelayerIfConfigured registers the relayer account (accounts[2] —
// same address every relayer in this repo is started with, e.g.
// RELAYER_PRIVATE_KEY in relayer/README examples and
// test/10_v2_dvp_relayer_test.go's prerequisites) as an authorized EnygmaDvp
// relayer. swap()/exchange() are gated by the onlyRelayer modifier
// (authorizedRelayers[msg.sender]); without this, TestDvP_SwapViaRelayer and
// TestDvP_ExchangeViaRelayer fail with "caller is not an authorized relayer" on
// any fresh deployment until someone calls this manually.
func (d *dvpInitializer) registerRelayerIfConfigured(accounts []struct {
	Address string `json:"address"`
	Private string `json:"private"`
}) error {
	if len(accounts) <= 2 {
		return nil
	}
	relayerAddress := common.HexToAddress(accounts[2].Address)
	fmt.Printf("Registering relayer account %s...\n", relayerAddress.Hex())
	_, err := callContractMethod(d.client, d.auth, d.enygmaDvpABI, d.enygmaDvpAddress, "registerRelayer", relayerAddress)
	if err != nil {
		return fmt.Errorf("failed to register relayer: %w", err)
	}
	fmt.Println("... Registered relayer")
	return nil
}

// loadInitConfig reads enygmadvp.config.json and refuses a tree-depth other
// than the one the circuits are compiled at (layout.MerkleTreeDepth): every
// vault a proof spends from is registered at the configured depth, and a
// vault at another depth takes deposits no proof can spend.
func loadInitConfig() (*InitConfig, error) {
	configPath := filepath.Join(initProjectRoot, "enygmadvp.config.json")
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
	if err := json.Unmarshal(data, &receipts); err != nil {
		return nil, err
	}

	return receipts, nil
}

func loadContractABI(contractPath string) (abi.ABI, error) {
	artifactPath := filepath.Join(initProjectRoot, "artifacts", "contracts", contractPath+".json")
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

	parsedABI, err := abi.JSON(strings.NewReader(string(artifact.ABI)))
	if err != nil {
		return abi.ABI{}, err
	}

	return parsedABI, nil
}

func getInitTransactOpts(privateKeyHex string, chainID *big.Int) (*bind.TransactOpts, error) {
	privateKeyHex = strings.TrimPrefix(privateKeyHex, "0x")
	privateKey, err := crypto.HexToECDSA(privateKeyHex)
	if err != nil {
		return nil, err
	}

	auth, err := bind.NewKeyedTransactorWithChainID(privateKey, chainID)
	if err != nil {
		return nil, err
	}

	return auth, nil
}

// initCircuits are the config's circuits, whose keys init registers in order.
type initCircuits = []struct {
	ID       int      `json:"id"`
	Filename string   `json:"filename"`
	Tags     []string `json:"tags"`
}

// slotKeysOf returns vkeys as the Verifier stores them, and each named for
// its circuit: vkeys[i] is circuits[i]'s.
func slotKeysOf(vkeys []VerifyingKey, circuits initCircuits) ([]vkslots.Key, []vkslots.NamedKey) {
	slotKeys := make([]vkslots.Key, len(vkeys))
	named := make([]vkslots.NamedKey, len(vkeys))
	for i, vkey := range vkeys {
		slotKeys[i] = vkey.slotKey()
		named[i] = vkslots.NamedKey{Circuit: circuits[i].Filename, Key: slotKeys[i]}
	}
	return slotKeys, named
}

// getVerificationKeys reads each circuit's VK JSON, <dir>/<circuit>.json.
func getVerificationKeys(dir string, circuits initCircuits) ([]VerifyingKey, error) {
	var verificationKeys []VerifyingKey

	for _, circuit := range circuits {
		filePath := filepath.Join(dir, circuit.Filename+".json")
		fmt.Println(filePath)

		data, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("failed to read verification key file %s: %w", filePath, err)
		}

		var vkJSON VerificationKeyJSON
		if err := json.Unmarshal(data, &vkJSON); err != nil {
			return nil, fmt.Errorf("failed to parse verification key JSON %s: %w", filePath, err)
		}

		vk := formatVKey(vkJSON)
		verificationKeys = append(verificationKeys, vk)
	}

	return verificationKeys, nil
}

func mustParseBigInt(s, field string) *big.Int {
	v, ok := new(big.Int).SetString(s, 10)
	if !ok {
		panic(fmt.Sprintf("formatVKey: invalid decimal integer for %s: %q", field, s))
	}
	return v
}

func formatVKey(vkey VerificationKeyJSON) VerifyingKey {
	var ic []G1Point
	for i, point := range vkey.IC {
		x := mustParseBigInt(point[0], fmt.Sprintf("IC[%d].X", i))
		y := mustParseBigInt(point[1], fmt.Sprintf("IC[%d].Y", i))
		ic = append(ic, G1Point{X: x, Y: y})
	}

	alpha1X := mustParseBigInt(vkey.VkAlpha1[0], "VkAlpha1.X")
	alpha1Y := mustParseBigInt(vkey.VkAlpha1[1], "VkAlpha1.Y")

	beta2X0 := mustParseBigInt(vkey.VkBeta2[0][0], "VkBeta2[0][0]")
	beta2X1 := mustParseBigInt(vkey.VkBeta2[0][1], "VkBeta2[0][1]")
	beta2Y0 := mustParseBigInt(vkey.VkBeta2[1][0], "VkBeta2[1][0]")
	beta2Y1 := mustParseBigInt(vkey.VkBeta2[1][1], "VkBeta2[1][1]")

	gamma2X0 := mustParseBigInt(vkey.VkGamma2[0][0], "VkGamma2[0][0]")
	gamma2X1 := mustParseBigInt(vkey.VkGamma2[0][1], "VkGamma2[0][1]")
	gamma2Y0 := mustParseBigInt(vkey.VkGamma2[1][0], "VkGamma2[1][0]")
	gamma2Y1 := mustParseBigInt(vkey.VkGamma2[1][1], "VkGamma2[1][1]")

	delta2X0 := mustParseBigInt(vkey.VkDelta2[0][0], "VkDelta2[0][0]")
	delta2X1 := mustParseBigInt(vkey.VkDelta2[0][1], "VkDelta2[0][1]")
	delta2Y0 := mustParseBigInt(vkey.VkDelta2[1][0], "VkDelta2[1][0]")
	delta2Y1 := mustParseBigInt(vkey.VkDelta2[1][1], "VkDelta2[1][1]")

	// VkBeta2[0][0] = A1 (imaginary), VkBeta2[0][1] = A0 (real).
	// EIP-197 / GenericGroth16Verifier expects x[0]=imaginary, x[1]=real,
	// so use [beta2X0, beta2X1] = [imaginary, real] order.
	return VerifyingKey{
		Alpha1: G1Point{X: alpha1X, Y: alpha1Y},
		Beta2: G2Point{
			X: [2]*big.Int{beta2X0, beta2X1},
			Y: [2]*big.Int{beta2Y0, beta2Y1},
		},
		Gamma2: G2Point{
			X: [2]*big.Int{gamma2X0, gamma2X1},
			Y: [2]*big.Int{gamma2Y0, gamma2Y1},
		},
		Delta2: G2Point{
			X: [2]*big.Int{delta2X0, delta2X1},
			Y: [2]*big.Int{delta2Y0, delta2Y1},
		},
		Ic: ic,
	}
}

func callContractMethod(client *ethclient.Client, auth *bind.TransactOpts, contractABI abi.ABI, contractAddress common.Address, method string, args ...interface{}) (common.Hash, error) {
	contract := bind.NewBoundContract(contractAddress, contractABI, client, client, client)

	tx, err := contract.Transact(auth, method, args...)
	if err != nil {
		return common.Hash{}, fmt.Errorf("failed to call %s: %w", method, err)
	}

	receipt, err := bind.WaitMined(context.Background(), client, tx)
	if err != nil {
		return common.Hash{}, fmt.Errorf("failed to wait for %s: %w", method, err)
	}

	if receipt.Status == 0 {
		return common.Hash{}, fmt.Errorf("transaction %s failed", method)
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
func storageReader(client *ethclient.Client, addr common.Address) vkslots.StorageReader {
	return func(slot *big.Int) (*big.Int, error) {
		word, err := client.StorageAt(context.Background(), addr, common.BigToHash(slot), nil)
		if err != nil {
			return nil, err
		}
		return new(big.Int).SetBytes(word), nil
	}
}
