package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"enygma_vkslots/keygate"
	"enygma_vkslots/keygate/keygatetest"
	"enygma_vkslots/vkslots"

	"enygma_dvp/layout"
)

// vkJSON returns a circom-format VK JSON with nPublic public inputs, its
// coordinates derived from seed (no real curve points: init only checks
// and forwards them).
func vkJSON(seed, nPublic int) initPaymentVKJSON {
	n := seed * 1000
	next := func() string { n++; return fmt.Sprint(n) }
	g2 := func() [][]string { return [][]string{{next(), next()}, {next(), next()}, {"0", "1"}} }
	vk := initPaymentVKJSON{
		Protocol: "groth16", Curve: "bn128",
		VkAlpha1: []string{next(), next(), "1"},
		VkBeta2:  g2(), VkGamma2: g2(), VkDelta2: g2(),
	}
	for i := 0; i <= nPublic; i++ {
		vk.IC = append(vk.IC, []string{next(), next(), "1"})
	}
	return vk
}

// projectRoot writes a project root for init: two circuits, their VK JSONs,
// a vk_slots_payment.json pinning both and a config at the circuits' tree
// depth, but no contract artifacts, so init fails loading the EnygmaDvp ABI
// once its checks pass. edit changes the manifest before it is written.
func projectRoot(t *testing.T, edit func(slots []map[string]any)) string {
	t.Helper()
	// The caller points initPaymentProjectRoot at the root this returns; put the
	// committed root back when the test ends, for the tests that read it.
	saved := initPaymentProjectRoot
	t.Cleanup(func() { initPaymentProjectRoot = saved })
	root := t.TempDir()
	write := func(rel string, v any) {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	circuits := []struct {
		name          string
		seed, nPublic int
	}{{"Payment", 1, 8}, {"PaymentFee", 2, 9}}
	var cfgCircuits []map[string]any
	var slots []map[string]any
	for i, c := range circuits {
		vk := vkJSON(c.seed, c.nPublic)
		write(filepath.Join("build", c.name+".json"), vk)
		cfgCircuits = append(cfgCircuits, map[string]any{"id": i + 1, "filename": c.name, "tags": []string{}})
		slots = append(slots, map[string]any{
			"slot": i, "circuit": c.name, "nPublic": c.nPublic,
			"vkHash": formatPaymentVKey(vk).slotKey().Hash(),
		})
	}
	edit(slots)
	write("vk_slots_payment.json", map[string]any{"slots": slots})
	write("enygmadvp_payment.config.json", map[string]any{
		"owner": map[string]any{"relayer-fixed-fee": "0", "usdr-fixed-fee": "0"},
		"network": map[string]any{
			"host": "127.0.0.1", "port": "1", "chain-id": "1337",
			"accounts": []map[string]string{{"private": "0x34d091c661db4c814d65c8ae9277b7055c0dde5a752ce5a3fdfd4ea11a8f7154"}},
		},
		"circom": map[string]any{
			"meta-parameters": map[string]any{"tree-depth": layout.MerkleTreeDepth},
			"circuits":        cfgCircuits,
		},
	})
	write(filepath.Join("build", "payment_receipts.json"), map[string]any{})
	return root
}

func TestInitRefusesKeysTheManifestDoesNotPin(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(slots []map[string]any)
		want string
	}{
		"circuit": {func(s []map[string]any) { s[1]["circuit"] = "UsdrFee" }, `slot 1: the manifest gives it to "UsdrFee"`},
		"nPublic": {func(s []map[string]any) { s[0]["nPublic"] = 9 }, "the manifest pins 9 public inputs"},
		"vkHash":  {func(s []map[string]any) { s[1]["vkHash"] = "0x00" }, "the manifest pins vk hash 0x00"},
	} {
		t.Run(name, func(t *testing.T) {
			initPaymentProjectRoot = projectRoot(t, tc.edit)
			err := initializePayment()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("initializePayment = %v, want a refusal containing %q", err, tc.want)
			}
		})
	}
}

