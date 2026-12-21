package tui

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"topsailai_agent_cluster/internal/protocol"
)

// triggerLockChildEnv marks a child process that holds the trigger path lock
// until its parent kills it. It is an entrypoint-only configuration, never a
// production switch.
const triggerLockChildEnv = "TOPSAILAI_TRIGGER_LOCK_CHILD"

// triggerLockHeldLine is the line the child prints once it holds the lock, so
// the parent waits for the lock instead of guessing when it was taken.
const triggerLockHeldLine = "TRIGGER_LOCK_HELD"

// TestTriggerLockPathFollowsTriggerScript proves the lock file lives beside the
// trigger script, so it follows the configurable trigger path instead of a fixed
// location, and that two scripts in one directory get separate lock files.
func TestTriggerLockPathFollowsTriggerScript(t *testing.T) {
	directory := t.TempDir()
	first := filepath.Join(directory, "run.trigger")
	second := filepath.Join(directory, "other.trigger")
	if got, want := triggerLockPath(first), filepath.Join(directory, ".run.trigger.lock"); got != want {
		t.Fatalf("triggerLockPath(%q) = %q, want %q", first, got, want)
	}
	if got := triggerLockPath(first); got == triggerLockPath(second) {
		t.Fatalf("two scripts in one directory share the lock file %q", got)
	}
	if got := filepath.Dir(triggerLockPath(first)); got != directory {
		t.Fatalf("lock file directory = %q, want %q", got, directory)
	}
}

// TestTriggerLockContentionSkipsSecondInstance proves the defect is fixed: two
// watch instances armed on the same trigger script observe the same transition,
// and only the instance that won the lock runs the script. The loser skips
// silently, with no diagnostic and no retry.
func TestTriggerLockContentionSkipsSecondInstance(t *testing.T) {
	script := triggerScriptPath(t)
	first := &triggerRecorder{block: make(chan struct{})}
	second := &triggerRecorder{}
	firstTicks := newWatchManualTicks()
	secondTicks := newWatchManualTicks()
	firstStub := newTriggerStub(protocol.SessionStateRunning)
	secondStub := newTriggerStub(protocol.SessionStateRunning)
	firstController := newWatchController(context.Background(), firstStub, "", watchRequest{
		Interval:      time.Second,
		TriggerSet:    true,
		TriggerScript: script,
	}, firstTicks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), first)
	defer firstController.Stop()
	secondController := newWatchController(context.Background(), secondStub, "", watchRequest{
		Interval:      time.Second,
		TriggerSet:    true,
		TriggerScript: script,
	}, secondTicks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), second)
	defer secondController.Stop()
	waitForResult(t, firstController)
	waitForResult(t, secondController)
	// The first instance observes the transition and takes the lock, then holds
	// it because its script blocks until the test releases it.
	firstStub.setState(protocol.SessionStateWaitingInput)
	firstTicks.tick(t)
	waitForResult(t, firstController)
	waitForTriggerCount(t, first, 1)
	// The second instance observes the same transition while the lock is held.
	secondStub.setState(protocol.SessionStateWaitingInput)
	secondTicks.tick(t)
	waitForResult(t, secondController)
	// A second tick proves the first tick's trigger step finished, because the
	// loop runs one collection at a time.
	secondTicks.tick(t)
	waitForResult(t, secondController)
	if second.count() != 0 {
		t.Fatalf("the instance that lost the lock ran the script %d times, want 0", second.count())
	}
	if lastErr := secondController.lastError(); lastErr != "" {
		t.Fatalf("the instance that lost the lock reported %q, want no diagnostic", lastErr)
	}
	close(first.block)
	if first.count() != 1 {
		t.Fatalf("the instance that won the lock ran the script %d times, want 1", first.count())
	}
}

// TestTriggerLockReleasedAfterRun proves the lock is dropped when the script
// finishes, so a later transition runs again instead of being skipped forever.
func TestTriggerLockReleasedAfterRun(t *testing.T) {
	script := triggerScriptPath(t)
	recorder := &triggerRecorder{}
	ticks := newWatchManualTicks()
	stub := newTriggerStub(protocol.SessionStateRunning)
	controller := newWatchController(context.Background(), stub, "", watchRequest{
		Interval:      time.Second,
		TriggerSet:    true,
		TriggerScript: script,
	}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), recorder)
	defer controller.Stop()
	waitForResult(t, controller)
	stub.setState(protocol.SessionStateWaitingInput)
	ticks.tick(t)
	waitForResult(t, controller)
	waitForTriggerCount(t, recorder, 1)
	// The lock must be free once the script returned. Taking it here proves the
	// release happened; it is released again so the next transition can run.
	release := waitForTriggerLockFree(t, script)
	release()
	stub.setState(protocol.SessionStateRunning)
	ticks.tick(t)
	waitForResult(t, controller)
	stub.setState(protocol.SessionStateWaitingInput)
	ticks.tick(t)
	waitForResult(t, controller)
	waitForTriggerCount(t, recorder, 2)
}

// TestTriggerLockDifferentScriptsDoNotBlock proves the lock is per trigger
// path: a script in the same directory as a locked one still runs.
func TestTriggerLockDifferentScriptsDoNotBlock(t *testing.T) {
	directory := t.TempDir()
	locked := filepath.Join(directory, "run.trigger")
	other := filepath.Join(directory, "other.trigger")
	release, acquired, err := tryLockTriggerPath(locked)
	if err != nil {
		t.Fatalf("lock %q: %v", locked, err)
	}
	if !acquired {
		t.Fatalf("lock %q was not acquired", locked)
	}
	defer release()
	otherRelease, otherAcquired, err := tryLockTriggerPath(other)
	if err != nil {
		t.Fatalf("lock %q: %v", other, err)
	}
	if !otherAcquired {
		t.Fatalf("a second script in the same directory was blocked by %q", locked)
	}
	otherRelease()
}

