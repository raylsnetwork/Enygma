package main

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/internal/durable"
)

// contributeByHand contributes to the file at in, writing out:
// ceremony.Contribute, but for a test that replaces in as it is read.
var contributeByHand = ceremony.Contribute

// contribute adds this machine's randomness to a state handed over by hand.
func contribute(fs *flag.FlagSet) func([]string, io.Writer) error {
	in := fs.String("in", "", "the latest state, as the coordinator hands it to you")
	out := fs.String("out", "", "where to write your contribution (must not exist)")
	prev := fs.String("prev", "", "the sha256 the state handed to you must have, such as the latest one a copy of the transcript you checked ends at: any other is refused")
	srsPin := fs.String("srs-sha256", "", "a Phase 2: the sha256 of the SRS announced for it; a state that is not a Phase 2 on that SRS is refused before any randomness is drawn")
	return func(args []string, w io.Writer) error {
		if *in == "" || *out == "" || len(args) != 0 {
			return fmt.Errorf("%w: contribute takes -in and -out", errUsage)
		}
		if err := emptyGiven(fs, "prev", "srs-sha256"); err != nil {
			return err
		}
		want, err := sha256List(*prev)
		if err != nil || len(want) > 1 {
			return fmt.Errorf("%w: -prev is one sha256", errUsage)
		}
		wantSRS, err := sha256List(*srsPin)
		if err != nil || len(wantSRS) > 1 {
			return fmt.Errorf("%w: -srs-sha256 is one sha256", errUsage)
		}
		if err := mustBeNew(*out); err != nil {
			return err
		}
		// What the state is, before the minutes a contribution takes, to
		// compare with the announcement (audit H1), and refused on its pins
		// at once, before anything is copied.
		f, err := os.Open(*in)
		if err != nil {
			return err
		}
		st, err := f.Stat()
		var info ceremony.Info
		if err == nil {
			info, err = ceremony.Describe(f, st.Size())
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("%s: %w", *in, err)
		}
		if len(wantSRS) == 1 && (info.Kind != ceremony.KindPhase2 || info.SRS != wantSRS[0]) {
			return fmt.Errorf("%s is %s, not a Phase 2 on the SRS of sha256 %x given (-srs-sha256): not contributing", *in, describe(info), wantSRS[0])
		}
		fmt.Fprintf(w, "%s is %s; compare with the announcement.\n%s", *in, describe(info), provenance(info))
		if len(want) == 1 && info.Hash != want[0] {
			return fmt.Errorf("%s has sha256 %x, not the %x given (-prev): not contributing", *in, info.Hash, want[0])
		}
		// Then copied where only this program writes, beside -out, and
		// contributed to there, the copy holding the sha256 described: a
		// file replaced meanwhile changes nothing. The contribution, made
		// there too, appears at -out only once every check has passed (the
		// second review, 10).
		work, err := contributionWork(filepath.Dir(*out))
		if err != nil {
			return err
		}
		keep := false // a contribution checked that could not be put at -out: kept, and said where
		defer func() {
			if !keep {
				_ = os.RemoveAll(work) // the copy, and a contribution not published
			}
		}()
		state, made := filepath.Join(work, "in"), filepath.Join(work, "out")
		copied, err := copyFile(*in, state, 0o600)
		if err != nil {
			return fmt.Errorf("%s: %w", *in, err)
		}
		if copied != info.Hash {
			return fmt.Errorf("%s changed after it was described: it had sha256 %x as described, and %x copied: not contributing", *in, info.Hash, copied)
		}
		fmt.Fprintln(w, "Contributing. Your randomness comes from this machine's operating system and is gone when this exits.")
		r, err := contributeByHand(state, made)
		if err != nil {
			return err
		}
		// The input's sha256 is that of the bytes contributed to (audit M3):
		// a decoy handed over by hand is found here, not after the fact.
		if len(want) == 1 && r.In != want[0] {
			return fmt.Errorf("%s has sha256 %x, not the %x given (-prev): nothing to publish", *in, r.In, want[0])
		}
		// And they are the bytes described above, and checked against
		// -srs-sha256: the copy changed meanwhile is found here.
		if r.In != info.Hash {
			return fmt.Errorf("%s changed while it was contributed to: it had sha256 %x as described, and %x contributed to: nothing to publish",
				*in, info.Hash, r.In)
		}
		// If hard links are unavailable, copy beside -out, verify and sync
		// the copy, then rename it only if -out is still unused. A crash
		// during copying leaves the checked original and no partial -out.
		if err := link(made, *out); err != nil {
			// The original is the recovery copy if the destination volume
			// cannot publish, or power is lost during the copy.
			if syncErr := errors.Join(durable.SyncDir(work), durable.SyncDir(filepath.Dir(work))); syncErr != nil {
				fmt.Fprintf(w, "WARNING: the private work directory %s could not be synced (%v); a crash may lose the recovery copy.\n", work, syncErr)
			}
			if !errors.Is(err, os.ErrExist) {
				err = publishCopy(made, *out, r.Hash)
			}
			if err != nil {
				keep = true
				return fmt.Errorf("writing %s: %w: work file %s, expected contribution sha256 %x: verify it before handing it over; keep %s until the handoff is verified", *out, err, made, r.Hash, work)
			}
		}
		// In place: a directory that will not sync (some shares) is said,
		// and the receipt printed all the same.
		if err := syncOut(filepath.Dir(*out)); err != nil {
			keep = true
			fmt.Fprintf(w, "WARNING: %s is written, but its directory could not be synced (%v): it may not last a crash. The checked original is kept at %s; verify the handoff before removing %s.\n", *out, err, made, work)
		}
		fmt.Fprintf(w, "Wrote %s to %s\n", describe(r.Info), *out)
		fmt.Fprint(w, provenance(r.Info))
		fmt.Fprintf(w, "  on top of sha256 %x\n", r.In)
		fmt.Fprintf(w, "  your contribution sha256 %x  <- publish this yourself, where the coordinator has no say\n", r.Hash)
		fmt.Fprint(w, checkAdvice(r.Hash, r.Kind, nil))
		return nil
	}
}

