package server

import (
	"errors"
	"net"
	"strings"

	"github.com/ethereum/go-ethereum/rpc"
)

// chainUnavailable is what a bank is told about a call to the relayer's chain
// node that failed for a reason other than a revert.
const chainUnavailable = "the relayer's call to its chain node failed (the cause is in the relayer's log)"

// upstreamText is the text a response gives for err, a failed call to the
// chain node: a revert's reason, which is the request's fault and quotes no
// URL, or chainUnavailable. go-ethereum's transport errors quote the RPC URL,
// and with it a hosted provider's key, so their text is only logged (each
// caller logs err).
func upstreamText(err error) string {
	if isRevertError(err) {
		return err.Error()
	}
	return chainUnavailable
}

// isRevertError reports whether a call to the node failed because it reverted
// (the request's fault) rather than because the node could not run it: a
// network error is never a revert, whatever its text says; then the JSON-RPC
// execution-error code 3, or a node that only says so in its message.
func isRevertError(err error) bool {
	var netErr net.Error
	if errors.As(err, &netErr) {
		return false
	}
	var rpcErr rpc.Error
	if errors.As(err, &rpcErr) && rpcErr.ErrorCode() == 3 {
		return true
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "revert") || strings.Contains(m, "vm exception") ||
		strings.Contains(m, "invalid opcode") || strings.Contains(m, "out of gas")
}
