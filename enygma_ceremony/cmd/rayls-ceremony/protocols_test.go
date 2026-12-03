package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/consensys/gnark/frontend"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/internal/testcircuits"
	"enygma_ceremony/internal/testptau"
)

// TestOnePhase2ForSeveralProtocols (ADR 0011): one Phase 2 over two
// protocols' circuits seals each protocol's keys into its own folder, at
// the paths its manifest gives, under one record naming each circuit's
// protocol; the keys prove; and verify-keys -protocol takes each
// protocol's installed keys against its own export, and no other's.
func TestOnePhase2ForSeveralProtocols(t *testing.T) {
	dir := t.TempDir()
	ptau := filepath.Join(dir, "toy.ptau")
	if err := testptau.New(6, 7, 11, 13, 2).Write(ptau); err != nil {
		t.Fatal(err)
	}
	srs := filepath.Join(dir, "imported.srs")
	if code, stdout, stderr := runCommand("srs-import", "-rehearsal", "-ptau", ptau, "-out", srs); code != 0 {
		t.Fatalf("srs-import: exit %d\n%s%s", code, stdout, stderr)
	}
	srsHash := sha256Hex(t, srs)

	// Two protocols' exports: alpha's keys where its manifest puts them,
	// beta's, until it has a manifest, named by -circuits.
	r1cs := filepath.Join(dir, "circuits")
	alpha, beta := filepath.Join(r1cs, "alpha"), filepath.Join(r1cs, "beta")
	for _, d := range []string{alpha, beta} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := testcircuits.WriteCircuit(alpha, "Cubic", &testcircuits.Cubic{}); err != nil {
		t.Fatal(err)
	}
	if err := testcircuits.WriteCircuit(alpha, "Sum", &testcircuits.Commitments{X: make([]frontend.Variable, 2)}); err != nil {
		t.Fatal(err)
	}
	if err := testcircuits.WriteCircuit(beta, "Committed", &testcircuits.Committed{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(alpha, ceremony.ManifestFile), []byte(`{"Cubic":{"pk":"keys/cubic.pk","vk":"keys/cubic.vk"},"Sum":{"pk":"keys/sum.pk","vk":"keys/sum.vk"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p2 := t.TempDir()
	start := filepath.Join(p2, "state-0")
	phase2New := func(args ...string) (int, string, string) {
		return runCommand(append([]string{"phase2-new", "-ceremony", "enygma", "-srs", srs, "-srs-sha256", srsHash, "-rehearsal", "-r1cs", r1cs, "-out", start}, args...)...)
	}
	if code, stdout, stderr := phase2New(); code != 2 || !strings.Contains(stderr, beta+" has no keys.json") {
		t.Fatalf("phase2-new with beta's circuits named by nothing: exit %d, want 2\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := phase2New("-circuits", "alpha.Cubic,alpha.Sum,Committed"); code != 1 || !strings.Contains(stderr, "-circuits names Committed, alpha.Cubic, alpha.Sum, but") {
		t.Fatalf("phase2-new -circuits naming beta's circuit without its protocol: exit %d, want 1\n%s%s", code, stdout, stderr)
	}
	code, stdout, stderr := phase2New("-circuits", "alpha.Cubic,alpha.Sum,beta.Committed")
	if code != 0 || !strings.Contains(stdout, "circuit alpha.Cubic") || !strings.Contains(stdout, "circuit beta.Committed") {
		t.Fatalf("phase2-new over two protocols: exit %d\n%s%s", code, stdout, stderr)
	}
	if err := os.WriteFile(filepath.Join(beta, ceremony.ManifestFile), []byte(`{"Committed":{"pk":"CommittedPK.key","vk":"CommittedVK.key"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(p2, "state-1")
	if code, stdout, stderr := runCommand("contribute", "-in", start, "-out", next, "-srs-sha256", srsHash); code != 0 {
		t.Fatalf("contribute: exit %d\n%s%s", code, stdout, stderr)
	}
	keys := filepath.Join(dir, "keys")
	phase2Seal := func(r1cs, keys string) (int, string, string) {
		return runCommand("phase2-seal", "-ceremony", "enygma", "-srs", srs, "-srs-sha256", srsHash, "-rehearsal", "-r1cs", r1cs,
			"-unverified-beacon", strings.Repeat("5a", 32), "-head", sha256Hex(t, next), "-keys", keys, next)
	}
	// A key where a protocol's folder holds the record is refused.
	clash := t.TempDir()
	if err := os.CopyFS(clash, os.DirFS(r1cs)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clash, "beta", ceremony.ManifestFile), []byte(`{"Committed":{"pk":"Ceremony-Seal.json","vk":"CommittedVK.key"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := phase2Seal(clash, filepath.Join(t.TempDir(), "keys")); code != 1 || !strings.Contains(stderr, "beta/ceremony-seal.json and beta/Ceremony-Seal.json, would be one file") {
		t.Fatalf("phase2-seal of a key named as a protocol's record: exit %d, want 1\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := phase2Seal(r1cs, keys); code != 0 {
		t.Fatalf("phase2-seal: exit %d\n%s%s", code, stdout, stderr)
	}
	for _, f := range []string{"alpha/keys/cubic.pk", "alpha/keys/cubic.vk", "alpha/keys/sum.pk", "alpha/keys/sum.vk", "beta/CommittedPK.key", "beta/CommittedVK.key", phase2SealFile} {
		if _, err := os.Stat(filepath.Join(keys, f)); err != nil {
			t.Errorf("the seal wrote no %s: %v", f, err)
		}
	}
	// Each protocol's folder holds the record too, the same bytes: what
	// its server installs.
	for _, p := range []string{"alpha", "beta"} {
		if got, err := os.ReadFile(filepath.Join(keys, p, phase2SealFile)); err != nil || string(got) != string(readFile(t, filepath.Join(keys, phase2SealFile))) {
			t.Fatalf("%s's folder holds the record %q (%v), want the root's", p, got, err)
		}
	}
	var sealed sealRecord
	if err := json.Unmarshal(readFile(t, filepath.Join(keys, phase2SealFile)), &sealed); err != nil {
		t.Fatal(err)
	}
	if len(sealed.Circuits) != 3 || sealed.Circuits[0].Name != "alpha.Cubic" || sealed.Circuits[0].Protocol != "alpha" || sealed.Circuits[0].PK != "alpha/keys/cubic.pk" ||
		sealed.Circuits[1].Name != "alpha.Sum" || sealed.Circuits[1].Protocol != "alpha" ||
		sealed.Circuits[2].Name != "beta.Committed" || sealed.Circuits[2].Protocol != "beta" || sealed.Circuits[2].VK != "beta/CommittedVK.key" {
		t.Fatalf("the seal's record names its circuits %+v", sealed.Circuits)
	}
	// The keys prove: each test circuit's, wherever its protocol's folder has it.
	both := t.TempDir()
	for _, f := range []string{filepath.Join(alpha, "Cubic.r1cs"), filepath.Join(beta, "Committed.r1cs")} {
		if err := os.WriteFile(filepath.Join(both, filepath.Base(f)), readFile(t, f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(both, ceremony.ManifestFile), []byte(`{"Cubic":{"pk":"alpha/keys/cubic.pk","vk":"alpha/keys/cubic.vk"},`+
		`"Committed":{"pk":"beta/CommittedPK.key","vk":"beta/CommittedVK.key"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := testcircuits.CheckKeys(keys, both); err != nil {
		t.Fatal(err)
	}

	// The records as a production ceremony's would be, for verify-keys,
	// which takes no rehearsal's; each protocol's folder installed with the
	// record beside its keys.
	pin := func(path string, record sealRecord) string {
		t.Helper()
		if err := writeRecord(path, record); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", sha256.Sum256(readFile(t, path)))
	}
	prodSRS := filepath.Join(t.TempDir(), "imported.srs")
	if err := os.WriteFile(prodSRS, readFile(t, srs), 0o600); err != nil {
		t.Fatal(err)
	}
	srsPin := pin(prodSRS+".json", sealRecord{Kind: "srs", SRS: srsHash, Import: importOf(ceremony.Hermez())})
	sealed.Rehearsal, sealed.Beacon, sealed.Included, sealed.Import = false, beaconRecord{DrandRound: 14}, []string{sha256Hex(t, next)}, importOf(ceremony.Hermez())
	installed := t.TempDir()
	var phase2Pin string
	// The toy SRS stands in for Hermez's import, the one pinned.
	pinned := pinnedSRS
	t.Cleanup(func() { pinnedSRS = pinned })
	pinnedSRS = sha256.Sum256(readFile(t, srs))
	for _, p := range []string{"alpha", "beta"} {
		if err := os.CopyFS(filepath.Join(installed, p), os.DirFS(filepath.Join(keys, p))); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(installed, p, phase2SealFile)); err != nil { // the rehearsal's, for the production one below
			t.Fatal(err)
		}
		phase2Pin = pin(filepath.Join(installed, p, phase2SealFile), sealed)
	}
	verifyKeys := func(args ...string) (int, string, string) {
		return runCommand(append([]string{"verify-keys", "-ceremony", "enygma", "-srs", prodSRS, "-srs-record-sha256", srsPin, "-phase2-seal-sha256", phase2Pin}, args...)...)
	}
	for _, p := range []string{"alpha", "beta"} {
		if code, stdout, stderr := verifyKeys("-protocol", p, "-r1cs", filepath.Join(r1cs, p), "-keys", filepath.Join(installed, p)); code != 0 ||
			!strings.Contains(stdout, "Verified "+p+" in enygma's installed circuits and keys") {
			t.Errorf("verify-keys -protocol %s: exit %d\n%s%s", p, code, stdout, stderr)
		}
	}
	for _, c := range []struct {
		name string
		args []string
		code int
		want string
	}{
		{"another protocol's keys", []string{"-protocol", "alpha", "-r1cs", beta, "-keys", filepath.Join(installed, "beta")}, 1, "the approved seal has"},
		{"another protocol's export", []string{"-protocol", "beta", "-r1cs", alpha, "-keys", filepath.Join(installed, "beta")}, 1, "the approved seal has"},
		{"no -protocol", []string{"-r1cs", alpha, "-keys", filepath.Join(installed, "alpha")}, 2, "sealed the circuits of alpha, beta: name the protocol installed with -protocol"},
		{"a protocol not sealed", []string{"-protocol", "gamma", "-r1cs", alpha, "-keys", filepath.Join(installed, "alpha")}, 1, "sealed no circuit of gamma"},
	} {
		if code, stdout, stderr := verifyKeys(c.args...); code != c.code || !strings.Contains(stderr, c.want) {
			t.Errorf("verify-keys of %s: exit %d, want %d and %q\n%s%s", c.name, code, c.code, c.want, stdout, stderr)
		}
	}

	// The coordinator serving the phase names both protocols, for the page.
	needsCoordinator(t)
	served := t.TempDir()
	if err := os.WriteFile(filepath.Join(served, "state-0"), readFile(t, start), 0o600); err != nil {
		t.Fatal(err)
	}
	status := statusOf(t, "coordinate", "-dir", served, "-insecure-http", "-srs", srs, "-srs-sha256", srsHash, "-rehearsal", "-r1cs", r1cs)
	if strings.Join(status.Protocols, ",") != "alpha,beta" || status.Ceremony != "enygma" || len(status.Circuits) != 3 {
		t.Fatalf("/v1/status of the phase: protocols %q, ceremony %q, circuits %q", status.Protocols, status.Ceremony, status.Circuits)
	}
}

// statusOf runs the coordinate command args, with -listen added, until it
// serves, and returns its /v1/status.
func statusOf(t *testing.T, args ...string) coordinator.Status {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	stops := make(chan chan<- os.Signal, 1)
	notify := stopSignals
	stopSignals = func(c chan<- os.Signal) { stops <- c }
	t.Cleanup(func() { stopSignals = notify })
	var out lockedBuffer
	exited := make(chan int, 1)
	go func() { exited <- runFixtureCLI(append(args, "-listen", addr), &out, &out) }()
	var interrupt chan<- os.Signal
	select {
	case interrupt = <-stops:
	case code := <-exited:
		t.Fatalf("coordinate exited %d before serving:\n%s", code, out.String())
	}
	defer func() {
		interrupt <- os.Interrupt
		interrupt <- os.Interrupt
		<-exited
	}()
	var resp *http.Response
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if resp, err = noKeepAlive.Get("http://" + addr + "/v1/status"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	defer resp.Body.Close()
	var status coordinator.Status
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	return status
}
