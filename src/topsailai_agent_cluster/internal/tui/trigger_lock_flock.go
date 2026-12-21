//go:build unix && !solaris && !aix

package tui

import (
	"errors"
	"os"
	"syscall"
)

// lockTriggerFile takes a non-blocking exclusive flock on file.
//
// It reports false with a nil error when another open file description already
// holds the lock, so the caller can skip the trigger without treating contention
// as a failure. The kernel releases the lock when the holding process dies, so a
// crashed watch cannot leave the trigger path blocked.
func lockTriggerFile(file *os.File) (bool, error) {
	err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return false, nil
	}
	return false, err
}

// unlockTriggerFile releases the flock held on file.
func unlockTriggerFile(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
}
