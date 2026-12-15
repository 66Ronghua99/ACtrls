//go:build darwin

package broker

import (
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

func verifyPeerUID(conn net.Conn) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("expected unix connection, got %T", conn)
	}
	rawConn, err := uc.SyscallConn()
	if err != nil {
		return fmt.Errorf("get unix syscall conn: %w", err)
	}
	var cred *unix.Xucred
	var sockErr error
	if ctrlErr := rawConn.Control(func(fd uintptr) {
		cred, sockErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); ctrlErr != nil {
		return fmt.Errorf("control unix conn: %w", ctrlErr)
	}
	if sockErr != nil {
		return fmt.Errorf("getsockopt LOCAL_PEERCRED: %w", sockErr)
	}
	if cred == nil {
		return fmt.Errorf("empty LOCAL_PEERCRED result")
	}
	expectedUID := os.Getuid()
	if int(cred.Uid) != expectedUID {
		return fmt.Errorf("peer UID mismatch: got %d, want %d", cred.Uid, expectedUID)
	}
	return nil
}

func flockExclusive(f *os.File, blocking bool) error {
	how := unix.LOCK_EX
	if !blocking {
		how |= unix.LOCK_NB
	}
	return unix.Flock(int(f.Fd()), how)
}

func funlock(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_UN)
}

func openNoFollow0600(path string, flags int) (*os.File, error) {
	f, err := os.OpenFile(path, flags|unix.O_NOFOLLOW, 0o600)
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
