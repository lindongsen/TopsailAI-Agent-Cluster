//go:build clievolution

package clievolution

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// advertisedCommands is the standalone command list the overview advertises.
// It is read from `help` output in TestStandaloneHelpOverviewListsEveryCommand
// so a new command added to the product must be added here deliberately.
var advertisedCommands = []string{
	"list", "refresh", "project", "history", "messages", "model", "profile",
	"endpoints", "show", "info", "logs", "events", "status", "send", "btw",
	"interrupt", "ctl", "exec", "start", "resume", "stop", "clean", "drive",
}

// cliHarness holds one run root with the built CLI and a counting stub Server.
type cliHarness struct {
	t       *testing.T
	runRoot *RunRoot
	bin     string
	env     []string
	stub    *httptest.Server
	count   atomic.Int64
	mu      sync.Mutex
	paths   []string
}

// record stores one stub request path for diagnostics.
func (h *cliHarness) record(path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.paths = append(h.paths, path)
}

// seenPaths returns the recorded request paths.
func (h *cliHarness) seenPaths() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string{}, h.paths...)
}

// pathsSince returns the request paths recorded after the given count offset.
func (h *cliHarness) pathsSince(before int64) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if before >= int64(len(h.paths)) {
		return nil
	}
	return append([]string{}, h.paths[before:]...)
}

// newCLIHarness creates one run root, builds the CLI binary and starts a
// counting stub Server that answers 404 so a call that reaches HTTP is visible
// in the counter.
func newCLIHarness(t *testing.T) *cliHarness {
	t.Helper()
	run, err := CreateRunRoot(newRunID("s2-contract"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	binaries, err := BuildBinaries(run)
	if err != nil {
		_ = os.RemoveAll(run.Root)
		t.Fatalf("BuildBinaries: %v", err)
	}
	harness := &cliHarness{t: t, runRoot: run, bin: binaries.CLI}
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		harness.count.Add(1)
		harness.record(r.Method + " " + r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":404,"message":"stub not found","data":null}`))
	}))
	harness.stub = stub
	home := run.Path("home")
	tmp := run.Path("tmp")
	env, err := Environment(RoleCLI, home, tmp, []string{
		"AGENT_CLUSTER_CLI_SERVER_URL=" + stub.URL,
		"AGENT_CLUSTER_CLI_SERVER_TOKEN=stub-token",
		"AGENT_CLUSTER_CLI_AUTH_MODE=bearer",
	})
	if err != nil {
		stub.Close()
		_ = os.RemoveAll(run.Root)
		t.Fatalf("Environment: %v", err)
	}
	harness.env = env
	t.Cleanup(func() {
		stub.Close()
		_ = os.RemoveAll(run.Root)
		t.Logf("removed test run root %s", run.Root)
	})
	return harness
}

// run executes the CLI binary with the run's isolated whitelist environment.
// stdin is optional; an empty string means an empty stdin pipe, not a terminal.
func (h *cliHarness) run(stdin string, args ...string) (int, string, string) {
	h.t.Helper()
	cmd := exec.Command(h.bin, args...)
	cmd.Env = h.env
	cmd.Dir = h.runRoot.Root
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		} else {
			h.t.Fatalf("run %v: %v", args, err)
		}
	}
	return code, stdout.String(), stderr.String()
}

// assertSingleJSONDocument decodes stdout and refuses trailing content.
func assertSingleJSONDocument(t *testing.T, stdout string) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(stdout))
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\n%s", err, stdout)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		t.Fatalf("stdout has trailing content after the JSON document:\n%s", stdout)
	}
}

// TestStandaloneHelpOverviewListsEveryCommand proves the overview advertises
// every command the matrix exercises and that each command has its own help.
func TestStandaloneHelpOverviewListsEveryCommand(t *testing.T) {
	h := newCLIHarness(t)
	code, stdout, stderr := h.run("", "help")
	if code != 0 {
		t.Fatalf("help exited %d: %s", code, stderr)
	}
	for _, command := range advertisedCommands {
		if !strings.Contains(stdout, " "+command+" ") && !strings.Contains(stdout, command+" [") {
			t.Fatalf("overview does not advertise command %q", command)
		}
	}
	for _, command := range advertisedCommands {
		code, out, errOut := h.run("", "help", command)
		if code != 0 {
			t.Fatalf("help %s exited %d: %s", command, code, errOut)
		}
		if !strings.Contains(out, "Syntax:") {
			t.Fatalf("help %s has no Syntax line:\n%s", command, out)
		}
		if strings.TrimSpace(out) == "" {
			t.Fatalf("help %s printed nothing", command)
		}
	}
	if h.count.Load() != 0 {
		t.Fatalf("help made %d HTTP requests, want 0", h.count.Load())
	}
}

