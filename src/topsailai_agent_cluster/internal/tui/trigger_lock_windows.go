//go:build windows

package tui

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// lockTriggerFile takes a non-blocking exclusive lock on the first byte of file.
//
// Windows has no flock, so the same guarantee is taken through LockFileEx with
// the fail-immediately flag. It reports false with a nil error when another
// process already holds the lock, so the caller can skip the trigger without
// treating contention as a failure. The kernel releases the lock when the
// holding process dies, so a crashed watch cannot leave the trigger path
// blocked.
func lockTriggerFile(file *os.File) (bool, error) {
	var overlapped windows.Overlapped
	err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &overlapped)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	return false, err
}

// unlockTriggerFile releases the lock held on file.
func unlockTriggerFile(file *os.File) error {
	var overlapped windows.Overlapped
	return windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, &overlapped)
}
