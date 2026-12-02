// cmd/init_payment — self-contained initializer for the dedicated Payment
// deployment (see cmd/deploy_payment). Registers the 5 Payment-family VKs
// (Payment/Payment2in/PaymentFee/PaymentRelayerFeePublic/UsdrFee), freezes
// the Verifier, registers the PrivateMintVerifier if the config turns
// "private-mint" on, registers both vaults (main payment token + USDr) on
// the freshly deployed EnygmaDvp, sets the fixed fees from the config's
// "owner" object, and hands the owner roles to owner.governance if the
// config names one (owner.go). Each step checks the chain first and skips a
// change already made, so a run that stopped part-way can be run again, once
// the node has mined or dropped every transaction it sent.
//
// Deliberately does not share cmd/init's helpers (own package main, own
// copies of the VK-parsing types/functions) — same convention as
// cmd/deploy_payment.
//
// Build & run (from enygma_dvp/, after cmd/deploy_payment and
// `go run ./gnark_circuits/cmd/export_vk_payment ./build`), in a private
// build directory:
//
//	bin=$(mktemp -d)
//	CC=/usr/bin/clang go build -C scripts -o "$bin/init_payment" ./cmd/init_payment
//	"$bin/init_payment"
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

	"enygma_dvp/layout"
)

type initPaymentConfig struct {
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
	Owner initPaymentOwnerConfig `json:"owner"`
	// PrivateMint ("private-mint"): register the PrivateMintVerifier
	// cmd/deploy_payment deployed under the same switch. Off when absent.
	PrivateMint bool `json:"private-mint"`
}

type initPaymentReceiptData struct {
	ContractAddress string `json:"contractAddress"`
	TransactionHash string `json:"transactionHash"`
	BlockNumber     uint64 `json:"blockNumber"`
	GasUsed         uint64 `json:"gasUsed"`
}

type initPaymentReceipts map[string]initPaymentReceiptData

// VerificationKeyJSON / G1Point / G2Point / VerifyingKey / formatVKey /
// mustParseBigInt are copied verbatim from scripts/cmd/init — same circom-
// export shape produced by cmd/export_vk_payment, same on-chain struct
// layout expected by IEnygmaDvp.VerifyingKey.

type initPaymentVKJSON struct {
	Protocol    string       `json:"protocol"`
	Curve       string       `json:"curve"`
	VkAlpha1    []string     `json:"vk_alpha_1"`
	VkBeta2     [][]string   `json:"vk_beta_2"`
	VkGamma2    [][]string   `json:"vk_gamma_2"`
	VkDelta2    [][]string   `json:"vk_delta_2"`
	VkAlphabeta [][][]string `json:"vk_alphabeta_12"`
	IC          [][]string   `json:"IC"`
}

type initPaymentG1Point struct {
	X *big.Int `abi:"x"`
	Y *big.Int `abi:"y"`
}

type initPaymentG2Point struct {
	X [2]*big.Int `abi:"x"`
	Y [2]*big.Int `abi:"y"`
}

type initPaymentVerifyingKey struct {
	Alpha1 initPaymentG1Point   `abi:"alpha1"`
	Beta2  initPaymentG2Point   `abi:"beta2"`
	Gamma2 initPaymentG2Point   `abi:"gamma2"`
	Delta2 initPaymentG2Point   `abi:"delta2"`
	Ic     []initPaymentG1Point `abi:"ic"`
}

var initPaymentProjectRoot string

