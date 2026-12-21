//go:build !unix && !windows

package tui

import "os"

// lockTriggerFile reports that this platform has no operating-system file lock.
//
// The single-run guarantee cannot be honoured without one, so the caller skips
// the trigger with a diagnostic instead of running it unlocked. Running unlocked
// would silently allow the duplicate trigger this lock exists to prevent.
func lockTriggerFile(*os.File) (bool, error) {
	return false, errTriggerLockUnsupported
}

// unlockTriggerFile is unreachable because no lock is ever taken here.
func unlockTriggerFile(*os.File) error {
	return errTriggerLockUnsupported
}