// TestStandaloneUsageErrorsAndZeroHTTP proves the usage-error run for every
// command and a stray-argument run for the commands that have no usage error.
func TestStandaloneUsageErrorsAndZeroHTTP(t *testing.T) {
	h := newCLIHarness(t)
	cases := []struct {
		name string
		args []string
	}{
		{"send missing arguments", []string{"send"}},
		{"btw missing arguments", []string{"btw"}},
		{"interrupt missing arguments", []string{"interrupt"}},
		{"stop missing arguments", []string{"stop"}},
		{"ctl missing arguments", []string{"ctl"}},
		{"exec missing arguments", []string{"exec"}},
		{"start missing arguments", []string{"start"}},
		{"project missing arguments", []string{"project"}},
		{"history missing arguments", []string{"history"}},
		{"messages missing arguments", []string{"messages"}},
		{"model missing arguments", []string{"model"}},
		{"profile missing arguments", []string{"profile"}},
		{"show missing arguments", []string{"show"}},
		{"info missing arguments", []string{"info"}},
		{"logs missing arguments", []string{"logs"}},
		{"events missing arguments", []string{"events"}},
		{"status missing arguments", []string{"status"}},
		{"drive missing arguments", []string{"drive"}},
		{"drive unknown action", []string{"drive", "bogus", "ep", "res"}},
		{"model registry missing endpoint", []string{"model", "registry"}},
		{"project add missing folder", []string{"project", "add", "ep"}},
		{"help extra argument", []string{"help", "a", "b"}},
		{"endpoints stray argument", []string{"endpoints", "a", "b"}},
		{"refresh stray argument", []string{"refresh", "a", "b"}},
		{"logs stray argument", []string{"logs", "ep", "res", "extra"}},
		{"info stray argument", []string{"info", "a", "b"}},
		{"status stray argument", []string{"status", "a", "b"}},
		{"exec empty argv after separator", []string{"exec", "ep", "res", "gen", "--"}},
		{"exec missing separator argv", []string{"exec", "ep", "res", "gen"}},
		{"unknown command", []string{"bogus"}},
		{"unknown help command", []string{"help", "bogus"}},
		{"lf rejected full flag", []string{"lf", "--full"}},
		{"lb rejected brief flag", []string{"lb", "--brief"}},
		{"lf unknown option", []string{"lf", "--bogus"}},
		{"lb unknown option", []string{"lb", "--bogus"}},
		{"list unknown option", []string{"list", "--bogus"}},
		{"logf missing arguments", []string{"logf"}},
		{"logf rejects follow flag", []string{"logf", "ep", "res", "--follow"}},
		{"option after command", []string{"send", "ep", "res", "--yes", "--bogus"}},
	}
	for _, testCase := range cases {
		code, stdout, stderr := h.run("", testCase.args...)
		if code != 2 {
			t.Fatalf("%s: exit %d, want 2 (stderr=%q)", testCase.name, code, stderr)
		}
		if stdout != "" {
			t.Fatalf("%s: stdout is not empty: %q", testCase.name, stdout)
		}
		if strings.TrimSpace(stderr) == "" {
			t.Fatalf("%s: no diagnostic on stderr", testCase.name)
		}
	}
	if h.count.Load() != 0 {
		t.Fatalf("local usage errors made %d HTTP requests, want 0", h.count.Load())
	}
}

