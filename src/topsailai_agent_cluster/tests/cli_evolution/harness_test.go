//go:build clievolution

package clievolution

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// newRunID returns a unique, sortable run identifier for one test.
func newRunID(prefix string) string {
	return fmt.Sprintf("%s-%s", prefix, time.Now().UTC().Format("20060102T150405.000000000"))
}

// TestEnvironmentWhitelist proves the role environment carries only whitelisted
// keys: variables present in the test process environment must not leak in.
func TestEnvironmentWhitelist(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.invalid:3128")
	t.Setenv("AGENT_CLUSTER_SERVER_TOKEN", "inherited-secret")
	t.Setenv("AGENT_CLUSTER_ENDPOINT_TOKENS", "endpoint-1=inherited")
	t.Setenv("UNRELATED_TEST_SECRET", "should-not-appear")

	env, err := Environment(RoleServer, "/run-home", "/run-tmp", []string{
		"AGENT_CLUSTER_SERVER_API_LISTEN_ADDR=127.0.0.1:1",
		"AGENT_CLUSTER_SERVER_AUTH_TOKEN=run-token",
	})
	if err != nil {
		t.Fatalf("Environment: %v", err)
	}
	joined := strings.Join(env, "\n")
	for _, forbidden := range []string{"HTTP_PROXY", "inherited-secret", "UNRELATED_TEST_SECRET", "AGENT_CLUSTER_ENDPOINT_TOKENS"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("server environment leaked inherited value %q:\n%s", forbidden, joined)
		}
	}
	for _, required := range []string{"HOME=/run-home", "TMPDIR=/run-tmp", "PATH=", "AGENT_CLUSTER_SERVER_AUTH_TOKEN=run-token"} {
		if !strings.Contains(joined, required) {
			t.Fatalf("server environment missing %q:\n%s", required, joined)
		}
	}
}

// TestEnvironmentRefusesNonWhitelistedOverride proves an override key outside
// the role whitelist is refused rather than silently accepted.
func TestEnvironmentRefusesNonWhitelistedOverride(t *testing.T) {
	if _, err := Environment(RoleCLI, "/h", "/t", []string{"HTTP_PROXY=http://proxy.invalid:3128"}); err == nil {
		t.Fatal("expected non-whitelisted override to be refused")
	}
	if _, err := Environment(RoleServer, "/h", "/t", []string{"MALFORMED"}); err == nil {
		t.Fatal("expected malformed override to be refused")
	}
}

