package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// checkSealACL checks the actual file or directory's ACL, including ACEs
// inherited by files that can be opened without listing their parent.
func checkSealACL(t *testing.T, path string, public bool) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		t.Fatalf("%s: missing DACL: %v", path, err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	var owner, readers bool
	for i := uint16(0); i < acl.AceCount; i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, uint32(i), &ace); err != nil {
			t.Fatal(err)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Fatalf("%s: unexpected access rule: %s", path, sd.String())
		}
		switch {
		case sid.Equals(user.User.Sid):
			owner = ace.Mask&windows.FILE_GENERIC_WRITE == windows.FILE_GENERIC_WRITE
		case sid.IsWellKnown(windows.WinWorldSid):
			readers = true
			if ace.Mask != windows.FILE_GENERIC_READ|windows.FILE_GENERIC_EXECUTE {
				t.Fatalf("%s: unexpected public rights: %s", path, sd.String())
			}
		default:
			t.Fatalf("%s: unexpected SID: %s", path, sd.String())
		}
	}
	if !owner || readers != public {
		t.Fatalf("%s: public=%v, want %v and owner access: %s", path, readers, public, sd.String())
	}
}

type inspectSealProgress func([]byte) (int, error)

func (f inspectSealProgress) Write(b []byte) (int, error) { return f(b) }

// TestWindowsSealPublication runs both phases by hand on NTFS, inspects
// the active staging ACL in a shared parent, then checks the installed
// keys against their record and the rights inherited by the actual files.
func TestWindowsSealPublication(t *testing.T) {
	dir, shared, r1cs := t.TempDir(), t.TempDir(), cubic(t)
	if err := publishTree(shared); err != nil {
		t.Fatal(err)
	}
	checkSealACL(t, shared, true)
	p1, p1next, srs := filepath.Join(dir, "p1"), filepath.Join(dir, "p1-next"), filepath.Join(dir, "srs")
	p2, p2next := filepath.Join(dir, "p2"), filepath.Join(dir, "p2-next")
	cli := func(args ...string) {
		t.Helper()
		if code, out, err := runCommand(args...); code != 0 {
			t.Fatalf("%v: exit %d\n%s%s", args, code, out, err)
		}
	}
	cli("phase1-new", "-size", "8", "-out", p1)
	cli("contribute", "-in", p1, "-out", p1next)
	beacon := strings.Repeat("ad", 32)
	cli("phase1-seal", "-rehearsal", "-unverified-beacon", beacon, "-head", sha256Hex(t, p1next), "-out", srs, p1next)
	src := []string{"-rehearsal", "-ceremony", "test", "-r1cs", r1cs, "-circuits", "Cubic", "-srs", srs, "-srs-sha256", sha256Hex(t, srs)}
	cli(append([]string{"phase2-new", "-out", p2}, src...)...)
	cli("contribute", "-in", p2, "-out", p2next, "-srs-sha256", sha256Hex(t, srs))

	keys := filepath.Join(shared, "keys")
	inspected := false
	w := inspectSealProgress(func(b []byte) (int, error) {
		if !inspected && bytes.HasPrefix(b, []byte("SRS ")) {
			dirs, err := filepath.Glob(filepath.Join(shared, ".keys.partial-*"))
			if err != nil || len(dirs) != 1 {
				t.Fatalf("expected a single active staging directory: %v, %v", dirs, err)
			}
			checkSealACL(t, dirs[0], false)
			probe := filepath.Join(dirs[0], "probe")
			if err := os.WriteFile(probe, []byte("incomplete"), 0o644); err != nil {
				t.Fatal(err)
			}
			checkSealACL(t, probe, false)
			if err := os.Remove(probe); err != nil {
				t.Fatal(err)
			}
			inspected = true
		}
		return len(b), nil
	})
	args := append([]string{"phase2-seal", "-head", sha256Hex(t, p2next), "-unverified-beacon", beacon, "-keys", keys}, src...)
	var stderr bytes.Buffer
	if code := runFixtureCLI(append(args, p2next), w, &stderr); code != 0 || !inspected {
		t.Fatalf("phase2-seal: exit %d, inspected staging=%v\n%s", code, inspected, &stderr)
	}
	recordPath := filepath.Join(keys, phase2SealFile)
	checkSealACL(t, keys, true)
	checkSealACL(t, recordPath, true)
	var record sealRecord
	if err := json.Unmarshal(readFile(t, recordPath), &record); err != nil || len(record.Circuits) != 1 {
		t.Fatalf("invalid published seal record: %+v, %v", record, err)
	}
	c := record.Circuits[0]
	for path, want := range map[string]string{c.PK: c.PKHash, c.VK: c.VKHash} {
		checkSealACL(t, filepath.Join(keys, path), true)
		if got := sha256Hex(t, filepath.Join(keys, path)); got != want {
			t.Fatalf("%s: published sha256 %s, record says %s", path, got, want)
		}
	}
	// Create an empty destination after all the command's preflight
	// checks. MoveFileEx must leave it intact and retain the sealed bundle.
	raced := filepath.Join(shared, "raced")
	rename := renameKeys
	defer func() { renameKeys = rename }()
	renameKeys = func(from, to string) error {
		if err := os.Mkdir(to, 0o755); err != nil {
			t.Fatal(err)
		}
		return rename(from, to)
	}
	args = append([]string{"phase2-seal", "-head", sha256Hex(t, p2next), "-unverified-beacon", beacon, "-keys", raced}, src...)
	code, out, message := runCommand(append(args, p2next)...)
	entries, err := os.ReadDir(raced)
	if code == 0 || err != nil || len(entries) != 0 || !strings.Contains(message, "the seal is complete in") {
		t.Fatalf("rename onto empty directory: exit %d, found %v, %v\n%s%s", code, entries, err, out, message)
	}
	records, err := filepath.Glob(filepath.Join(shared, ".raced.partial-*", phase2SealFile))
	if err != nil || len(records) != 1 {
		t.Fatalf("expected the complete seal kept after failed rename, got %v: %v", records, err)
	}

}
