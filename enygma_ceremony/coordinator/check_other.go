//go:build !(darwin || linux || freebsd || dragonfly)

package coordinator

import "errors"

// New refuses to run a coordinator on these platforms before a check can be
// started; keep the worker entrypoint explicit if it is invoked directly.
func setCheckMemoryLimit(int64) error {
	return errors.New("hard contribution check memory limits are unsupported on this platform")
}
