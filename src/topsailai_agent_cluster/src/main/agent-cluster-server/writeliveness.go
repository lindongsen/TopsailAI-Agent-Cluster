package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	serverstorage "topsailai_agent_cluster/internal/storage/server"
)

// writeLivenessProbe is the statement the watchdog uses to prove the database can
// still accept a write.
//
// It writes a PRAGMA rather than a business row, because the probe must not change
// any table the Server serves. PRAGMA user_version is stored in the database header,
// so writing it takes the same write lock a business write takes and fails the same
// way when another holder keeps SHARED. That makes it a faithful probe: it cannot
// succeed while a real write would fail, and it cannot fail while a real write would
// succeed.
const writeLivenessProbe = `PRAGMA user_version = 1`

// errWriteLivenessLost reports that the database stopped accepting writes for
// longer than the configured budget.
var errWriteLivenessLost = errors.New("database stopped accepting writes")

// writeLivenessProbeTimeout bounds one probe attempt.
//
// It must be longer than the driver's busy_timeout, which is 5000ms in the DSN,
// so the driver has room to report the real lock error instead of the probe
// context expiring first. A probe that still expires is not a permanent fault: a
// starved host can hold the driver's busy wait past this bound while the database
// itself is healthy, so the timeout is the transient class and the watchdog
// spends its budget on it instead of ending the process.
const writeLivenessProbeTimeout = 10 * time.Second

// isTransientWriteFailure reports whether an error is the class the watchdog
// waits on instead of ending the process.
//
// Lock contention and a probe timeout are both transient: the first is a holder
// that may release, the second is a probe that could not finish in time, which a
// starved host produces while the database is still healthy. A disk-full,
// read-only-volume or corrupt-file error is unrecoverable, and waiting on it
// would keep the Server running while it cannot persist anything, which is the
// failure this watchdog exists to end. Those errors are returned immediately so
// the process exits without waiting out the budget.
func isTransientWriteFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "locked") || strings.Contains(message, "busy")
}

// runWriteLiveness proves on a fixed interval that the database still accepts a
// write, and reports a lost write capability once the budget is exhausted.
//
// It exists because of a measured production outage. The Server ran for two hours
// and fifty-six minutes while every write failed with SQLITE_BUSY, and the only
// trace was a repeated error log line. Reads kept working, so the API answered and
// the process looked alive, while every state change was silently discarded. A
// Server that cannot write is not serving its purpose, and continuing to run hides
// that from the operator and from any supervisor that only checks liveness.
//
// The budget is the single knob the coding requirement asks for. A zero budget
// disables the watchdog, which is the right choice only when the operator prefers a
// blocked Server to a restarted one. A positive budget bounds how long the process
// may keep running without being able to persist anything.
//
// The probe runs on its own connection from the pool, so it observes the same lock
// state a business write observes. It never retries a probe that failed for a
// non-transient reason, because that class cannot be fixed by waiting.
func runWriteLiveness(ctx context.Context, logger *slog.Logger, store *serverstorage.Store, interval, budget time.Duration) error {
	if budget <= 0 {
		logger.Info("write liveness watchdog disabled", "reason", "budget is zero")
		return nil
	}
	if interval <= 0 {
		interval = time.Second
	}
	logger.Info("write liveness watchdog started", "interval", interval.String(), "budget", budget.String())

	var failingSince time.Time
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}

		// The probe gets its own timeout rather than reusing the interval, so the
		// driver has room to report SQLITE_BUSY instead of the probe context
		// expiring first. A probe that still expires is classified as transient by
		// isTransientWriteFailure, so a starved host spends the budget instead of
		// ending the process on the first timeout.
		probeCtx, cancel := context.WithTimeout(ctx, writeLivenessProbeTimeout)
		_, err := store.DB().ExecContext(probeCtx, writeLivenessProbe)
		cancel()

		if err == nil {
			if !failingSince.IsZero() {
				logger.Info("database accepts writes again", "blocked_for", time.Since(failingSince).String())
				failingSince = time.Time{}
			}
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		if !isTransientWriteFailure(err) {
			// Unrecoverable: waiting cannot help, so report it now rather than
			// spending the budget on a condition that will not clear.
			logger.Error("database write probe failed with an unrecoverable error", "error", err)
			return err
		}
		if failingSince.IsZero() {
			failingSince = time.Now()
			logger.Warn("database write probe failed", "error", err, "budget", budget.String())
			continue
		}
		blockedFor := time.Since(failingSince)
		if blockedFor < budget {
			continue
		}
		logger.Error("database stopped accepting writes for longer than the budget",
			"error", err, "blocked_for", blockedFor.String(), "budget", budget.String())
		return errWriteLivenessLost
	}
}
