package ceremony

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCircuitsOfSeveralProtocols (ADR 0011): a directory of protocols'
// directories lists every protocol's circuits as <protocol>.<name>, sorted
// together, with their keys inside <protocol>/; a directory of circuits
// beside a protocol's is refused, and so is a constraint system two
// protocols give.
func TestCircuitsOfSeveralProtocols(t *testing.T) {
	// layout writes files, path to content, under a new directory.
	layout := func(t *testing.T, files map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		for path, content := range files {
			full := filepath.Join(dir, path)
			if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	t.Run("two protocols", func(t *testing.T) {
		dir := layout(t, map[string]string{
			"beta/Y.r1cs":      "y",
			"beta/Z.r1cs":      "z",
			"alpha/X.r1cs":     "x",
			"alpha/W.r1cs":     "same", // the same constraint system twice in one protocol is that protocol's to say
			"alpha/V.r1cs":     "same",
			"alpha/keys.json":  `{"X":{"pk":"keys/x.pk","vk":"./keys/x.vk"},"W":{"pk":"W.pk","vk":"W.vk"},"V":{"pk":"V.pk","vk":"V.vk"}}`,
			"alpha/notes.txt":  "not a circuit",
			"README":           "not a protocol",
			"elsewhere/U.r1cs": "u",
		})
		// A protocol's directory may be a link to one: it is listed, not
		// left out as a file would be. Here the export is outside.
		gamma := t.TempDir()
		if err := os.Rename(filepath.Join(dir, "elsewhere"), filepath.Join(gamma, "export")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(gamma, "export"), filepath.Join(dir, "gamma")); err != nil {
			t.Fatal(err)
		}
		circuits, err := CircuitsIn(dir)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, c := range circuits {
			got = append(got, strings.Join([]string{c.Name, c.Protocol, c.PK, c.VK}, " "))
		}
		want := []string{
			"alpha.V alpha alpha/V.pk alpha/V.vk",
			"alpha.W alpha alpha/W.pk alpha/W.vk",
			"alpha.X alpha alpha/keys/x.pk alpha/keys/x.vk",
			"beta.Y beta beta/YPK.key beta/YVK.key",
			"beta.Z beta beta/ZPK.key beta/ZVK.key",
			"gamma.U gamma gamma/UPK.key gamma/UVK.key",
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("CircuitsIn gave\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if circuits[0].R1CS != filepath.Join(dir, "alpha", "V.r1cs") {
			t.Fatalf("alpha.V's constraint system is at %s", circuits[0].R1CS)
		}
	})
	t.Run("one protocol's circuits, as before", func(t *testing.T) {
		circuits, err := CircuitsIn(layout(t, map[string]string{"X.r1cs": "x", "empty/notes.txt": "no circuits here"}))
		if err != nil || len(circuits) != 1 || circuits[0].Name != "X" || circuits[0].Protocol != "" || circuits[0].PK != "XPK.key" {
			t.Fatalf("CircuitsIn of one protocol's circuits: %+v, %v", circuits, err)
		}
	})
	t.Run("a protocol's circuits beside a link to nothing", func(t *testing.T) {
		dir := layout(t, map[string]string{"X.r1cs": "x"})
		if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "latest")); err != nil {
			t.Fatal(err)
		}
		if circuits, err := CircuitsIn(dir); err != nil || len(circuits) != 1 || circuits[0].Name != "X" {
			t.Fatalf("CircuitsIn of a protocol's circuits beside a link to nothing: %+v, %v", circuits, err)
		}
	})
	for _, name := range []string{"Y.r1cs", ManifestFile} {
		t.Run("a protocol's "+name+" a link to nothing", func(t *testing.T) {
			dir := layout(t, map[string]string{"X.r1cs": "x"})
			if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			if circuits, err := CircuitsIn(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("CircuitsIn of a protocol whose %s is a link to nothing: %+v, %v; want it refused", name, circuits, err)
			}
		})
	}
	t.Run("a link to nothing among protocols' directories", func(t *testing.T) {
		dir := layout(t, map[string]string{"alpha/X.r1cs": "x"})
		if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "beta")); err != nil {
			t.Fatal(err)
		}
		if circuits, err := CircuitsIn(dir); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "a protocol's directory perhaps left out") {
			t.Fatalf("CircuitsIn of protocols' directories beside a link to nothing: %+v, %v; want it refused, as a protocol's perhaps left out", circuits, err)
		}
	})
	t.Run("circuits beside a link to a directory of circuits", func(t *testing.T) {
		dir := layout(t, map[string]string{"X.r1cs": "x"})
		if err := os.Symlink(layout(t, map[string]string{"Y.r1cs": "y"}), filepath.Join(dir, "alpha")); err != nil {
			t.Fatal(err)
		}
		if circuits, err := CircuitsIn(dir); err == nil || !strings.Contains(err.Error(), "holds circuits, and so does") {
			t.Fatalf("CircuitsIn: %+v, %v", circuits, err)
		}
	})
	for _, c := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"circuits beside a protocol's directory", map[string]string{"X.r1cs": "x", "alpha/Y.r1cs": "y"}, "holds circuits, and so does"},
		{"circuits in a directory in a protocol's", map[string]string{"alpha/X.r1cs": "x", "alpha/old/Old.r1cs": "o"}, "holds circuits, and so does"},
		{"a protocol named with a dot", map[string]string{"a.b/X.r1cs": "x", "a/b.X.r1cs": "y"}, "a protocol's directory is named for it"},
		{"the same constraint system in two protocols", map[string]string{"alpha/X.r1cs": "same", "beta/Y.r1cs": "same"}, "are the same constraint system"},
		{"a directory of no circuits among protocols'", map[string]string{"alpha/X.r1cs": "x", "beta/notes.txt": "none"}, "no .r1cs files in"},
		{"a protocol not named as one", map[string]string{"-alpha/X.r1cs": "x"}, "a protocol's directory is named for it"},
		{"a circuit's name too long with its protocol's", map[string]string{strings.Repeat("p", 40) + "/" + strings.Repeat("C", 30) + ".r1cs": "x"}, "a circuit name must be"},
		{"no circuits at all", map[string]string{"notes.txt": "none"}, "nor a protocol's directory of them"},
		{"a protocol's manifest naming another circuit", map[string]string{"alpha/X.r1cs": "x", "alpha/keys.json": `{"Y":{"pk":"Y.pk","vk":"Y.vk"}}`}, "has no keys for X"},
	} {
		t.Run(c.name, func(t *testing.T) {
			circuits, err := CircuitsIn(layout(t, c.files))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("CircuitsIn: %+v, %v; want %q", circuits, err, c.want)
			}
			if strings.Contains(err.Error(), "<nil>") {
				t.Fatalf("CircuitsIn: %v, a refusal giving no error as its reason", err)
			}
		})
	}
}