// TestTriggerLockFailureReportsDiagnostic proves a lock that cannot be taken
// stops the script and names the failure, instead of running the script
// unlocked and allowing the duplicate trigger the lock exists to prevent.
func TestTriggerLockFailureReportsDiagnostic(t *testing.T) {
	script := triggerScriptPath(t)
	// A directory at the lock path makes the lock file impossible to open.
	if err := os.Mkdir(triggerLockPath(script), 0o700); err != nil {
		t.Fatalf("create blocking directory: %v", err)
	}
	recorder := &triggerRecorder{}
	ticks := newWatchManualTicks()
	stub := newTriggerStub(protocol.SessionStateRunning)
	controller := newWatchController(context.Background(), stub, "", watchRequest{
		Interval:      time.Second,
		TriggerSet:    true,
		TriggerScript: script,
	}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), recorder)
	defer controller.Stop()
	waitForResult(t, controller)
	stub.setState(protocol.SessionStateWaitingInput)
	ticks.tick(t)
	waitForResult(t, controller)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(controller.lastError(), "trigger lock") {
			if recorder.count() != 0 {
				t.Fatalf("the script ran %d times despite the lock failure, want 0", recorder.count())
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the lock failure was never reported, last error %q", controller.lastError())
}

// TestTriggerLockHeldByAnotherProcessSkips proves the lock is an operating
// system lock across processes, not an in-process flag: a real child process
// holding it makes this process skip.
func TestTriggerLockHeldByAnotherProcessSkips(t *testing.T) {
	script := triggerScriptPath(t)
	holder := startTriggerLockHolder(t, script)
	defer stopTriggerLockHolder(holder)
	release, acquired, err := tryLockTriggerPath(script)
	if err != nil {
		t.Fatalf("lock %q: %v", script, err)
	}
	if acquired {
		release()
		t.Fatalf("the lock was acquired while another process held it")
	}
}

// TestTriggerLockReleasedWhenHolderDies proves a crashed holder cannot leave
// the trigger path blocked: the kernel releases the lock with the process.
func TestTriggerLockReleasedWhenHolderDies(t *testing.T) {
	script := triggerScriptPath(t)
	holder := startTriggerLockHolder(t, script)
	if err := holder.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill lock holder: %v", err)
	}
	_ = holder.cmd.Wait()
	release := waitForTriggerLockFree(t, script)
	release()
}

// TestTriggerLockHolderChild holds the trigger path lock until its parent kills
// it or closes its stdin. It runs only when the parent sets the entry variable.
func TestTriggerLockHolderChild(t *testing.T) {
	script := os.Getenv(triggerLockChildEnv)
	if script == "" {
		t.Skip("child entry requires explicit parent configuration")
	}
	release, acquired, err := tryLockTriggerPath(script)
	if err != nil {
		t.Fatalf("child lock %q: %v", script, err)
	}
	if !acquired {
		t.Fatalf("child did not acquire the trigger lock %q", script)
	}
	defer release()
	if _, err := fmt.Fprintln(os.Stdout, triggerLockHeldLine); err != nil {
		t.Fatalf("child announce lock: %v", err)
	}
	// Hold until the parent kills this process or closes stdin.
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// triggerLockHolder is a child process that holds one trigger path lock.
type triggerLockHolder struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
}

// startTriggerLockHolder starts a child that holds the lock on script and waits
// until the child reports that it holds it, so the caller never races the lock.
func startTriggerLockHolder(t *testing.T, script string) *triggerLockHolder {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^TestTriggerLockHolderChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), triggerLockChildEnv+"="+script)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	holder := &triggerLockHolder{cmd: cmd, stdin: stdin}
	held := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if strings.TrimSpace(scanner.Text()) == triggerLockHeldLine {
				held <- true
				return
			}
		}
		held <- false
	}()
	select {
	case ok := <-held:
		if !ok {
			stopTriggerLockHolder(holder)
			t.Fatalf("the lock holder exited before taking the lock: %s", stderr.String())
		}
	case <-time.After(10 * time.Second):
		stopTriggerLockHolder(holder)
		t.Fatal("the lock holder did not report holding the lock")
	}
	return holder
}

// stopTriggerLockHolder kills the child and reaps it, so a test never leaves an
// orphan process behind.
func stopTriggerLockHolder(holder *triggerLockHolder) {
	if holder == nil || holder.cmd == nil || holder.cmd.Process == nil {
		return
	}
	_ = holder.stdin.Close()
	_ = holder.cmd.Process.Kill()
	_ = holder.cmd.Wait()
}

// waitForTriggerLockFree waits until the trigger path lock can be taken and
// returns its release function, so a test proves the lock was released instead
// of assuming it.
func waitForTriggerLockFree(t *testing.T, script string) func() {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		release, acquired, err := tryLockTriggerPath(script)
		if err != nil {
			t.Fatalf("lock %q: %v", script, err)
		}
		if acquired {
			return release
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the trigger lock %q was never released", script)
	return nil
}

// lastError reads the controller's most recent diagnostic under its lock, so a
// test observes the reported failure without racing the collection goroutine.
func (c *watchController) lastError() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
}