// contributionWork keeps the checked original beside the output when the
// volume supports private directories, otherwise in local temporary storage.
func contributionWork(parent string) (string, error) {
	dir, err := privateTemp(parent, ".contribute-")
	if errors.Is(err, errors.ErrUnsupported) {
		return privateTemp(os.TempDir(), ".contribute-")
	}
	return dir, err
}

// publishCopy makes a complete copy beside out. Only a no-replace rename
// can make it visible at out, even on a volume that has no hard links.
func publishCopy(from, out string, want [32]byte) error {
	temp := filepath.Join(filepath.Dir(out), ".contribute-publish-"+rand.Text())
	got, err := copyFile(from, temp, 0o644)
	if err != nil {
		return err
	}
	if got != want {
		err = fmt.Errorf("the copy has sha256 %x, not the contribution's", got)
	} else if err = renameContribution(temp, out); err == nil {
		return nil
	}
	return errors.Join(err, os.Remove(temp))
}

// These operations are replaced by tests of failures at each publication step.
var (
	link               = linkContribution
	renameContribution = durable.RenameNew
	syncOut            = durable.SyncDir
)

// copyFile copies the file at from to a new file at to, of mode perm,
// synced, and returns the sha256 of what it copied. A copy that fails is
// removed: no part of it is left at to.
func copyFile(from, to string, perm os.FileMode) ([32]byte, error) {
	src, err := os.Open(from)
	if err != nil {
		return [32]byte{}, err
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return [32]byte{}, err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(dst, h), src)
	if err == nil && perm&0o044 == 0o044 {
		err = durable.Readable(dst) // perm, whatever the umask (audit I19)
	}
	if err == nil {
		err = dst.Sync()
	}
	if err = errors.Join(err, dst.Close()); err != nil {
		return [32]byte{}, errors.Join(err, os.Remove(to))
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, nil
}