// With the manifest as written, init gets past its checks to loading the
// EnygmaDvp ABI, so each refusal above comes from the one entry its case
// changed.
func TestInitGetsPastAManifestThatPinsItsKeys(t *testing.T) {
	initPaymentProjectRoot = projectRoot(t, func([]map[string]any) {})
	err := initializePayment()
	if err == nil || !strings.Contains(err.Error(), "failed to load EnygmaDvp ABI") {
		t.Fatalf("initializePayment = %v, want it to fail loading the EnygmaDvp ABI", err)
	}
}

// The committed config is registered as it stands, so its tree-depth must be
// the circuits' (layout.MerkleTreeDepth), and init must refuse any other
// before it registers a vault.
func TestLoadInitPaymentConfig_RefusesATreeDepthOtherThanTheCircuits(t *testing.T) {
	committed, err := loadInitPaymentConfig()
	if err != nil {
		t.Fatalf("the committed enygmadvp_payment.config.json is refused: %v", err)
	}
	if got := committed.Circom.MetaParameters.TreeDepth; got != layout.MerkleTreeDepth {
		t.Fatalf("the committed config loads with tree-depth %d, want the circuits' %d", got, layout.MerkleTreeDepth)
	}
	for _, depth := range []int{0, 8, layout.MerkleTreeDepth - 1, layout.MerkleTreeDepth + 1} {
		withTreeDepth(t, &initPaymentProjectRoot, "enygmadvp_payment.config.json", depth)
		want := fmt.Sprintf("sets tree-depth %d, but the circuits are compiled at depth %d", depth, layout.MerkleTreeDepth)
		if _, err := loadInitPaymentConfig(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("tree-depth %d: loadInitPaymentConfig returned err=%v, want it refused with %q", depth, err, want)
		}
	}
}

// withTreeDepth points *root, until the test ends, at a temporary copy of the
// committed config named name whose tree-depth is depth.
func withTreeDepth(t *testing.T, root *string, name string, depth int) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(*root, name))
	if err != nil {
		t.Fatal(err)
	}
	// UseNumber keeps the config's other numbers digit for digit.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var config map[string]any
	if err := dec.Decode(&config); err != nil {
		t.Fatal(err)
	}
	meta := config["circom"].(map[string]any)["meta-parameters"].(map[string]any)
	if _, ok := meta["tree-depth"]; !ok {
		t.Fatalf("%s has no circom.meta-parameters.tree-depth to change", name)
	}
	meta["tree-depth"] = depth
	if data, err = json.Marshal(config); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatal(err)
	}
	saved := *root
	*root = dir
	t.Cleanup(func() { *root = saved })
}

