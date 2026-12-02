// Package keygate stops a deploy or init from sending anything to a chain
// that is not a local development chain until the repository's production
// key check, scripts/verify_production_keys.sh, has verified the module's
// installed keys against its approved setup ceremony seals.
package keygate

import (
	"bytes"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// localChainIDs are a local development chain's chain ids: the 1337 the
// repository's configs and Hardhat node use, and Hardhat's default, 31337.
var localChainIDs = []int64{1337, 31337}

// IsLoopback reports whether host names this machine: localhost, or a
// loopback address.
func IsLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	return ip != nil && ip.IsLoopback()
}

// IsLocal reports whether a deploy or init sending to host targets a local
// development chain: host is a loopback host, and the node there answers
// eth_chainId (chainID) with a local chain id. A loopback port can forward
// to any chain, so the node's answer decides; it is asked only for a
// loopback host.
func IsLocal(host string, chainID func() (*big.Int, error)) (bool, error) {
	if !IsLoopback(host) {
		return false, nil
	}
	id, err := chainID()
	if err != nil {
		return false, fmt.Errorf("read the chain id of the node at %s: %w", host, err)
	}
	return id.IsInt64() && slices.Contains(localChainIDs, id.Int64()), nil
}

// Script is the production key check's path in the repository at repoRoot.
func Script(repoRoot string) string {
	return filepath.Join(repoRoot, "scripts", "verify_production_keys.sh")
}

// Run runs the production key check with args, its output on stderr. When it
// fails, the error ends with its last line of output other than go run's
// "exit status N", which names what it refused. The tests replace it.
var Run = func(repoRoot string, args ...string) error {
	var out bytes.Buffer
	cmd := exec.Command("bash", append([]string{Script(repoRoot)}, args...)...)
	cmd.Stdout = io.MultiWriter(os.Stderr, &out)
	cmd.Stderr = cmd.Stdout
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("scripts/verify_production_keys.sh %s: %w: %s", strings.Join(args, " "), err, lastLine(out.String()))
	}
	return nil
}

// Require returns nil for a local development chain (IsLocal). For any other
// target it runs the production key check for module, and returns an error
// unless the check passed.
func Require(repoRoot, module, host string, chainID func() (*big.Int, error)) error {
	local, err := IsLocal(host, chainID)
	if err != nil || local {
		return err
	}
	fmt.Printf("%s is not a local development chain: verifying %s's keys against the approved ceremony seals...\n", host, module)
	if err := Run(repoRoot, module); err != nil {
		return refusal(host, err)
	}
	return nil
}

// VerifiedKeys returns "" for a local development chain (IsLocal). For any
// other target it runs the production key check for module, then module's
// export from the verified keys, and returns the new directory holding the
// verifying-key JSON files the export wrote: the only keys an init may
// register there. The caller removes the directory.
func VerifiedKeys(repoRoot, module, export, host string, chainID func() (*big.Int, error)) (string, error) {
	local, err := IsLocal(host, chainID)
	if err != nil || local {
		return "", err
	}
	fmt.Printf("%s is not a local development chain: verifying %s's keys against the approved ceremony seals and exporting them...\n", host, module)
	dir, err := os.MkdirTemp("", "verified-vks-")
	if err != nil {
		return "", err
	}
	if err := Run(repoRoot, module, export, dir); err != nil {
		_ = os.RemoveAll(dir)
		return "", refusal(host, err)
	}
	return dir, nil
}

// lastLine returns output's last line that is not go run's "exit status N".
func lastLine(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if !strings.HasPrefix(lines[i], "exit status ") {
			return lines[i]
		}
	}
	return ""
}

// refusal is the error a gate returns when the production key check fails.
func refusal(host string, err error) error {
	return fmt.Errorf("refusing to send anything to %s, which is not a local development chain (loopback host, chain id 1337 or 31337), with keys the setup ceremony's seals do not verify: %w", host, err)
}
