package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// triggerLockSuffix is the extension of the lock file that guards one trigger
// script. The file is hidden and ends in .lock, so a trigger directory that is
// also a repository ignores it without a second rule.
const triggerLockSuffix = ".lock"

// errTriggerLockUnsupported reports that this platform has no operating-system
// file lock, so the single-run guarantee cannot be honoured. The trigger is
// skipped with a diagnostic instead of running unlocked, because an unlocked
// run would silently allow the duplicate trigger this lock exists to prevent.
var errTriggerLockUnsupported = errors.New("this platform has no operating-system file lock")

// triggerLockPath returns the lock file that guards one trigger script.
//
// The lock lives in the directory of the trigger path, so it follows the
// configurable path instead of a fixed location, and its name is derived from
// the script's own name, so two scripts in one directory do not block each
// other.
func triggerLockPath(script string) string {
	return filepath.Join(filepath.Dir(script), "."+filepath.Base(script)+triggerLockSuffix)
}

// tryLockTriggerPath takes a non-blocking exclusive operating-system lock on
// the lock file beside script.
//
// It returns a release function and true when the lock was acquired, a nil
// release and false when another process already holds it, and an error when
// the lock file cannot be created or locked. The lock is an operating-system
// file lock rather than a hand-written PID file, so the kernel releases it when
// the holding process dies and a crashed watch cannot leave the path blocked.
//
// The lock file is never removed: unlinking it would let a second process
// create a new file at the same path and hold a second lock on a different
// inode, which is exactly the duplicate run this lock prevents. The release
// function is idempotent, so a caller that releases twice cannot unlock a
// descriptor it already closed.
func tryLockTriggerPath(script string) (release func(), acquired bool, err error) {
	path := triggerLockPath(script)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("open trigger lock %q: %w", path, err)
	}
	locked, err := lockTriggerFile(file)
	if err != nil {
		_ = file.Close()
		return nil, false, fmt.Errorf("lock trigger path %q: %w", path, err)
	}
	if !locked {
		_ = file.Close()
		return nil, false, nil
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = unlockTriggerFile(file)
			_ = file.Close()
		})
	}, true, nil
}
