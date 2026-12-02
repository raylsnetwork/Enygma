package transcript

import (
	"bufio"
	"fmt"
	"os"

	"enygma_ceremony/ceremony"
)

// CheckPhase2Prefix verifies the numbered state files in dir from a trusted
// start through the exact input offered to a contributor. An index-zero
// input is authenticated by its own digest and requires no directory.
func CheckPhase2Prefix(dir string, input ceremony.Info, genesis [32]byte, maxBytes int64) error {
	if maxBytes < 1 {
		return fmt.Errorf("the Phase 2 history's byte limit must be positive")
	}
	if input.Kind != ceremony.KindPhase2 {
		return fmt.Errorf("expected a Phase 2 state, got %s", input.Kind)
	}
	if input.Index == 0 {
		if input.Hash != genesis {
			return fmt.Errorf("state-0 has sha256 %x, not the pinned Phase 2 start %x", input.Hash, genesis)
		}
		return nil
	}
	if dir == "" {
		return fmt.Errorf("state %d needs the directory containing the Phase 2 prefix", input.Index)
	}
	if input.Index > MaxEntries {
		return fmt.Errorf("state %d exceeds the prefix limit of %d contributions", input.Index, MaxEntries)
	}
	prefix := ceremony.NewPhase2Prefix(genesis)
	remaining := maxBytes
	for i := uint32(0); i <= input.Index; i++ {
		path := Path(dir, i)
		listed, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !listed.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular state file", path)
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		st, err := f.Stat()
		if err == nil {
			if !os.SameFile(listed, st) || st.Size() > min(int64(ceremony.DefaultMaxState), remaining) {
				err = fmt.Errorf("state file changed or exceeds the verification size limits")
			} else {
				remaining -= st.Size()
				err = prefix.Advance(bufio.NewReaderSize(f, 1<<20), st.Size())
			}
		}
		f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	if !prefix.Matches(input) {
		return fmt.Errorf("verified prefix does not end at the offered state %d of sha256 %x", input.Index, input.Hash)
	}
	return nil
}
