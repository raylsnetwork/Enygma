package core

import (
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// dvpInitiatorServer is a gnark server stub for /proof/dvpInitiator that
// records the wtRevertSalt and stRevertCommitA of every request.
func dvpInitiatorServer(t *testing.T) (*GnarkClient, *[]map[string]any) {
	t.Helper()
	var reqs []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/proof/dvpInitiator" {
			t.Errorf("request to %s, want /proof/dvpInitiator", r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		reqs = append(reqs, body)
		// Answer with the statement the request claims, in DvpInitiator
		// layout order, as a server proving that witness would.
		var signals []json.Number
		for _, k := range []string{"stMessage", "stTreeNumber", "stMerkleRoot", "stNullifier",
			"stCommitB", "stCommitA", "stRevertCommitA", "stCounterVault", "stDeadline", "stGroupId", "stVault"} {
			v, _ := body[k].(string)
			if v == "" {
				v = "0"
			}
			signals = append(signals, json.Number(v))
		}
		json.NewEncoder(w).Encode(map[string]any{"proof": []int64{1, 2, 3, 4, 5, 6, 7, 8}, "publicSignal": signals})
	}))
	t.Cleanup(srv.Close)
	return NewGnarkClient(srv.URL), &reqs
}

// The initiator's revert note must be openable after claimSwapTimeout, which
// spends the swap input: every initiator prover returns the salt it proved
// with, and the wallet can rebuild it from the spend key and the nullifier.
func TestDvPInitiatorRevertSaltIsReturnedAndDerivable(t *testing.T) {
	c, reqs := dvpInitiatorServer(t)
	a := newPaymentArgs(t)
	alice := a.keys[0]
	bob, err := NewSpendKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	view, err := NewViewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	value, tokenId := big.NewInt(100), big.NewInt(7)
	treeNumber, depth, vault, counterVault := big.NewInt(0), 8, big.NewInt(0xf00d), big.NewInt(0xbeef)
	terms := DvPLegTerms{Deadline: 1_800_000_000, GroupID: 5}
	nf, err := GetNullifierWithTree(alice.PrivateKey, treeNumber, a.proofs[0].Indices, vault, depth)
	if err != nil {
		t.Fatal(err)
	}
	wantSalt, wantCommit, err := SwapRevertNote(alice.PrivateKey, nf, value, tokenId)
	if err != nil {
		t.Fatal(err)
	}

	kem, err := c.DvPInitiatorProof(alice, big.NewInt(1), value, tokenId, bob.PublicKey, view.EncapsKey,
		big.NewInt(1), big.NewInt(25), treeNumber, a.proofs[0], depth, vault, counterVault, terms)
	if err != nil {
		t.Fatalf("DvPInitiatorProof: %v", err)
	}
	fromSalts, err := c.DvPInitiatorProofFromSalts(alice, big.NewInt(1), value, tokenId, bob.PublicKey,
		big.NewInt(2), big.NewInt(1), big.NewInt(25), big.NewInt(3), treeNumber, a.proofs[0], depth, vault, counterVault, terms)
	if err != nil {
		t.Fatalf("DvPInitiatorProofFromSalts: %v", err)
	}

	results := []struct {
		name         string
		salt, commit *big.Int
	}{
		{"DvPInitiatorProof", kem.RevertSalt, kem.RevertCommitA()},
		{"DvPInitiatorProofFromSalts", fromSalts.RevertSalt, fromSalts.RevertCommitA()},
	}
	for i, r := range results {
		if r.salt == nil || r.salt.Cmp(wantSalt) != 0 {
			t.Errorf("%s: RevertSalt %v, want SwapRevertSalt(sk, nf) %s", r.name, r.salt, wantSalt)
		}
		if r.commit == nil || r.commit.Cmp(wantCommit) != 0 {
			t.Errorf("%s: RevertCommitA %v, want SwapRevertNote's %s", r.name, r.commit, wantCommit)
		}
		if got := (*reqs)[i]["stDeadline"]; got != "1800000000" {
			t.Errorf("%s: stDeadline = %v, want 1800000000", r.name, got)
		}
		if got := (*reqs)[i]["stGroupId"]; got != "5" {
			t.Errorf("%s: stGroupId = %v, want 5", r.name, got)
		}
		if got := (*reqs)[i]["stVault"]; got != "61453" {
			t.Errorf("%s: stVault = %v, want 61453 (0xf00d)", r.name, got)
		}
		if got := (*reqs)[i]["wtRevertSalt"]; got != wantSalt.String() {
			t.Errorf("%s: proved with wtRevertSalt %v, want %s", r.name, got, wantSalt)
		}
		if got := (*reqs)[i]["stRevertCommitA"]; got != wantCommit.String() {
			t.Errorf("%s: proved with stRevertCommitA %v, want %s", r.name, got, wantCommit)
		}
	}

	changeSalt, err := WithdrawChangeSalt(alice.PrivateKey, nf)
	if err != nil {
		t.Fatal(err)
	}
	if changeSalt.Cmp(wantSalt) == 0 {
		t.Error("SwapRevertSalt equals WithdrawChangeSalt for the same nullifier")
	}
}

