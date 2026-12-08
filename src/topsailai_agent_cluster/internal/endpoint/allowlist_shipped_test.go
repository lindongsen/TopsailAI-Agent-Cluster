package endpoint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// shippedAllowlistPath is the default policy the deployment scripts install as
// conf/command-allowlist.conf. It is read from the repository so the test fails
// when the shipped file stops being a valid policy.
func shippedAllowlistPath(t *testing.T) string {
	t.Helper()
	return filepath.Join("..", "..", "conf", "command-allowlist.conf.example")
}

// TestShippedAllowlistParses proves the default policy is loadable. A shipped file
// that fails to parse would make every fresh Endpoint exit at startup, because a
// missing or invalid allowlist is a configuration error rather than an implicit
// unrestricted policy.
func TestShippedAllowlistParses(t *testing.T) {
	data, err := os.ReadFile(shippedAllowlistPath(t))
	if err != nil {
		t.Fatalf("read the shipped allowlist: %v", err)
	}
	list, err := LoadAllowlist(data)
	if err != nil {
		t.Fatalf("the shipped allowlist must parse, got %v", err)
	}
	if list.Len() == 0 {
		t.Fatalf("the shipped allowlist must permit something, otherwise the feature is silently disabled")
	}
}

// TestShippedAllowlistPinsTheDefaultPolicy pins the intent of the default policy.
// It is the common operational set an operator needs to inspect a node and
// prepare a workspace, plus the git entries needed to publish work and to query
// the worktrees that already exist. It deliberately includes `git push`,
// `git pull`, `git fetch`, `git worktree list`, `hostname`, `ping` and `nc`, so a
// later edit that adds a mutating or shell-capable entry has to change this test
// and justify the change.
func TestShippedAllowlistPinsTheDefaultPolicy(t *testing.T) {
	data, err := os.ReadFile(shippedAllowlistPath(t))
	if err != nil {
		t.Fatalf("read the shipped allowlist: %v", err)
	}
	list, err := LoadAllowlist(data)
	if err != nil {
		t.Fatalf("the shipped allowlist must parse, got %v", err)
	}
	permitted := [][]string{
		{"ls"},
		{"ls", "-la"},
		{"pwd"},
		{"cat", "README.md"},
		{"head", "-n", "20", "README.md"},
		{"tail", "-n", "20", "README.md"},
		{"wc", "-l", "README.md"},
		{"grep", "-rn", "TODO", "."},
		{"stat", "README.md"},
		{"file", "README.md"},
		{"du", "-sh", "."},
		{"df", "-h"},
		{"free", "-m"},
		{"ps", "aux"},
		{"uptime"},
		{"uname", "-a"},
		{"whoami"},
		{"id"},
		{"date"},
		{"nproc"},
		{"lscpu"},
		{"lsblk"},
		{"ping", "-c", "3", "127.0.0.1"},
		{"nc", "-z", "127.0.0.1", "22"},
		{"ss", "-lntp"},
		{"netstat", "-an"},
		{"mkdir", "-p", "build"},
		{"touch", "notes.md"},
		{"git", "status"},
		{"git", "status", "--short"},
		{"git", "log", "--oneline"},
		{"git", "diff", "HEAD"},
		{"git", "show"},
		{"git", "show", "HEAD:README.md"},
		{"git", "push"},
		{"git", "push", "origin", "main"},
		{"git", "pull"},
		{"git", "pull", "--ff-only"},
		{"git", "fetch"},
		{"git", "fetch", "--all"},
		// Only the worktree query is permitted. `list` reports the worktrees
		// that already exist and changes nothing, so it belongs with the other
		// git reads. The mutating subcommands stay in the denied set below,
		// because they create, relocate or delete a worktree.
		{"git", "worktree", "list"},
		{"git", "worktree", "list", "--porcelain"},
		{"hostname"},
		{"hostname", "-f"},
		// One bare `make` entry permits every target, so these cases pin the
		// breadth rather than a target list: a bare invocation, a named target,
		// a variable assignment, and the two forms that reach another Makefile.
		{"make"},
		{"make", "test-unit"},
		{"make", "test-unit-endpoint", "TEST_TMP_DIR=/tmp/x"},
		{"make", "build"},
		{"make", "deb"},
		{"make", "server-restart"},
		{"make", "-f", "/tmp/other.mk"},
		{"make", "-C", "/tmp"},
	}
	for _, argv := range permitted {
		if err := list.Permit(argv); err != nil {
			t.Errorf("the default policy must permit %v, got %v", argv, err)
		}
	}
	denied := [][]string{
		{"rm", "-rf", "/"},
		{"mv", "a", "b"},
		{"cp", "a", "b"},
		{"dd", "if=/dev/zero", "of=x"},
		{"kill", "-9", "1"},
		{"truncate", "-s", "0", "x"},
		{"apt", "install", "x"},
		{"git", "commit", "-m", "x"},
		{"git", "clean", "-fdx"},
		{"git", "reset", "--hard"},
		// Every worktree subcommand except `list` mutates or deletes, so each
		// one must stay refused. A bare `git worktree` is refused too, because
		// the permitted entry names the `list` subcommand.
		{"git", "worktree"},
		{"git", "worktree", "add", ".tmp/wt", "HEAD"},
		{"git", "worktree", "remove", ".tmp/wt"},
		{"git", "worktree", "prune"},
		{"git", "worktree", "move", ".tmp/wt", ".tmp/wt2"},
		{"git", "worktree", "lock", ".tmp/wt"},
		{"git", "worktree", "unlock", ".tmp/wt"},
		{"sh", "-c", "id"},
		{"bash"},
		{"python3", "-c", "print(1)"},
		{"curl", "http://example.com"},
	}
	for _, argv := range denied {
		if err := list.Permit(argv); err == nil {
			t.Errorf("the default policy must deny %v", argv)
		}
	}
}

