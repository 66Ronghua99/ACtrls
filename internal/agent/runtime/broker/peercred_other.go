//go:build !darwin && !linux

package broker

import (
	"fmt"
	"net"
	"os"
)

func verifyPeerUID(_ net.Conn) error {
	return fmt.Errorf("peer UID verification is not supported on this platform")
}

func flockExclusive(_ *os.File, _ bool) error {
	return fmt.Errorf("advisory file locking is not supported on this platform")
}

func funlock(_ *os.File) error {
	return nil
}

func openNoFollow0600(path string, flags int) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("refusing to open symlink %q", path)
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("refusing to open non-regular file %q", path)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