// TestStandaloneLocalRefusalsUseZeroHTTP proves every local refusal exits 2,
// writes nothing to stdout, explains itself on stderr, and costs zero HTTP
// requests. The confirmation gate runs before any inventory read, so a refused
// mutation never reaches the network; the measured count is pinned per case so a
// new request on any refusal path fails this test.
func TestStandaloneLocalRefusalsUseZeroHTTP(t *testing.T) {
	h := newCLIHarness(t)
	cases := []struct {
		name       string
		stdin      string
		args       []string
		wantStderr string
		wantHTTP   int64
	}{
		{"send confirmation", "", []string{"send", "ep", "res", "hi"}, "confirmation required for send", 0},
		{"send empty payload", "", []string{"send", "ep", "res"}, "payload must not be empty", 0},
		{"btw confirmation", "", []string{"btw", "ep", "res", "hi"}, "confirmation required for btw", 0},
		{"btw empty payload", "", []string{"btw", "ep", "res"}, "payload must not be empty", 0},
		{"interrupt confirmation", "", []string{"interrupt", "soft", "ep", "res"}, "confirmation required for interrupt", 0},
		{"stop confirmation", "", []string{"stop", "ep", "res"}, "confirmation required for stop", 0},
		{"clean confirmation", "", []string{"clean", "ep", "res"}, "confirmation required for clean", 0},
		{"resume confirmation", "", []string{"resume", "ep", "res"}, "confirmation required for resume", 0},
		{"start positional task confirmation", "", []string{"start", "ep", "res", "task", "--profile", "p", "--profile-revision", "r"}, "confirmation required for start", 0},
		{"exec confirmation", "", []string{"exec", "ep", "res", "--", "ls"}, "confirmation required for exec", 0},
		{"ctl confirmation", "", []string{"ctl", "ep", "res", "heartbeat"}, "confirmation required for ctl heartbeat", 0},
		{"drive start confirmation", "", []string{"drive", "start", "ep", "res"}, "confirmation required for drive start", 0},
		{"drive stop confirmation", "", []string{"drive", "stop", "ep", "res"}, "confirmation required for drive stop", 0},
		{"max lines negative", "", []string{"logs", "ep", "res", "--lines", "-1"}, "is negative", 0},
		{"global max lines negative", "", []string{"--lines", "-1", "logs", "ep", "res"}, "is negative", 0},
		{"max chars negative", "", []string{"messages", "ep", "res", "-c", "-1"}, "is negative", 0},
		{"max events negative", "", []string{"events", "ep", "res", "--max-events", "-1"}, "--max-events must be a positive integer", 0},
		{"start positional and task flag", "", []string{"start", "ep", "res", "task", "--task", "other"}, "start accepts either --task or a positional task", 0},
	}
	for _, testCase := range cases {
		before := h.count.Load()
		code, stdout, stderr := h.run(testCase.stdin, testCase.args...)
		requests := h.count.Load() - before
		t.Logf("measured %s: exit=%d HTTP=%d paths=%v", testCase.name, code, requests, h.pathsSince(before))
		if code != 2 {
			t.Errorf("%s: exit %d, want 2 (stderr=%q)", testCase.name, code, stderr)
			continue
		}
		if stdout != "" {
			t.Errorf("%s: stdout is not empty: %q", testCase.name, stdout)
			continue
		}
		if !strings.Contains(stderr, testCase.wantStderr) {
			t.Errorf("%s: stderr %q lacks %q", testCase.name, stderr, testCase.wantStderr)
			continue
		}
		if got := requests; got != testCase.wantHTTP {
			t.Errorf("%s: made %d HTTP requests, want %d (paths=%v)", testCase.name, got, testCase.wantHTTP, h.pathsSince(before))
		}
	}
}

// TestStandaloneVersionJSONIsSingleDocument proves version output is plain in
// the default form and exactly one JSON document in the json form.
func TestStandaloneVersionJSONIsSingleDocument(t *testing.T) {
	h := newCLIHarness(t)
	code, stdout, stderr := h.run("", "--version")
	if code != 0 || strings.TrimSpace(stdout) == "" {
		t.Fatalf("--version exited %d: %s", code, stderr)
	}
	for _, args := range [][]string{{"--json", "--version"}, {"-json", "--version"}, {"--version", "--json"}} {
		code, stdout, stderr := h.run("", args...)
		if code != 0 {
			t.Fatalf("%v exited %d: %s", args, code, stderr)
		}
		assertSingleJSONDocument(t, stdout)
	}
	if h.count.Load() != 0 {
		t.Fatalf("version made %d HTTP requests, want 0", h.count.Load())
	}
}

