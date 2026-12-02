package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"unsafe"

	"enygma_ceremony/internal/durable"

	"golang.org/x/sys/windows"
)

// A same-volume, write-through rename publishes the bundle under -keys.
var renameKeys = durable.RenameNew

// sealACL grants the running account full access, inherited by files and
// subdirectories. The protected DACL excludes all grants from the parent.
func sealACL(public bool) (*windows.SECURITY_DESCRIPTOR, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	rights := "D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")"
	if public {
		rights += "(A;OICI;FRFX;;;WD)" // Everyone may read files and traverse directories.
	}
	return windows.SecurityDescriptorFromString(rights)
}

// privateTemp applies the private ACL at creation: chmod after MkdirTemp
// would leave a window where a shared parent granted access to the seal.
func privateTemp(parent, prefix string) (string, error) {
	dir, err := os.Open(parent)
	if err != nil {
		return "", err
	}
	var flags uint32
	err = windows.GetVolumeInformationByHandle(windows.Handle(dir.Fd()), nil, 0, nil, nil, &flags, nil, 0)
	if err = errors.Join(err, dir.Close()); err != nil {
		return "", err
	}
	if flags&windows.FILE_PERSISTENT_ACLS == 0 {
		return "", fmt.Errorf("%s cannot provide an owner-only directory: %w", parent, errors.ErrUnsupported)
	}
	sd, err := sealACL(false)
	if err != nil {
		return "", err
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	for {
		path := filepath.Join(parent, prefix+rand.Text())
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return "", err
		}
		err = windows.CreateDirectory(name, &sa)
		if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			continue
		}
		if err != nil {
			return "", &os.PathError{Op: "create private directory", Path: path, Err: err}
		}
		return path, nil
	}
}

// linkContribution declines a hard link because it would retain the
// private staging ACL. The verified copy inherits the output parent's ACL.
func linkContribution(from, to string) error { return errors.ErrUnsupported }

// publishTree installs the inheritable public read ACL only after the keys
// and record have been written and flushed. SetNamedSecurityInfo propagates
// the ACEs to existing descendants. Windows does not flush directory handles.
func publishTree(dir string) error {
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular seal file", path)
		}
		return nil
	}); err != nil {
		return err
	}
	sd, err := sealACL(true)
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}
