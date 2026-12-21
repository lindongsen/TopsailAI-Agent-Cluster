//go:build solaris || aix

package tui

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// lockTriggerFile takes a non-blocking exclusive fcntl lock on file.
//
// Solaris and AIX have no flock system call, so the same guarantee is taken
// through fcntl. It reports false with a nil error when another process already
// holds the lock, so the caller can skip the trigger without treating contention
// as a failure. The kernel releases the lock when the holding process dies, so a
// crashed watch cannot leave the trigger path blocked.
func lockTriggerFile(file *os.File) (bool, error) {
	lock := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekStart, Start: 0, Len: 0}
	err := syscall.FcntlFlock(file.Fd(), syscall.F_SETLK, &lock)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EAGAIN) {
		return false, nil
	}
	return false, err
}

// unlockTriggerFile releases the fcntl lock held on file.
func unlockTriggerFile(file *os.File) error {
	unlock := syscall.Flock_t{Type: syscall.F_UNLCK, Whence: io.SeekStart, Start: 0, Len: 0}
	return syscall.FcntlFlock(file.Fd(), syscall.F_SETLK, &unlock)
}