// TestStandaloneStdinForms proves the stdin paths the plan requires: pipe,
// explicit sentinel, EOF without sentinel, positional text suppressing stdin,
// and the --task - regression that must assert the fixed behaviour.
func TestStandaloneStdinForms(t *testing.T) {
	h := newCLIHarness(t)
	// Pipe: a bare send reads the block from stdin and echoes it in the
	// confirmation parameters.
	code, _, stderr := h.run("piped text\n", "send", "ep", "res")
	if code != 2 || !strings.Contains(stderr, `{"text":"piped text"}`) {
		t.Fatalf("piped send: exit %d stderr=%q", code, stderr)
	}
	// Ephemeral EOF without sentinel: the block ends at EOF.
	code, _, stderr = h.run("no sentinel line\n", "send", "ep", "res")
	if code != 2 || !strings.Contains(stderr, `{"text":"no sentinel line"}`) {
		t.Fatalf("EOF-without-sentinel send: exit %d stderr=%q", code, stderr)
	}
	// Explicit sentinel terminates the block before later lines.
	code, _, stderr = h.run("first line\nEOF\nafter sentinel\n", "send", "ep", "res")
	if code != 2 || !strings.Contains(stderr, `{"text":"first line"}`) {
		t.Fatalf("sentinel send: exit %d stderr=%q", code, stderr)
	}
	// Positional text suppresses the stdin block and warns about it.
	code, _, stderr = h.run("piped text\n", "send", "ep", "res", "positional text")
	if code != 2 || !strings.Contains(stderr, "stdin carries a block and a positional text was supplied") {
		t.Fatalf("positional-text suppression: exit %d stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, `{"text":"positional text"}`) {
		t.Fatalf("positional text not used: stderr=%q", stderr)
	}
	// --task - is the trailing option sentinel. A regression in
	// hoistTrailingFlags would split it and report "requires --profile".
	code, stdout, stderr := h.run("hello\nEOF\n", "start", "ep", "res", "--profile", "p", "--profile-revision", "r", "--task", "-")
	if code != 2 || !strings.Contains(stderr, "confirmation required for start") {
		t.Fatalf("start --task -: exit %d stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, `{"task":"hello"}`) {
		t.Fatalf("start --task - did not read the stdin block: stderr=%q", stderr)
	}
	if !strings.Contains(stdout, "hello") {
		t.Fatalf("start --task - did not echo the task block: stdout=%q", stdout)
	}
	// --task - with EOF and no sentinel still terminates.
	code, _, stderr = h.run("task without sentinel\n", "start", "ep", "res", "--profile", "p", "--profile-revision", "r", "--task", "-")
	if code != 2 || !strings.Contains(stderr, `{"task":"task without sentinel"}`) {
		t.Fatalf("start --task - (EOF): exit %d stderr=%q", code, stderr)
	}
	if h.count.Load() != 0 {
		t.Fatalf("stdin local cases made %d HTTP requests, want 0", h.count.Load())
	}
}

// TestStandaloneUnicodeAndDashLeadingPayload proves Unicode text survives and
// the -- separator carries a dash-leading payload.
func TestStandaloneUnicodeAndDashLeadingPayload(t *testing.T) {
	h := newCLIHarness(t)
	code, _, stderr := h.run("", "send", "ep", "res", "--", "你好世界")
	if code != 2 || !strings.Contains(stderr, "你好世界") {
		t.Fatalf("unicode payload: exit %d stderr=%q", code, stderr)
	}
	code, _, stderr = h.run("", "send", "ep", "res", "--", "--text")
	if code != 2 || !strings.Contains(stderr, `{"text":"--text"}`) {
		t.Fatalf("dash-leading payload: exit %d stderr=%q", code, stderr)
	}
	if h.count.Load() != 0 {
		t.Fatalf("punctuation cases made %d HTTP requests, want 0", h.count.Load())
	}
}

// TestStandaloneRealServerURLIsUsedOnlyWhenReached proves the run-owned Server
// URL from the isolated environment is what the CLI dials: a command that
// reaches HTTP increments the stub counter, so zero-HTTP claims above are not
// vacuous.
func TestStandaloneRealServerURLIsUsedOnlyWhenReached(t *testing.T) {
	h := newCLIHarness(t)
	start := time.Now()
	code, _, stderr := h.run("", "list")
	if code != 2 {
		t.Fatalf("list against stub exited %d: %s", code, stderr)
	}
	if h.count.Load() == 0 {
		t.Fatalf("list did not reach the loopback stub (stderr=%q)", stderr)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("list took %s against a local stub", elapsed)
	}
}
