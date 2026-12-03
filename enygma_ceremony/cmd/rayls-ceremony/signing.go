package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"

	"enygma_ceremony/transcript"
)

// defaultSignKey is the public half of the key the ceremony's coordinator
// signs its acceptances with, in hex, set as defaultURL is (-X
// main.defaultSignKey=...; ADR 0009): join takes no other, verify checks
// with it, and coordinate and append sign with no other.
var defaultSignKey string

// builtKey is defaultSignKey, parsed; nil when the program was built with
// none.
func builtKey() (ed25519.PublicKey, error) {
	if defaultSignKey == "" {
		return nil, nil
	}
	key, err := transcript.ParseKey(defaultSignKey)
	if err != nil {
		return nil, fmt.Errorf("the signing key this program was built with: %w", err)
	}
	return key, nil
}

// keyFlag declares -name, a signing key's public half in hex, defaulting
// to the one the program was built with, and returns its reader: nil when
// it is empty.
func keyFlag(fs *flag.FlagSet, name, usage string) func() (ed25519.PublicKey, error) {
	v := fs.String(name, defaultSignKey, usage+" (the one this program was built for, if any)")
	return func() (ed25519.PublicKey, error) {
		if *v == "" {
			return nil, nil
		}
		key, err := transcript.ParseKey(*v)
		if err != nil {
			return nil, fmt.Errorf("%w: -%s: %v", errUsage, name, err)
		}
		return key, nil
	}
}

// verificationKey reads the operator's choice before reading the transcript.
// Removing signatures from an archive must never select unsigned verification.
func verificationKey(fs *flag.FlagSet, rehearsal *bool, allowUnsigned bool) (func() (ed25519.PublicKey, error), *bool) {
	read := keyFlag(fs, "key", "the announced public key: every contribution must be signed with it")
	unsigned := new(bool)
	if allowUnsigned {
		fs.BoolVar(unsigned, "unsigned", false, "verify an archived unsigned transcript")
	}
	return func() (ed25519.PublicKey, error) {
		if *unsigned {
			if flagGiven(fs, "key") {
				return nil, fmt.Errorf("%w: choose either -key or -unsigned", errUsage)
			}
			return nil, nil
		}
		key, err := read()
		if err == nil && key == nil && !*rehearsal {
			if allowUnsigned {
				return nil, fmt.Errorf("%w: give -key <the announced public key>, or -unsigned for a phase announced as unsigned", errUsage)
			}
			return nil, fmt.Errorf("%w: give -key <the announced public key>", errUsage)
		}
		return key, err
	}, unsigned
}

func flagGiven(fs *flag.FlagSet, names ...string) bool {
	var given bool
	fs.Visit(func(f *flag.Flag) { given = given || slices.Contains(names, f.Name) })
	return given
}

func checkUnsigned(t transcript.Transcript) error {
	for _, e := range t.Contributions {
		if e.Sig != "" || e.Round != 0 {
			return fmt.Errorf("contribution %d carries a signature or signing round: check it with the announced key", e.Index)
		}
	}
	return nil
}

// seedPrefix opens a signing key's file, before its seed in hex: the seed is
// 64 hex digits too, as the public key is, and with it could be taken for
// the public key and published (CEREMONY_SIGN_KEY refuses it).
const seedPrefix = "ed25519-seed:"

// signingKey makes the key a coordinator signs its acceptances with (ADR
// 0009): its private half into a new file only its owner can read, and its
// public half printed, for the announcement and the release.
func signingKey(fs *flag.FlagSet) func([]string, io.Writer) error {
	out := fs.String("out", "", "a new file to write the key into, readable by its owner alone; the coordinator's host reads it (coordinate -sign-key)")
	return func(args []string, w io.Writer) error {
		if *out == "" || len(args) != 0 {
			return fmt.Errorf("%w: signing-key takes -out", errUsage)
		}
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(f, seedPrefix+hex.EncodeToString(priv.Seed()))
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return errors.Join(err, os.Remove(*out))
		}
		fmt.Fprintf(w, "Wrote the signing key to %s: keep it on the coordinator's host alone, and a copy offline.\n"+
			"Its public half, to announce, and to set as the repository variable CEREMONY_SIGN_KEY before tagging the release:\n%x\n", *out, []byte(pub))
		return nil
	}
}

// readSigningKey reads the key a coordinator signs with from path, as
// signing-key wrote it. On a system with Unix permissions it refuses a file
// anyone but its owner can read or write: whoever reads the key can sign
// acceptances as the coordinator.
func readSigningKey(path string) (ed25519.PrivateKey, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s can be read or written by others (mode %o): whoever reads it can sign as the coordinator; chmod 600 it", path, fi.Mode().Perm())
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<10))
	if err != nil {
		return nil, err
	}
	text, ok := strings.CutPrefix(strings.TrimSpace(string(data)), seedPrefix)
	seed, err := hex.DecodeString(text)
	if !ok || err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s is not a signing key as rayls-ceremony signing-key writes one", path)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// signingKeyFlag declares -sign-key FILE, for coordinate and append, and
// returns its reader: nil when not given. The key must be the one the
// program was built with, when it was built with one.
func signingKeyFlag(fs *flag.FlagSet, required bool) func(w io.Writer) (ed25519.PrivateKey, error) {
	path := fs.String("sign-key", "", "the coordinator's private signing key file (see signing-key)")
	return func(w io.Writer) (ed25519.PrivateKey, error) {
		built, err := builtKey()
		if err != nil {
			return nil, err
		}
		if *path == "" {
			if built != nil {
				return nil, fmt.Errorf("%w: this program was built for the signing key %x: give -sign-key, the file holding it", errUsage, []byte(built))
			}
			if required {
				return nil, fmt.Errorf("%w: give -sign-key with the coordinator's private key file", errUsage)
			}
			return nil, nil
		}
		key, err := readSigningKey(*path)
		if err != nil {
			return nil, err
		}
		pub := key.Public().(ed25519.PublicKey)
		if built != nil && !pub.Equal(built) {
			return nil, fmt.Errorf("%s holds the signing key %x, not %x, the one this program was built for and participants take", *path, []byte(pub), []byte(built))
		}
		fmt.Fprintf(w, "Signing each accepted contribution with the key %x: it must be the one announced.\n", []byte(pub))
		return key, nil
	}
}