func init() {
	cwd, err := os.Getwd()
	if err != nil {
		log.Fatal("Failed to get working directory:", err)
	}
	dir := cwd
	for {
		if _, err := os.Stat(filepath.Join(dir, "enygmadvp_payment.config.json")); err == nil {
			initPaymentProjectRoot = dir
			return
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	initPaymentProjectRoot = cwd
}

func main() {
	if err := initializePayment(); err != nil {
		log.Fatal("Initialization failed:", err)
	}
}

func initializePayment() error {
	config, err := loadInitPaymentConfig()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}
	treeDepth := big.NewInt(int64(config.Circom.MetaParameters.TreeDepth))
	fmt.Printf("Merkle tree depth: %d\n", treeDepth)

	receipts, err := loadPaymentInitReceipts()
	if err != nil {
		return fmt.Errorf("failed to load receipts: %w", err)
	}
	// cmd/deploy_payment deploys a PrivateMintVerifier only under the same
	// switch, so receipts with none cannot be finished: refused before init
	// sends anything.
	if _, deployed := receipts["PrivateMintVerifier"]; config.PrivateMint && !deployed {
		return fmt.Errorf(`the config turns "private-mint" on, but build/payment_receipts.json has no PrivateMintVerifier: run cmd/deploy_payment with it on, or turn it off`)
	}

	vkeys, err := getPaymentVerificationKeys(config.Circom.Circuits)
	if err != nil {
		return fmt.Errorf("failed to load verification keys: %w", err)
	}
	fmt.Printf("Loaded %d verification key(s)\n", len(vkeys))
	// Erc20CoinVault names its circuits by slot number, and the Verifier numbers keys in
	// registration order: vk_slots_payment.json pins which circuit each slot holds.
	slotKeys := make([]vkslots.Key, len(vkeys))
	named := make([]vkslots.NamedKey, len(vkeys))
	for i, vkey := range vkeys {
		slotKeys[i] = vkey.slotKey()
		named[i] = vkslots.NamedKey{Circuit: config.Circom.Circuits[i].Filename, Key: slotKeys[i]}
	}
	if err := vkslots.CheckFile(filepath.Join(initPaymentProjectRoot, "vk_slots_payment.json"), named); err != nil {
		return fmt.Errorf("refusing to register the verification keys: %w", err)
	}

	rpcURL := fmt.Sprintf("http://%s:%s", config.Network.Host, config.Network.Port)
	client, err := dialPaymentChain(rpcURL)
	if err != nil {
		return fmt.Errorf("failed to connect to Ethereum client: %w", err)
	}
	defer client.Close()

	chainID, ok := new(big.Int).SetString(config.Network.ChainID, 10)
	if !ok {
		return fmt.Errorf("invalid chain ID: %s", config.Network.ChainID)
	}
	auth, err := getPaymentInitTransactOpts(config.Network.Accounts[0].Private, chainID)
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

	enygmaDvpABI, err := loadPaymentInitContractABI("core/contracts/EnygmaDvp.sol/EnygmaDvp")
	if err != nil {
		return fmt.Errorf("failed to load EnygmaDvp ABI: %w", err)
	}
	verifierABI, err := loadPaymentInitContractABI("core/contracts/Verifier.sol/Verifier")
	if err != nil {
		return fmt.Errorf("failed to load Verifier ABI: %w", err)
	}
	vaultABI, err := loadPaymentInitContractABI("core/contracts/vaults/Erc20CoinVault.sol/Erc20CoinVault")
	if err != nil {
		return fmt.Errorf("failed to load Erc20CoinVault ABI: %w", err)
	}

	enygmaDvpAddress := common.HexToAddress(receipts["EnygmaDvp"].ContractAddress)
	verifierAddress := common.HexToAddress(receipts["Verifier"].ContractAddress)
	g16VerifierAddress := common.HexToAddress(receipts["G16Verifier"].ContractAddress)
	fmt.Printf("EnygmaDvp:  %s\n", enygmaDvpAddress.Hex())
	fmt.Printf("Verifier:   %s\n", verifierAddress.Hex())

	if err := requireNothingPaymentPending(client, auth.From); err != nil {
		return fmt.Errorf("refusing to start: %w", err)
	}

	dvpHolder := paymentRoleHolder{name: "EnygmaDvp", abi: enygmaDvpABI, contract: enygmaDvpAddress, deploy: receipts["EnygmaDvp"].BlockNumber}
	verifierHolder := paymentRoleHolder{name: "Verifier", abi: verifierABI, contract: verifierAddress, deploy: receipts["Verifier"].BlockNumber, owners: []common.Address{enygmaDvpAddress}}
	vaults := []paymentVault{
		{"Erc20CoinVault", 0, common.HexToAddress(receipts["Erc20CoinVault"].ContractAddress), common.HexToAddress(receipts["ERC20"].ContractAddress), receipts["Erc20CoinVault"].BlockNumber},
		{"UsdrCoinVault", 1, common.HexToAddress(receipts["UsdrCoinVault"].ContractAddress), common.HexToAddress(receipts["UsdrERC20"].ContractAddress), receipts["UsdrCoinVault"].BlockNumber},
	}
	if owner.governance != nil {
		if err := requirePaymentGovernanceCode(client, *owner.governance); err != nil {
			return fmt.Errorf("refusing the config's owner settings: %w", err)
		}
		// The deployer renounces EnygmaDvp's owner role only in the handover,
		// which comes after every other step.
		owns, err := hasPaymentRole(client, enygmaDvpABI, enygmaDvpAddress, paymentOwnerRole, auth.From)
		if err != nil {
			return fmt.Errorf("failed to read EnygmaDvp's roles: %w", err)
		}
		if !owns {
			fmt.Println("The deployer no longer holds EnygmaDvp's owner role: an earlier run got to the handover. Finishing it...")
			if err := checkPaymentVaults(client, vaultABI, enygmaDvpAddress, verifierAddress, auth.From, vaults...); err != nil {
				return fmt.Errorf("refusing the handover: %w", err)
			}
			return handOverPaymentChecked(client, auth, *owner.governance, dvpHolder, verifierHolder)
		}
	}

	fmt.Println("Initializing Verifier (groth16 backend)...")
	if err := ensurePaymentBackend(client, auth, verifierABI, verifierAddress, g16VerifierAddress); err != nil {
		return fmt.Errorf("failed to initialize Verifier: %w", err)
	}

	fmt.Println("Granting DEFAULT_OWNER_ROLE on Verifier to EnygmaDvp...")
	if err := ensurePaymentRole(client, auth, verifierABI, verifierAddress, paymentOwnerRole, enygmaDvpAddress); err != nil {
		return fmt.Errorf("failed to grant Verifier owner role to EnygmaDvp: %w", err)
	}

	fmt.Println("Initializing EnygmaDvp...")
	if err := ensurePaymentDvpVerifier(client, auth, enygmaDvpABI, enygmaDvpAddress, verifierAddress); err != nil {
		return fmt.Errorf("failed to initialize EnygmaDvp: %w", err)
	}

	// Keys only ever get appended: carry on after the ones an earlier run
	// registered, and refuse a Verifier holding any other.
	held, err := vkslots.Resume(storageReader(client, verifierAddress), slotKeys)
	if err == nil {
		held, err = paymentKeysToRegister(client, verifierABI, verifierAddress, held, len(vkeys))
	}
	if err != nil {
		return fmt.Errorf("cannot register the verification keys on this Verifier: %w", err)
	}
	for i := held; i < len(vkeys); i++ {
		vkey := vkeys[i]
		fmt.Printf("Registering verification key %d...\n", i+1)
		if _, err := callPaymentInitMethod(client, auth, enygmaDvpABI, enygmaDvpAddress, "registerNewVerificationKey", vkey); err != nil {
			return fmt.Errorf("failed to register verification key %d: %w", i, err)
		}
	}
	fmt.Println("Reading the verification keys back from the Verifier...")
	if err := vkslots.ReadBack(storageReader(client, verifierAddress), slotKeys); err != nil {
		return fmt.Errorf("the Verifier does not hold the keys init registered: %w", err)
	}
	if err := checkPaymentKeyHashes(client, verifierABI, verifierAddress, slotKeys); err != nil {
		return fmt.Errorf("the Verifier does not report the keys init registered: %w", err)
	}
	// The vaults take the Verifier for good when they are registered below, so
	// its key table is closed first: no slot past the last key, such as the
	// DvpInitiator slot 23 Erc20CoinVault reads, can ever hold one.
	fmt.Println("Freezing the Verifier's keys...")
	if err := ensurePaymentFrozen(client, auth, verifierABI, verifierAddress); err != nil {
		return fmt.Errorf("failed to freeze the Verifier: %w", err)
	}

	// A private mint adds a note that no deposit backs, and both vaults
	// registered below take deposits: init registers a mint verifier only
	// when the config asks for one. EnygmaDvp has no getter for it, so a run
	// with the switch on sends this step each time, setting the same address.
	if config.PrivateMint {
		privateMintVerifierAddress := common.HexToAddress(receipts["PrivateMintVerifier"].ContractAddress)
		fmt.Printf("Registering PrivateMintVerifier (%s)...\n", privateMintVerifierAddress.Hex())
		if _, err := callPaymentInitMethod(client, auth, enygmaDvpABI, enygmaDvpAddress, "registerPrivateMintVerifier", privateMintVerifierAddress); err != nil {
			return fmt.Errorf("failed to register PrivateMintVerifier: %w", err)
		}
	} else {
		fmt.Println("No PrivateMintVerifier registered: private-mint is off in enygmadvp_payment.config.json")
	}

	fmt.Println("Registering Erc20CoinVault (main payment token, vaultId 0)...")
	if err := ensurePaymentVault(client, auth, enygmaDvpABI, enygmaDvpAddress, 0, vaults[0].vault, vaults[0].asset, treeDepth); err != nil {
		return fmt.Errorf("failed to register Erc20CoinVault: %w", err)
	}

	// USDr — a second, independent relayer-fee asset. registerVault assigns
	// vaultId=1 automatically (2nd vault on this EnygmaDvp instance). See
	// EnygmaDvp.paymentWithUsdrFee.
	fmt.Println("Registering UsdrCoinVault (vaultId 1)...")
	if err := ensurePaymentVault(client, auth, enygmaDvpABI, enygmaDvpAddress, 1, vaults[1].vault, vaults[1].asset, treeDepth); err != nil {
		return fmt.Errorf("failed to register UsdrCoinVault: %w", err)
	}

	// A vault found registered was bound when it was registered, perhaps to
	// another verifier or auction address: each is read back.
	fmt.Println("Reading the vaults' bindings back...")
	if err := checkPaymentVaults(client, vaultABI, enygmaDvpAddress, verifierAddress, auth.From, vaults...); err != nil {
		return fmt.Errorf("refusing the deployment: %w", err)
	}

	// usdrTokenId defaults to 0 — the same fixed convention value every
	// Payment-family circuit's WtTokenId/StTokenId uses in this codebase.
	fmt.Println("Setting usdrTokenId = 0...")
	if err := ensurePaymentValue(client, auth, enygmaDvpABI, enygmaDvpAddress, "usdrTokenId", "setUsdrTokenId", big.NewInt(0)); err != nil {
		return fmt.Errorf("failed to set usdrTokenId: %w", err)
	}

	// paymentWithUsdrFee only accepts its USDr leg against this vault; the
	// UsdrCoinVault registered above is vaultId 1.
	fmt.Println("Pinning the USDr fee vault (vaultId 1)...")
	if err := ensurePaymentUsdrVault(client, auth, enygmaDvpABI, enygmaDvpAddress, big.NewInt(1)); err != nil {
		return fmt.Errorf("failed to set the USDr fee vault: %w", err)
	}

	// The fixed fees the relayer-fee and USDr-fee calls check every proof's
	// fee against. A relayer whose RELAYER_MIN_FEE is above one relays none of
	// the calls that pay it.
	fmt.Printf("Setting the relayer fixed fee to %s...\n", owner.relayerFixedFee)
	if err := ensurePaymentValue(client, auth, enygmaDvpABI, enygmaDvpAddress, "relayerFixedFeeAmount", "setRelayerFixedFee", owner.relayerFixedFee); err != nil {
		return fmt.Errorf("failed to set the relayer fixed fee: %w", err)
	}
	fmt.Printf("Setting the USDr fixed fee to %s...\n", owner.usdrFixedFee)
	if err := ensurePaymentValue(client, auth, enygmaDvpABI, enygmaDvpAddress, "usdrFixedFeeAmount", "setUsdrFixedFee", owner.usdrFixedFee); err != nil {
		return fmt.Errorf("failed to set the USDr fixed fee: %w", err)
	}

	if owner.governance == nil {
		fmt.Println("The config names no owner.governance: the deployer keeps EnygmaDvp's and the Verifier's roles.")
	} else if err := handOverPaymentChecked(client, auth, *owner.governance, dvpHolder, verifierHolder); err != nil {
		return err
	}

	fmt.Println("EnygmaDvp initialized for the dedicated Payment deployment.")
	return nil
}

// loadInitPaymentConfig reads enygmadvp_payment.config.json and refuses a
// tree-depth other than the one the circuits are compiled at
// (layout.MerkleTreeDepth): both vaults are registered at the configured
// depth, and a vault at another depth takes deposits no proof can spend.
func loadInitPaymentConfig() (*initPaymentConfig, error) {
	configPath := filepath.Join(initPaymentProjectRoot, "enygmadvp_payment.config.json")
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, err
	}
	var config initPaymentConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	if depth := config.Circom.MetaParameters.TreeDepth; depth != layout.MerkleTreeDepth {
		return nil, fmt.Errorf("%s sets tree-depth %d, but the circuits are compiled at depth %d (layout.MerkleTreeDepth): a vault registered at depth %d would take deposits that no proof can spend",
			configPath, depth, layout.MerkleTreeDepth, depth)
	}
	return &config, nil
}

