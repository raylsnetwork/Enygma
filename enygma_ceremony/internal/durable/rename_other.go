//go:build !linux && !darwin && !windows

package durable

import "errors"

// RenameNew fails closed on platforms without a supported no-replace rename.
func RenameNew(from, to string) error { return errors.ErrUnsupported }