// dvpArgs are the inputs common to the DvP prove functions: a spend key and
// a one-note Merkle proof.
func dvpArgs(t *testing.T) (KeyPair, *MerkleProof) {
	t.Helper()
	a := newPaymentArgs(t)
	return a.keys[0], a.proofs[0]
}

// A DvpInitiator result names each field of the statement the server
// returned, not one rebuilt from the request.
func TestDvPInitiatorProof_AccessorsNameTheStatementsFields(t *testing.T) {
	// message, tree, root, nullifier, commitB, commitA, revertCommitA, counterVault, deadline, groupId, vault
	signals := []int64{800, 3, 900, 901, 902, 800, 903, 0xBEEF, 1_800_000_000, 5, 0xF00D}
	c := proveServer(t, "/proof/dvpInitiator", signals)
	key, mp := dvpArgs(t)
	r, err := c.DvPInitiatorProofFromSalts(key, big.NewInt(1), big.NewInt(100), big.NewInt(0),
		big.NewInt(5), big.NewInt(6), big.NewInt(1), big.NewInt(1), big.NewInt(7),
		big.NewInt(3), mp, 8, big.NewInt(0xF00D), big.NewInt(0xBEEF), DvPLegTerms{Deadline: 1_800_000_000, GroupID: 5})
	if err != nil {
		t.Fatal(err)
	}
	assertInts(t, "ContractStatement", r.ContractStatement(), signals...)
	assertInts(t, "Message", []*big.Int{r.Message()}, 800)
	assertInts(t, "TreeNumber", []*big.Int{r.TreeNumber()}, 3)
	assertInts(t, "MerkleRoot", []*big.Int{r.MerkleRoot()}, 900)
	assertInts(t, "Nullifier", []*big.Int{r.Nullifier()}, 901)
	assertInts(t, "CommitB", []*big.Int{r.CommitB()}, 902)
	assertInts(t, "CommitA", []*big.Int{r.CommitA()}, 800)
	assertInts(t, "RevertCommitA", []*big.Int{r.RevertCommitA()}, 903)
	assertInts(t, "CounterVault", []*big.Int{r.CounterVault()}, 0xBEEF)
	assertInts(t, "Deadline", []*big.Int{r.Deadline()}, 1_800_000_000)
	assertInts(t, "GroupID", []*big.Int{r.GroupID()}, 5)
	assertInts(t, "Vault", []*big.Int{r.Vault()}, 0xF00D)
}

// The contract receipt carries the full statement, including the swap terms.
func TestDvPInitiatorProof_ContractStatementKeepsTheSwapTerms(t *testing.T) {
	c := proveServer(t, "/proof/dvpInitiator", []int64{800, 3, 900, 901, 902, 800, 903, 0xBEEF, 1_800_000_000, 5, 0xF00D})
	key, mp := dvpArgs(t)
	r, err := c.DvPInitiatorProofFromSalts(key, big.NewInt(1), big.NewInt(100), big.NewInt(0),
		big.NewInt(5), big.NewInt(6), big.NewInt(1), big.NewInt(1), big.NewInt(7),
		big.NewInt(3), mp, 8, big.NewInt(0xF00D), big.NewInt(0xBEEF), DvPLegTerms{Deadline: 1_800_000_000, GroupID: 5})
	if err != nil {
		t.Fatal(err)
	}
	st := r.ContractStatement()
	if len(st) != 11 || st[7].Cmp(big.NewInt(0xBEEF)) != 0 ||
		st[8].Cmp(big.NewInt(1_800_000_000)) != 0 || st[9].Cmp(big.NewInt(5)) != 0 ||
		st[10].Cmp(big.NewInt(0xF00D)) != 0 {
		t.Errorf("ContractStatement %v does not carry the counterparty vault, deadline, group and vault", st)
	}
}

func TestDvPInitiatorProof_RejectsAStatementOfTheWrongLength(t *testing.T) {
	c := proveServer(t, "/proof/dvpInitiator", []int64{800, 3, 900, 901, 902, 800, 903, 0xBEEF})
	key, mp := dvpArgs(t)
	_, err := c.DvPInitiatorProofFromSalts(key, big.NewInt(1), big.NewInt(100), big.NewInt(0),
		big.NewInt(5), big.NewInt(6), big.NewInt(1), big.NewInt(1), big.NewInt(7),
		big.NewInt(3), mp, 8, big.NewInt(0xF00D), big.NewInt(0xBEEF), DvPLegTerms{Deadline: 1_800_000_000, GroupID: 5})
	if err == nil {
		t.Fatal("an 8-signal DvpInitiator statement was accepted")
	}
}