func loadPaymentInitReceipts() (initPaymentReceipts, error) {
	receiptsPath := filepath.Join(initPaymentProjectRoot, "build", "payment_receipts.json")
	data, err := os.ReadFile(receiptsPath)
	if err != nil {
		return nil, err
	}
	var receipts initPaymentReceipts
	if err := json.Unmarshal(data, &receipts); err != nil {
		return nil, err
	}
	return receipts, nil
}

func loadPaymentInitContractABI(contractPath string) (abi.ABI, error) {
	artifactPath := filepath.Join(initPaymentProjectRoot, "artifacts", "contracts", contractPath+".json")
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

func getPaymentInitTransactOpts(privateKeyHex string, chainID *big.Int) (*bind.TransactOpts, error) {
	privateKeyHex = strings.TrimPrefix(privateKeyHex, "0x")
	privateKey, err := crypto.HexToECDSA(privateKeyHex)
	if err != nil {
		return nil, err
	}
	return bind.NewKeyedTransactorWithChainID(privateKey, chainID)
}

func getPaymentVerificationKeys(circuits []struct {
	ID       int      `json:"id"`
	Filename string   `json:"filename"`
	Tags     []string `json:"tags"`
}) ([]initPaymentVerifyingKey, error) {
	var verificationKeys []initPaymentVerifyingKey
	for _, circuit := range circuits {
		filePath := filepath.Join(initPaymentProjectRoot, "build", circuit.Filename+".json")
		fmt.Println("Loading VK from:", filePath)

		data, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("failed to read verification key file %s: %w", filePath, err)
		}
		var vkJSON initPaymentVKJSON
		if err := json.Unmarshal(data, &vkJSON); err != nil {
			return nil, fmt.Errorf("failed to parse verification key JSON %s: %w", filePath, err)
		}
		verificationKeys = append(verificationKeys, formatPaymentVKey(vkJSON))
	}
	return verificationKeys, nil
}