// TestShippedAllowlistPermissiveFormsAreNotSandboxed records the accepted risk of
// the entries this policy adds. Prefix matching cannot see the options that turn
// them into local command execution or machine mutation, so the test asserts the
// permissive behaviour explicitly instead of leaving it as an undocumented
// surprise.
func TestShippedAllowlistPermissiveFormsAreNotSandboxed(t *testing.T) {
	data, err := os.ReadFile(shippedAllowlistPath(t))
	if err != nil {
		t.Fatalf("read the shipped allowlist: %v", err)
	}
	list, err := LoadAllowlist(data)
	if err != nil {
		t.Fatalf("the shipped allowlist must parse, got %v", err)
	}
	// `git push --receive-pack=CMD` and `git fetch --upload-pack=CMD` run CMD
	// locally, `git show --output=PATH` writes PATH, and `hostname NAME` renames
	// the machine when the Endpoint runs as root. `nc` can listen, connect and
	// transfer arbitrary data, `ping -f` floods a target, and `mkdir`/`touch`
	// create entries in the session directory. Each keeps argv[0] equal to the
	// allowlisted prefix, so the policy permits them. This is a documented
	// consequence of prefix matching, not an oversight.
	risky := [][]string{
		{"git", "push", "--receive-pack=sh -c id", "origin", "main"},
		{"git", "fetch", "--upload-pack=sh -c id", "origin"},
		{"git", "pull", "--upload-pack=sh -c id", "origin"},
		{"git", "show", "--output=/tmp/x", "HEAD"},
		{"hostname", "renamed-by-operator"},
		{"nc", "-l", "-p", "9000"},
		{"ping", "-f", "127.0.0.1"},
		{"mkdir", "-p", "nested/deep"},
		{"touch", "created-by-operator"},
		// The bare `make` entry permits every target and also `-f`/`-C`, which
		// run a Makefile outside the session directory. `make` is therefore not
		// in the loader's command-executing set, and this breadth is the
		// accepted consequence recorded in the shipped policy.
		{"make", "-f", "/tmp/other.mk", "arbitrary-target"},
		{"make", "-C", "/tmp", "arbitrary-target"},
	}
	for _, argv := range risky {
		if err := list.Permit(argv); err != nil {
			t.Errorf("prefix matching is expected to permit %v, got %v", argv, err)
		}
	}
}

// TestEndpointTemplateNamesTheInstalledAllowlist keeps the configuration template
// and the deployment scripts in agreement. The template value is the file name the
// scripts install, so a rename on either side is caught here rather than by an
// Endpoint that refuses to start on a fresh node.
func TestEndpointTemplateNamesTheInstalledAllowlist(t *testing.T) {
	templatePath := filepath.Join("..", "..", "conf", "node.endpoint.conf.example")
	data, err := os.ReadFile(templatePath)
	if err != nil {
		t.Fatalf("read the endpoint template: %v", err)
	}
	var configured string
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "COMMAND_ALLOWLIST_FILE=") {
			configured = strings.TrimPrefix(trimmed, "COMMAND_ALLOWLIST_FILE=")
		}
	}
	if configured == "" {
		t.Fatalf("the endpoint template must set COMMAND_ALLOWLIST_FILE, otherwise the shipped policy is never used")
	}
	if filepath.Base(configured) != "command-allowlist.conf" {
		t.Fatalf("the template names %q, but the deployment scripts install command-allowlist.conf", configured)
	}
}

// TestDeploymentScriptsInstallTheAllowlist proves both deployment paths ship the
// file the template names. Shipping a configuration that points at a file the
// package does not contain makes the Endpoint exit at startup, which is exactly the
// defect this test exists to prevent.
func TestDeploymentScriptsInstallTheAllowlist(t *testing.T) {
	scripts := map[string]string{
		"make-node-bundle.sh": filepath.Join("..", "..", "scripts", "make-node-bundle.sh"),
		"make-deb.sh":         filepath.Join("..", "..", "scripts", "make-deb.sh"),
	}
	for name, path := range scripts {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		content := string(data)
		if !strings.Contains(content, "command-allowlist.conf.example") {
			t.Errorf("%s must install conf/command-allowlist.conf.example, otherwise a fresh node cannot start", name)
		}
		if !strings.Contains(content, "command-allowlist.conf") {
			t.Errorf("%s must install the allowlist under the name the template uses", name)
		}
	}
}