// offLocalChain gives the project root at initPaymentProjectRoot the ABIs
// init loads (empty ones: no test here gets to a call) and points its config
// at a node on 127.0.0.1 that answers chain id 1: not a local development
// chain.
func offLocalChain(t *testing.T) *keygatetest.Node {
	t.Helper()
	for _, c := range []string{"EnygmaDvp", "Verifier"} {
		abiPath := filepath.Join(initPaymentProjectRoot, "artifacts", "contracts", "core", "contracts", c+".sol", c+".json")
		if err := os.MkdirAll(filepath.Dir(abiPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abiPath, []byte(`{"abi": []}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	node := keygatetest.NewNode(t, 1)
	editJSON(t, filepath.Join(initPaymentProjectRoot, "enygmadvp_payment.config.json"), func(config map[string]any) {
		network := config["network"].(map[string]any)
		network["host"], network["port"] = node.Host, node.Port
	})
	return node
}

// editJSON rewrites the JSON object at path with edit.
func editJSON(t *testing.T, path string, edit func(map[string]any)) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	edit(v)
	if data, err = json.Marshal(v); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// Off a local chain, init runs the production key check before it sends
// anything: without the ceremony settings it stops there, and with them
// ceremony verify-keys refuses the development keys.
func TestInitOffALocalChainRunsTheProductionKeyCheckFirst(t *testing.T) {
	initPaymentProjectRoot = projectRoot(t, func([]map[string]any) {})
	node := offLocalChain(t)
	keygatetest.NoSettings(t)
	if err := initializePayment(); err == nil || !strings.Contains(err.Error(), "set CEREMONY_SRS") {
		t.Fatalf("initializePayment without the settings = %v, want it to ask for CEREMONY_SRS", err)
	}
	keygatetest.Settings(t)
	if err := initializePayment(); err == nil || !strings.Contains(err.Error(), keygatetest.KeyRootRefusal) {
		t.Fatalf("initializePayment with the settings = %v, want verify-keys to refuse with %q", err, keygatetest.KeyRootRefusal)
	}
	if node.Sent() {
		t.Fatalf("init sent a transaction before the check passed: %v", node.Methods())
	}
}

// verifiedKeys makes the production key check pass, exporting each
// projectRoot circuit's key made from seed+offset into the check's directory.
func verifiedKeys(t *testing.T, offset int) {
	t.Helper()
	saved := keygate.Run
	keygate.Run = func(_ string, args ...string) error {
		if len(args) != 3 || args[0] != "enygma_dvp" || args[1] != "export_vk_payment" {
			return fmt.Errorf("the check run with %v", args)
		}
		for _, c := range []struct {
			name          string
			seed, nPublic int
		}{{"Payment", 1, 8}, {"PaymentFee", 2, 9}} {
			data, err := json.Marshal(vkJSON(c.seed+offset, c.nPublic))
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(args[2], c.name+".json"), data, 0o644); err != nil {
				return err
			}
		}
		return nil
	}
	t.Cleanup(func() { keygate.Run = saved })
}

// Off a local chain, init registers the keys the check exported, not build/'s,
// and only under a manifest that pins each one's hash and carries no
// development mark.
func TestInitOffALocalChainRegistersOnlyTheVerifiedKeys(t *testing.T) {
	for name, tc := range map[string]struct {
		offset int
		edit   func(map[string]any)
		want   string
	}{
		"other keys":  {2, func(map[string]any) {}, "slot 0 (Payment): the manifest pins vk hash"},
		"development": {0, func(m map[string]any) { m["development"] = true }, `"development": true`},
		"no vkHash": {0, func(m map[string]any) {
			delete(m["slots"].([]any)[1].(map[string]any), "vkHash")
		}, "slot 1 (PaymentFee): the manifest pins no vk hash"},
		"pinned": {0, func(map[string]any) {}, "keygatetest: no eth_"},
	} {
		t.Run(name, func(t *testing.T) {
			initPaymentProjectRoot = projectRoot(t, func([]map[string]any) {})
			editJSON(t, filepath.Join(initPaymentProjectRoot, "vk_slots_payment.json"), tc.edit)
			node := offLocalChain(t)
			verifiedKeys(t, tc.offset)
			err := initializePayment()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("initializePayment = %v, want an error containing %q", err, tc.want)
			}
			if node.Sent() {
				t.Fatalf("init sent a transaction: %v", node.Methods())
			}
		})
	}
}

// Both DvP deployments register enygma_retail_payments' Payment-family keys
// (export_vk_payment and export_vk_init refuse any others): each slot of
// theirs that holds one pins the hash retail's manifest pins for it, so a
// make retail-keygen that updates one manifest and not the others fails here.
func TestManifestsPinRetailsKeys(t *testing.T) {
	retail, err := vkslots.Load(filepath.Join(initPaymentProjectRoot, "..", "enygma_retail_payments", "vk_slots.json"))
	if err != nil {
		t.Fatal(err)
	}
	pins := map[string]string{}
	for _, s := range retail.Slots {
		pins[s.Circuit] = s.VKHash
	}
	for _, name := range []string{"vk_slots_payment.json", "vk_slots.json"} {
		m, err := vkslots.Load(filepath.Join(initPaymentProjectRoot, name))
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for i, s := range m.Slots {
			want, retails := pins[s.Circuit]
			if !retails {
				continue
			}
			found++
			if want == "" || s.VKHash != want {
				t.Errorf("%s slot %d (%s) pins vk hash %q, retail's vk_slots.json %q", name, i, s.Circuit, s.VKHash, want)
			}
		}
		if found == 0 {
			t.Errorf("%s has no slot for any of retail's circuits", name)
		}
	}
}