func mustParsePaymentBigInt(s, field string) *big.Int {
	v, ok := new(big.Int).SetString(s, 10)
	if !ok {
		panic(fmt.Sprintf("formatPaymentVKey: invalid decimal integer for %s: %q", field, s))
	}
	return v
}

func formatPaymentVKey(vkey initPaymentVKJSON) initPaymentVerifyingKey {
	var ic []initPaymentG1Point
	for i, point := range vkey.IC {
		x := mustParsePaymentBigInt(point[0], fmt.Sprintf("IC[%d].X", i))
		y := mustParsePaymentBigInt(point[1], fmt.Sprintf("IC[%d].Y", i))
		ic = append(ic, initPaymentG1Point{X: x, Y: y})
	}

	alpha1X := mustParsePaymentBigInt(vkey.VkAlpha1[0], "VkAlpha1.X")
	alpha1Y := mustParsePaymentBigInt(vkey.VkAlpha1[1], "VkAlpha1.Y")

	beta2X0 := mustParsePaymentBigInt(vkey.VkBeta2[0][0], "VkBeta2[0][0]")
	beta2X1 := mustParsePaymentBigInt(vkey.VkBeta2[0][1], "VkBeta2[0][1]")
	beta2Y0 := mustParsePaymentBigInt(vkey.VkBeta2[1][0], "VkBeta2[1][0]")
	beta2Y1 := mustParsePaymentBigInt(vkey.VkBeta2[1][1], "VkBeta2[1][1]")

	gamma2X0 := mustParsePaymentBigInt(vkey.VkGamma2[0][0], "VkGamma2[0][0]")
	gamma2X1 := mustParsePaymentBigInt(vkey.VkGamma2[0][1], "VkGamma2[0][1]")
	gamma2Y0 := mustParsePaymentBigInt(vkey.VkGamma2[1][0], "VkGamma2[1][0]")
	gamma2Y1 := mustParsePaymentBigInt(vkey.VkGamma2[1][1], "VkGamma2[1][1]")

	delta2X0 := mustParsePaymentBigInt(vkey.VkDelta2[0][0], "VkDelta2[0][0]")
	delta2X1 := mustParsePaymentBigInt(vkey.VkDelta2[0][1], "VkDelta2[0][1]")
	delta2Y0 := mustParsePaymentBigInt(vkey.VkDelta2[1][0], "VkDelta2[1][0]")
	delta2Y1 := mustParsePaymentBigInt(vkey.VkDelta2[1][1], "VkDelta2[1][1]")

	// VkBeta2[0][0] = A1 (imaginary), VkBeta2[0][1] = A0 (real) — EIP-197 /
	// GenericGroth16Verifier expects x[0]=imaginary, x[1]=real.
	return initPaymentVerifyingKey{
		Alpha1: initPaymentG1Point{X: alpha1X, Y: alpha1Y},
		Beta2: initPaymentG2Point{
			X: [2]*big.Int{beta2X0, beta2X1},
			Y: [2]*big.Int{beta2Y0, beta2Y1},
		},
		Gamma2: initPaymentG2Point{
			X: [2]*big.Int{gamma2X0, gamma2X1},
			Y: [2]*big.Int{gamma2Y0, gamma2Y1},
		},
		Delta2: initPaymentG2Point{
			X: [2]*big.Int{delta2X0, delta2X1},
			Y: [2]*big.Int{delta2Y0, delta2Y1},
		},
		Ic: ic,
	}
}

func callPaymentInitMethod(client paymentChain, auth *bind.TransactOpts, contractABI abi.ABI, contractAddress common.Address, method string, args ...interface{}) (common.Hash, error) {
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
func (vk initPaymentVerifyingKey) slotKey() vkslots.Key {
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
func storageReader(client paymentChain, addr common.Address) vkslots.StorageReader {
	return func(slot *big.Int) (*big.Int, error) {
		word, err := client.StorageAt(context.Background(), addr, common.BigToHash(slot), nil)
		if err != nil {
			return nil, err
		}
		return new(big.Int).SetBytes(word), nil
	}
}

// dialPaymentChain connects to the node at url. The tests replace it.
var dialPaymentChain = func(url string) (paymentChain, error) { return ethclient.Dial(url) }
