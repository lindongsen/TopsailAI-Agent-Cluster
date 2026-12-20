package clievolution

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// Process describes one child process the harness started. Ownership is exact:
// PID and process group, plus the log files that capture its streams.
type Process struct {
	Role      Role
	Path      string
	PID       int
	PGID      int
	StdoutLog string
	StderrLog string
	StartedAt time.Time
	cmd       *exec.Cmd
	waitCh    chan error
	waited    bool
	exitErr   error
}

// ProcessOptions configures one child start.
type ProcessOptions struct {
	Role    Role
	Path    string
	Args    []string
	Env     []string
	Dir     string
	LogsDir string
}

// newProcessLogPaths derives the two log paths for one role inside logsDir.
func newProcessLogPaths(logsDir string, role Role) (string, string) {
	name := string(role)
	return filepath.Join(logsDir, name+".stdout.log"), filepath.Join(logsDir, name+".stderr.log")
}

// StartOwned starts one child in its own process group and redirects both
// streams into the run root's logs directory.
//
// The child receives exactly the provided environment slice; nothing is
// merged in, because the caller built that environment from the role whitelist.
func StartOwned(opts ProcessOptions) (*Process, error) {
	stdoutPath, stderrPath := newProcessLogPaths(opts.LogsDir, opts.Role)
	stdoutFile, err := os.OpenFile(stdoutPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open stdout log %s: %w", stdoutPath, err)
	}
	stderrFile, err := os.OpenFile(stderrPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		_ = stdoutFile.Close()
		return nil, fmt.Errorf("open stderr log %s: %w", stderrPath, err)
	}
	cmd := exec.Command(opts.Path, opts.Args...)
	cmd.Dir = opts.Dir
	cmd.Env = opts.Env
	cmd.Stdout = stdoutFile
	cmd.Stderr = stderrFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = stdoutFile.Close()
		_ = stderrFile.Close()
		return nil, fmt.Errorf("start %s: %w", opts.Role, err)
	}
	// exec duplicated the descriptors into the child; the parent's copies are
	// no longer needed once Start returns.
	_ = stdoutFile.Close()
	_ = stderrFile.Close()
	proc := &Process{
		Role:      opts.Role,
		Path:      opts.Path,
		PID:       cmd.Process.Pid,
		PGID:      cmd.Process.Pid,
		StdoutLog: stdoutPath,
		StderrLog: stderrPath,
		StartedAt: time.Now(),
		cmd:       cmd,
		waitCh:    make(chan error, 1),
	}
	go func() { proc.waitCh <- cmd.Wait() }()
	return proc, nil
}

// Alive reports whether the process group still has any member. It answers the
// question the teardown leak check needs: not "is the direct child a zombie"
// but "does anything we started still exist".
func (p *Process) Alive() bool {
	if p == nil || p.PID == 0 {
		return false
	}
	err := syscall.Kill(-p.PGID, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Stop signals the owned process group with SIGTERM, waits for it to exit
// within grace, escalates to SIGKILL, and waits until the group is gone.
// It returns an error if the group is still alive after the final budget.
func (p *Process) Stop(grace, killBudget time.Duration) error {
	if p == nil || p.cmd == nil {
		return nil
	}
	if p.ProcessExited() {
		// The direct child already exited; descendants may still hold the group.
		if !p.Alive() {
			return nil
		}
	}
	if err := syscall.Kill(-p.PGID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("SIGTERM process group %d (%s): %w", p.PGID, p.Role, err)
	}
	if p.waitGone(grace) {
		p.collectWait(2 * time.Second)
		return nil
	}
	if err := syscall.Kill(-p.PGID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("SIGKILL process group %d (%s): %w", p.PGID, p.Role, err)
	}
	if p.waitGone(killBudget) {
		p.collectWait(killBudget)
		return nil
	}
	return fmt.Errorf("process group %d (%s) still alive after SIGKILL budget %s", p.PGID, p.Role, killBudget)
}

// ProcessExited reports whether the direct child already exited (Wait returned).
func (p *Process) ProcessExited() bool {
	if p.waited {
		return true
	}
	select {
	case err := <-p.waitCh:
		p.waited = true
		p.exitErr = err
		return true
	default:
		return false
	}
}

// waitGone waits until the process group has no member, or the budget expires.
func (p *Process) waitGone(budget time.Duration) bool {
	deadline := time.Now().Add(budget)
	for {
		if !p.Alive() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// collectWait waits for the direct child's Wait to return within budget so no
// zombie is left behind, and records the exit status.
func (p *Process) collectWait(budget time.Duration) {
	if p.waited {
		return
	}
	select {
	case err := <-p.waitCh:
		p.waited = true
		p.exitErr = err
	case <-time.After(budget):
	}
}