// A DvpDestination result names each field of the statement the server
// returned.
func TestDvPDestinationProof_AccessorsNameTheStatementsFields(t *testing.T) {
	// message, tree, root, nullifier, commitA, counterVault, deadline, groupId, vault
	signals := []int64{802, 4, 910, 911, 800, 0xCAFE, 1_800_000_000, 1, 0xD00D}
	c := proveServer(t, "/proof/dvpDestination", signals)
	key, mp := dvpArgs(t)
	r, err := c.DvPDestinationProof(key, big.NewInt(1), big.NewInt(1), big.NewInt(1),
		big.NewInt(5), big.NewInt(7), big.NewInt(6), big.NewInt(100), big.NewInt(0), big.NewInt(800),
		big.NewInt(4), mp, 8, big.NewInt(0xD00D), big.NewInt(0xCAFE), DvPLegTerms{Deadline: 1_800_000_000, GroupID: 1})
	if err != nil {
		t.Fatal(err)
	}
	assertInts(t, "ContractStatement", r.ContractStatement(), signals...)
	assertInts(t, "Message", []*big.Int{r.Message()}, 802)
	assertInts(t, "TreeNumber", []*big.Int{r.TreeNumber()}, 4)
	assertInts(t, "MerkleRoot", []*big.Int{r.MerkleRoot()}, 910)
	assertInts(t, "Nullifier", []*big.Int{r.Nullifier()}, 911)
	assertInts(t, "CommitA", []*big.Int{r.CommitA()}, 800)
	assertInts(t, "CounterVault", []*big.Int{r.CounterVault()}, 0xCAFE)
	assertInts(t, "Deadline", []*big.Int{r.Deadline()}, 1_800_000_000)
	assertInts(t, "GroupID", []*big.Int{r.GroupID()}, 1)
	assertInts(t, "Vault", []*big.Int{r.Vault()}, 0xD00D)
}

func TestDvPDestinationProof_RejectsAStatementOfTheWrongLength(t *testing.T) {
	c := proveServer(t, "/proof/dvpDestination", []int64{802, 4, 910, 911, 800, 0xCAFE})
	key, mp := dvpArgs(t)
	_, err := c.DvPDestinationProof(key, big.NewInt(1), big.NewInt(1), big.NewInt(1),
		big.NewInt(5), big.NewInt(7), big.NewInt(6), big.NewInt(100), big.NewInt(0), big.NewInt(800),
		big.NewInt(4), mp, 8, big.NewInt(0xD00D), big.NewInt(0xCAFE), DvPLegTerms{Deadline: 1_800_000_000, GroupID: 1})
	if err == nil {
		t.Fatal("a 6-signal DvpDestination statement was accepted")
	}
}

// The destination leg is proved with the deadline, group and vault its caller
// names: they are the request's stDeadline, stGroupId and stVault.
func TestDvPDestinationProof_ProvesTheCallersTermsAndVault(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"proof":        []int64{1, 2, 3, 4, 5, 6, 7, 8},
			"publicSignal": []int64{802, 4, 910, 911, 800, 0xCAFE, 1_800_000_000, 1, 0xD00D},
		})
	}))
	t.Cleanup(srv.Close)
	key, mp := dvpArgs(t)
	if _, err := NewGnarkClient(srv.URL).DvPDestinationProof(key, big.NewInt(1), big.NewInt(1), big.NewInt(1),
		big.NewInt(5), big.NewInt(7), big.NewInt(6), big.NewInt(100), big.NewInt(0), big.NewInt(800),
		big.NewInt(4), mp, 8, big.NewInt(0xD00D), big.NewInt(0xCAFE), DvPLegTerms{Deadline: 1_800_000_000, GroupID: 1}); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"stDeadline": "1800000000", "stGroupId": "1", "stVault": "53261"} {
		if got := body[k]; got != want {
			t.Errorf("%s = %v, want %s", k, got, want)
		}
	}
}

// A leg with no own vault is refused before a proof is requested: the
// circuits require it to be set.
func TestDvPProofs_RefuseAZeroVault(t *testing.T) {
	c := NewGnarkClient("http://127.0.0.1:1") // never reached
	key, mp := dvpArgs(t)
	terms := DvPLegTerms{Deadline: 1_800_000_000, GroupID: 1}
	if _, err := c.DvPInitiatorProofFromSalts(key, big.NewInt(1), big.NewInt(100), big.NewInt(0),
		big.NewInt(5), big.NewInt(6), big.NewInt(1), big.NewInt(1), big.NewInt(7),
		big.NewInt(3), mp, 8, big.NewInt(0), big.NewInt(0xBEEF), terms); err == nil || !strings.Contains(err.Error(), "vault must be") {
		t.Errorf("DvPInitiatorProofFromSalts with a zero vault: %v", err)
	}
	if _, err := c.DvPDestinationProof(key, big.NewInt(1), big.NewInt(1), big.NewInt(1),
		big.NewInt(5), big.NewInt(7), big.NewInt(6), big.NewInt(100), big.NewInt(0), big.NewInt(800),
		big.NewInt(4), mp, 8, big.NewInt(0), big.NewInt(0xCAFE), terms); err == nil || !strings.Contains(err.Error(), "vault must be") {
		t.Errorf("DvPDestinationProof with a zero vault: %v", err)
	}
}