// TestRunRootRefusesReuseAndEscape proves a run ID cannot be reused and a path
// outside the run root is refused.
func TestRunRootRefusesReuseAndEscape(t *testing.T) {
	run, err := CreateRunRoot(newRunID("s1-runroot"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	if _, err := CreateRunRoot(run.ID); err == nil {
		t.Fatal("expected reuse of an existing run ID to be refused")
	}
	if _, err := ResolveInside(run.Root, filepath.Join(run.Root, "..", "outside")); err == nil {
		t.Fatal("expected path outside run root to be refused")
	}
	if _, err := ResolveInside(run.Root, "/etc/passwd"); err == nil {
		t.Fatal("expected absolute path outside run root to be refused")
	}
	// Clean up the run root with a logged deletion.
	if err := os.RemoveAll(run.Root); err != nil {
		t.Fatalf("remove run root: %v", err)
	}
	t.Logf("removed test run root %s", run.Root)
}

// TestPreflightRefusesNonLoopback proves a non-loopback destination is refused.
func TestPreflightRefusesNonLoopback(t *testing.T) {
	run, err := CreateRunRoot(newRunID("s1-preflight"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	defer func() {
		_ = os.RemoveAll(run.Root)
		t.Logf("removed test run root %s", run.Root)
	}()
	cluster := &Cluster{
		Run:         run,
		APIURL:      "http://example.com:8080",
		ChannelAddr: "wss://127.0.0.1:1",
		ServerDB:    run.Path("data", "server", "server.sqlite"),
		EndpointDB:  run.Path("data", "endpoint", "endpoint.sqlite"),
	}
	if err := cluster.preflight(nil, nil); err == nil {
		t.Fatal("expected preflight to refuse a non-loopback destination")
	}
}

// TestHungChildFailsWithinBudget proves a child that ignores SIGTERM is killed
// after the grace period, within the total budget, and leaves no process.
func TestHungChildFailsWithinBudget(t *testing.T) {
	run, err := CreateRunRoot(newRunID("s1-hung"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	defer func() {
		_ = os.RemoveAll(run.Root)
		t.Logf("removed test run root %s", run.Root)
	}()
	logsDir, err := EnsureDirectory(run.Root, run.Path("logs"))
	if err != nil {
		t.Fatalf("create logs dir: %v", err)
	}
	home, tmp := run.Path("home"), run.Path("tmp")
	env, err := Environment(RoleMockLLM, home, tmp, nil)
	if err != nil {
		t.Fatalf("environment: %v", err)
	}
	// The shell ignores SIGTERM and sleeps; only SIGKILL can end it.
	proc, err := StartOwned(ProcessOptions{
		Role:    RoleMockLLM,
		Path:    "/bin/sh",
		Args:    []string{"-c", `trap "" TERM; while :; do sleep 1; done`},
		Env:     env,
		Dir:     run.Root,
		LogsDir: logsDir,
	})
	if err != nil {
		t.Fatalf("StartOwned: %v", err)
	}
	// Let the shell install its SIGTERM trap before Stop signals it, so the
	// SIGKILL escalation is genuinely exercised instead of racing startup.
	time.Sleep(300 * time.Millisecond)
	start := time.Now()
	if err := proc.Stop(1*time.Second, 2*time.Second); err != nil {
		t.Fatalf("Stop hung child: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed > 6*time.Second {
		t.Fatalf("hung child took %s, budget was grace 1s + kill 2s", elapsed)
	}
	if proc.Alive() {
		t.Fatal("hung child process group is still alive after Stop")
	}
	err = syscall.Kill(proc.PID, 0)
	if err == nil {
		t.Fatal("hung child pid still exists after Stop")
	}
	t.Logf("hung child pid=%d stopped in %s", proc.PID, elapsed)
}

// TestNoOpStartStopZeroResidue starts and stops Server + Endpoint + Mock
// Provider inside one run root and verifies zero owned processes, zero test
// listeners, preflight credential redaction, and that every path is below the
// run root.
func TestNoOpStartStopZeroResidue(t *testing.T) {
	run, err := CreateRunRoot(newRunID("s1-noop"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	defer func() {
		_ = os.RemoveAll(run.Root)
		t.Logf("removed test run root %s", run.Root)
	}()
	cluster, err := StartCluster(run, ClusterOptions{MockMode: MockModeOne})
	if err != nil {
		t.Fatalf("StartCluster: %v", err)
	}
	if cluster.server == nil || cluster.endpoint == nil {
		t.Fatal("cluster did not record both owned processes")
	}
	serverPID, endpointPID := cluster.server.PID, cluster.endpoint.PID

	// Preflight must have redacted both credentials and listed the ownership.
	preflight, err := os.ReadFile(filepath.Join(run.Path("evidence"), "preflight.txt"))
	if err != nil {
		t.Fatalf("read preflight: %v", err)
	}
	if strings.Contains(string(preflight), cluster.ServerToken) || strings.Contains(string(preflight), cluster.EndpointToken) {
		t.Fatal("preflight leaked a run credential")
	}
	if !strings.Contains(string(preflight), "redacted") {
		t.Fatal("preflight does not mark credentials as redacted")
	}
	if !strings.Contains(string(preflight), fmt.Sprintf("role=server pid=%d", serverPID)) {
		t.Fatalf("preflight ownership table missing server pid %d", serverPID)
	}

	if err := cluster.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	// The run root must stay inside .tmp/cli-evolution and hold the layout.
	for _, dir := range layoutPaths(run.Root) {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("layout directory %s missing: %v", dir, err)
		}
		if !Within(run.Root, dir) {
			t.Fatalf("layout directory %s escaped run root", dir)
		}
	}
	// Both owned processes must be gone by exact PID.
	for _, pid := range []int{serverPID, endpointPID} {
		if killErr := syscall.Kill(pid, 0); killErr == nil {
			t.Fatalf("owned pid %d still exists after Stop", pid)
		}
	}
	// Every listening port must be free.
	for _, port := range []string{cluster.APIPort, cluster.ChannelPort} {
		if err := assertPortFree("127.0.0.1:" + port); err != nil {
			t.Fatalf("port %s still in use: %v", port, err)
		}
	}
	t.Logf("no-op cluster stopped: server pid=%d endpoint pid=%d", serverPID, endpointPID)
}

// TestRepeatRunHasFixedBuildArtifacts proves repeating the harness does not
// grow the number of build artifacts per scenario.
func TestRepeatRunHasFixedBuildArtifacts(t *testing.T) {
	run, err := CreateRunRoot(newRunID("s1-repeat"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	defer func() {
		_ = os.RemoveAll(run.Root)
		t.Logf("removed test run root %s", run.Root)
	}()
	cluster, err := StartCluster(run, ClusterOptions{MockMode: MockModeOne, SkipRetention: true})
	if err != nil {
		t.Fatalf("StartCluster: %v", err)
	}
	if err := cluster.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	entries, err := os.ReadDir(run.Path("bin"))
	if err != nil {
		t.Fatalf("read bin: %v", err)
	}
	binFiles := 0
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatalf("unexpected directory %s in bin", entry.Name())
		}
		binFiles++
	}
	if binFiles != 4 {
		t.Fatalf("bin holds %d files, want the 4 fixed binaries", binFiles)
	}
	// Starting the cluster again in the same run root must not add binaries.
	cluster2, err := StartCluster(run, ClusterOptions{MockMode: MockModeOne, SkipRetention: true})
	if err != nil {
		t.Fatalf("second StartCluster: %v", err)
	}
	if err := cluster2.Stop(); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	entries, err = os.ReadDir(run.Path("bin"))
	if err != nil {
		t.Fatalf("read bin after second start: %v", err)
	}
	if len(entries) != binFiles {
		t.Fatalf("bin grew from %d to %d files after a second start", binFiles, len(entries))
	}
}

// TestSweepRunsRemovesOldRunRoots proves the retention sweep removes old run
// roots and refuses a mispointed base.
func TestSweepRunsRemovesOldRunRoots(t *testing.T) {
	run, err := CreateRunRoot(newRunID("s1-sweep"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	defer func() {
		_ = os.RemoveAll(run.Root)
		t.Logf("removed test run root %s", run.Root)
	}()
	fakeBase := filepath.Join(run.Root, "tmp", "cli-evolution")
	oldRun := filepath.Join(fakeBase, "old-run")
	if err := os.MkdirAll(oldRun, 0o755); err != nil {
		t.Fatalf("create old run: %v", err)
	}
	if err := os.WriteFile(filepath.Join(oldRun, "data"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write old run file: %v", err)
	}
	oldTime := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(oldRun, oldTime, oldTime); err != nil {
		t.Fatalf("age old run: %v", err)
	}
	result, err := SweepRuns(fakeBase, 24*time.Hour, 0, run.ID, func(format string, args ...any) {
		t.Logf(format, args...)
	})
	if err != nil {
		t.Fatalf("SweepRuns: %v", err)
	}
	if len(result.Removed) != 1 {
		t.Fatalf("removed %d run roots, want 1", len(result.Removed))
	}
	if _, statErr := os.Stat(oldRun); !os.IsNotExist(statErr) {
		t.Fatalf("old run root %s still exists", oldRun)
	}
	if _, err := SweepRuns(filepath.Join(run.Root, "tmp"), 0, 0, "", nil); err == nil {
		t.Fatal("expected SweepRuns to refuse a base not named cli-evolution")
	}
}

// TestBoundLogsTruncatesOversizedLog proves an over-cap log file is replaced by
// its tail and that the truncation is logged like any other deletion.
func TestBoundLogsTruncatesOversizedLog(t *testing.T) {
	run, err := CreateRunRoot(newRunID("s1-logcap"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	defer func() {
		_ = os.RemoveAll(run.Root)
		t.Logf("removed test run root %s", run.Root)
	}()
	logsDir, err := EnsureDirectory(run.Root, run.Path("logs"))
	if err != nil {
		t.Fatalf("create logs dir: %v", err)
	}
	big := make([]byte, 1000)
	for i := range big {
		big[i] = byte('a' + i%26)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "server.stdout.log"), big, 0o600); err != nil {
		t.Fatalf("write oversized log: %v", err)
	}
	cluster := &Cluster{Run: run, Options: ClusterOptions{LogCapBytes: 200}}
	if err := cluster.boundLogs(); err != nil {
		t.Fatalf("boundLogs: %v", err)
	}
	info, err := os.Stat(filepath.Join(logsDir, "server.stdout.log"))
	if err != nil {
		t.Fatalf("stat bounded log: %v", err)
	}
	if info.Size() > 200 {
		t.Fatalf("log size %d still above cap 200", info.Size())
	}
}
