// Package proverhttptest drives a proving server's prove routes with a
// witness that does not satisfy their circuits, and checks that neither the
// answer nor gnark's log carries a witness value.
package proverhttptest

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark/backend/groth16"
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/frontend/cs/r1cs"
	"github.com/consensys/gnark/logger"
	"github.com/rs/zerolog"
)

// oneConstraint holds when A equals B.
type oneConstraint struct {
	A frontend.Variable
	B frontend.Variable `gnark:",public"`
}

func (c *oneConstraint) Define(api frontend.API) error {
	api.AssertIsEqual(c.A, c.B)
	return nil
}

// Keys writes the proving and verifying keys of a one-constraint circuit to
// t's temporary directory. Every prove handler loads them as its own:
// groth16.Prove solves the handler's circuit before it reads the proving
// key, so a witness that does not satisfy that circuit fails in the solver
// with these keys as with the real ones, without a setup of the real circuit.
func Keys(t *testing.T) (pkPath, vkPath string) {
	t.Helper()
	ccs, err := frontend.Compile(ecc.BN254.ScalarField(), r1cs.NewBuilder, &oneConstraint{})
	if err != nil {
		t.Fatal(err)
	}
	pk, vk, err := groth16.Setup(ccs)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pkPath, vkPath = filepath.Join(dir, "pk.key"), filepath.Join(dir, "vk.key")
	writeKey(t, pkPath, pk)
	writeKey(t, vkPath, vk)
	return pkPath, vkPath
}

func writeKey(t *testing.T, path string, key io.WriterTo) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := key.WriteTo(f); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// SetKeys sets every string field of the config cfg points to whose name
// holds "Pk" to pkPath, and every one holding "Vk" to vkPath.
func SetKeys(t *testing.T, cfg any, pkPath, vkPath string) {
	t.Helper()
	v := reflect.ValueOf(cfg).Elem()
	set := 0
	for i := 0; i < v.NumField(); i++ {
		name := v.Type().Field(i).Name
		if v.Field(i).Kind() != reflect.String {
			continue
		}
		switch {
		case strings.Contains(name, "Pk"):
			v.Field(i).SetString(pkPath)
			set++
		case strings.Contains(name, "Vk"):
			v.Field(i).SetString(vkPath)
			set++
		}
	}
	if set == 0 {
		t.Fatalf("%T has no key path fields", cfg)
	}
}

// CaptureGnarkLog points gnark's global logger at a buffer, which a proving
// server's constructor must then turn off; the logger is off again when t ends.
func CaptureGnarkLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var log bytes.Buffer
	logger.Set(zerolog.New(&log))
	t.Cleanup(logger.Disable)
	return &log
}

// ZeroRequest fills every witness number of the request request points to
// with "0": strings, arrays, structs, and slices of the length their binding
// tag requires (len=N, then dive,len=M for the inner slices).
func ZeroRequest(t *testing.T, request any) {
	t.Helper()
	fill(t, reflect.ValueOf(request).Elem(), nil)
}

func fill(t *testing.T, v reflect.Value, lens []int) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		v.SetString("0")
	case reflect.Array:
		for i := 0; i < v.Len(); i++ {
			fill(t, v.Index(i), lens)
		}
	case reflect.Slice:
		if len(lens) == 0 {
			t.Fatalf("a %s without a len= binding", v.Type())
		}
		v.Set(reflect.MakeSlice(v.Type(), lens[0], lens[0]))
		for i := 0; i < v.Len(); i++ {
			fill(t, v.Index(i), lens[1:])
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			fill(t, v.Field(i), bindingLens(t, v.Type().Field(i).Tag.Get("binding")))
		}
	default:
		t.Fatalf("unexpected witness request field type %s", v.Type())
	}
}

// bindingLens reads the len=N rules of a binding tag, outermost first.
func bindingLens(t *testing.T, tag string) []int {
	t.Helper()
	var lens []int
	for _, rule := range strings.Split(tag, ",") {
		if n, ok := strings.CutPrefix(rule, "len="); ok {
			v, err := strconv.Atoi(n)
			if err != nil {
				t.Fatalf("binding %q: %v", tag, err)
			}
			lens = append(lens, v)
		}
	}
	return lens
}

var unsatisfied = regexp.MustCompile(`^constraint #\d+ is not satisfied$`)

// AssertUnsatisfied checks that body is a JSON error that is prefix and then
// only the number of the constraint the witness failed: no operand value.
func AssertUnsatisfied(t *testing.T, body []byte, prefix string) {
	t.Helper()
	var out struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("answer %s: %v", body, err)
	}
	rest, ok := strings.CutPrefix(out.Error, prefix)
	if !ok || !unsatisfied.MatchString(rest) {
		t.Errorf("answer %s, want %q then only the failing constraint's number", body, prefix)
	}
}
