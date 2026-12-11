package packaging_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// extractPackagedBinary writes one executable from a package payload to disk and
// returns its path.
//
// The payload is read as bytes rather than through readPackagedFile, because that
// helper returns a string for text assertions. A binary survives a string round
// trip in Go, but writing the bytes directly keeps the extraction honest: the
// file that is executed is exactly the file the package ships, with no decoding
// step that could mask a difference.
func extractPackagedBinary(t *testing.T, pkg *debPackage, path string) string {
	t.Helper()
	fsys, err := exec.Command("dpkg-deb", "--fsys-tarfile", pkg.path).Output()
	if err != nil {
		t.Fatalf("cannot read the payload of %s: %v", pkg.path, err)
	}
	command := exec.Command("tar", "-xO", path)
	command.Stdin = strings.NewReader(string(fsys))
	payload, err := command.Output()
	if err != nil {
		t.Fatalf("cannot extract %s from %s: %v", path, pkg.path, err)
	}
	if len(payload) == 0 {
		t.Fatalf("%s is empty in %s", path, pkg.path)
	}
	// The extraction directory lives inside the shared build tree, so the
	// artifact stays under the project's .tmp folder and TestMain removes it
	// with the packages it came from.
	dir, err := os.MkdirTemp(debWorkDir, "bin-")
	if err != nil {
		t.Fatalf("cannot create an extraction directory: %v", err)
	}
	extracted := filepath.Join(dir, filepath.Base(path))
	if err := os.WriteFile(extracted, payload, 0o755); err != nil {
		t.Fatalf("cannot write %s: %v", extracted, err)
	}
	return extracted
}

// runPackagedBinary executes an extracted binary and returns its combined output
// and exit code.
//
// The environment is emptied on purpose. A version request must be answerable by
// the binary alone: if the answer depended on a configuration variable, an
// operator diagnosing a broken deployment would be the one who cannot get it.
func runPackagedBinary(t *testing.T, binary string, args ...string) (string, int) {
	t.Helper()
	command := exec.Command(binary, args...)
	command.Env = []string{"PATH=/usr/bin:/bin"}
	output, err := command.CombinedOutput()
	if err == nil {
		return string(output), 0
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		return string(output), exitErr.ExitCode()
	}
	t.Fatalf("cannot run %s: %v", binary, err)
	return "", -1
}

// TestDebBinariesReportThePackagedVersion proves the shipped binary carries the
// version the package was built with.
//
// Reading the build script would prove only that the script contains an injection
// flag. The binary is the artifact an operator actually runs, so the assertion
// executes it. The expected value is debTestVersion rather than a release number,
// because a hardcoded release would pass whether or not the injection reached the
// binary, and the default value is asserted absent for the same reason: a binary
// that still says "0.0.0-unpackaged" was built without the injection even though
// the package around it carries a version.
func TestDebBinariesReportThePackagedVersion(t *testing.T) {
	packages := buildDebPackages(t)

	cases := []struct {
		name      string
		pkg       string
		path      string
		component string
	}{
		{name: "server", pkg: "server", path: debOptDir + "/bin/agent-cluster-server", component: "agent-cluster-server"},
		{name: "endpoint", pkg: "endpoint", path: debOptDir + "/bin/agent-cluster-endpoint", component: "agent-cluster-endpoint"},
		{name: "cli", pkg: "endpoint", path: debOptDir + "/bin/agent-cluster-cli", component: "agent-cluster-cli"},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			binary := extractPackagedBinary(t, packages[tc.pkg], tc.path)

			for _, flag := range []string{"-v", "--version"} {
				output, code := runPackagedBinary(t, binary, flag)
				if code != 0 {
					t.Fatalf("%s %s exited %d, want 0; output: %s", tc.component, flag, code, output)
				}
				if !strings.Contains(output, tc.component) {
					t.Fatalf("%s %s did not name the component %q; output: %s", tc.component, flag, tc.component, output)
				}
				if !strings.Contains(output, debTestVersion) {
					t.Fatalf("%s %s did not report the packaged version %q; output: %s", tc.component, flag, debTestVersion, output)
				}
				if strings.Contains(output, "0.0.0-unpackaged") {
					t.Fatalf("%s %s reported the unpackaged default, so the build did not inject the version; output: %s", tc.component, flag, output)
				}
			}
		})
	}
}

// TestDebBinariesAnswerVersionWithoutConfiguration proves the version request is
// answered before configuration is loaded.
//
// A daemon that loaded configuration first would refuse to state its own version
// on a node whose TLS material or token is missing, which is exactly the node an
// operator is trying to identify. The empty environment in runPackagedBinary is
// what makes this a real check: the binary has no configuration to load, so a
// version answer proves the request was handled earlier.
func TestDebBinariesAnswerVersionWithoutConfiguration(t *testing.T) {
	packages := buildDebPackages(t)

	for _, tc := range []struct {
		name string
		pkg  string
		path string
	}{
		{name: "server", pkg: "server", path: debOptDir + "/bin/agent-cluster-server"},
		{name: "endpoint", pkg: "endpoint", path: debOptDir + "/bin/agent-cluster-endpoint"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			binary := extractPackagedBinary(t, packages[tc.pkg], tc.path)
			output, code := runPackagedBinary(t, binary, "--version")
			if code != 0 {
				t.Fatalf("%s --version exited %d without configuration, want 0; output: %s", tc.name, code, output)
			}
			if strings.Contains(output, "required") || strings.Contains(output, "cannot") {
				t.Fatalf("%s --version reported a configuration failure instead of a version; output: %s", tc.name, output)
			}
		})
	}
}

// TestDebCLIVersionJSONIsMachineReadable proves the structured form is one JSON
// document a script can parse.
//
// The human-readable layout is asserted by the test above; this one exists because
// the two forms are separate code paths, and a script that receives a multi-line
// block instead of a document fails in a way that looks like a broken pipeline
// rather than a broken flag.
func TestDebCLIVersionJSONIsMachineReadable(t *testing.T) {
	packages := buildDebPackages(t)
	binary := extractPackagedBinary(t, packages["endpoint"], debOptDir+"/bin/agent-cluster-cli")

	output, code := runPackagedBinary(t, binary, "--json", "-v")
	if code != 0 {
		t.Fatalf("agent-cluster-cli --json -v exited %d, want 0; output: %s", code, output)
	}
	trimmed := strings.TrimSpace(output)
	if strings.Contains(trimmed, "\n") {
		t.Fatalf("the structured form must be one line; output: %s", output)
	}
	var document struct {
		Component string `json:"component"`
		Version   string `json:"version"`
		Commit    string `json:"commit"`
		TreeState string `json:"treeState"`
		BuildDate string `json:"buildDate"`
		Toolchain string `json:"toolchain"`
		Compiler  string `json:"compiler"`
		OS        string `json:"os"`
		Arch      string `json:"arch"`
	}
	if err := json.Unmarshal([]byte(trimmed), &document); err != nil {
		t.Fatalf("the structured form is not valid JSON: %v; output: %s", err, output)
	}
	if document.Component != "agent-cluster-cli" {
		t.Fatalf("component is %q, want agent-cluster-cli", document.Component)
	}
	if document.Version != debTestVersion {
		t.Fatalf("version is %q, want %q", document.Version, debTestVersion)
	}
	// The version a binary reports is never the Debian package version. The
	// `~dirty` marker exists so dpkg sorts a build from an uncommitted tree below
	// the clean build of the same version, and it belongs to the package. A binary
	// that carried it would report a version no release ever had, so an operator
	// comparing the binary against a tag would find no such tag. The dirty fact
	// travels in treeState instead, which is why this assertion and the treeState
	// assertion below must both hold at once.
	if strings.Contains(document.Version, "~") {
		t.Fatalf("version is %q, so a Debian ordering marker reached the binary's own identity", document.Version)
	}
	// The commit and the build date are the facts that distinguish two builds of
	// one release, so an empty value would make the document unable to answer the
	// question it exists for.
	if document.Commit == "" || document.Commit == "unknown" {
		t.Fatalf("commit is %q, so the build did not record its source revision", document.Commit)
	}
	if document.BuildDate == "" || document.BuildDate == "unknown" {
		t.Fatalf("buildDate is %q, so the build did not record its build time", document.BuildDate)
	}
	// The tree state is a separate field rather than a suffix on the commit, so a
	// build that never injected it would report "unknown" and leave an operator
	// unable to tell whether the binary matches HEAD.
	if document.TreeState != "clean" && document.TreeState != "dirty" {
		t.Fatalf("treeState is %q, want clean or dirty", document.TreeState)
	}
	// The toolchain and the compiler are the facts that explain a behaviour
	// difference between two builds of one commit, so they must be present.
	if document.Toolchain == "" || document.Toolchain == "unknown" {
		t.Fatalf("toolchain is %q, so the build did not record its compiler version", document.Toolchain)
	}
	if document.Compiler == "" {
		t.Fatalf("compiler is empty, so the document omits a contract field")
	}
	if document.OS == "" || document.Arch == "" {
		t.Fatalf("os/arch are %q/%q, so the document omits a contract field", document.OS, document.Arch)
	}
}

// TestDebBuilderInjectsTheCleanVersionIntoBinaries proves the packaging script
// never lets packaging metadata reach a binary's own identity.
//
// The runtime assertions above cannot catch this defect, and that is why this
// test exists. The packaging harness always passes `--version` and `--revision`,
// so neither `default_version` nor `default_revision` runs during a test build.
// The defect therefore appears only in a real build, which is exactly the build a
// developer makes while working, and it appeared once as
// `agent-cluster-server 0.1.0~dirty` in a shipped package.
//
// The check is structural because the property is structural: the script must
// route every binary injection through `binary_version`, and that helper must
// report the base version. Asserting the shape of the script is the only way to
// prove the rule holds for the paths a test build does not exercise.
func TestDebBuilderInjectsTheCleanVersionIntoBinaries(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "make-deb.sh"))
	if err != nil {
		t.Fatalf("cannot read the packaging script: %v", err)
	}
	script := string(raw)

	// The helper must report the base version and nothing else. It is the single
	// seam both injection sites route through, so a helper that appended the
	// revision would make every binary claim a version no release ever had.
	if !strings.Contains(script, `echo "${VERSION}"`) {
		t.Fatal("binary_version does not report the base version, so a binary can carry packaging metadata")
	}

	// Every binary injection must use the helper. A single site left on VERSION
	// would ship one component reporting a version no release ever had, and the
	// other components would look correct, so the defect would read as a
	// component-specific bug rather than a packaging rule that was missed.
	for _, symbol := range []string{
		"topsailai_agent_cluster/internal/version.Version=$(binary_version)",
		"main.providerVersion=$(binary_version)",
	} {
		if !strings.Contains(script, symbol) {
			t.Fatalf("the packaging script does not inject %q, so that binary can report the package version", symbol)
		}
	}

	// The package version must carry the development revision, because dpkg needs
	// it to sort a dirty build below the clean build of the same version. A fix
	// that dropped it everywhere would satisfy the assertions above and break
	// upgrade ordering.
	if !strings.Contains(script, `echo "0.dev${commit_time}.${short_commit}"`) {
		t.Fatal("the package version no longer carries a development revision, so a dirty build can outrank its own release")
	}

	// The development revision must not use `~` or `+`. Debian accepts both and
	// Docker rejects both as `invalid reference format`, so a shared string
	// carrying either cannot tag an image. The leading `0` is what carries the
	// ordering instead, and it is the part a later edit is most likely to drop.
	if strings.Contains(script, `~dirty`) {
		t.Fatal("the packaging script still produces a `~dirty` version, which Docker rejects as an invalid reference")
	}
	if !strings.Contains(script, `echo "0.dev`) {
		t.Fatal("the development revision does not start with `0.dev`, so it cannot sort below the release revision `1`")
	}

	// The revision must be resolved once, through one function, at both sites
	// that need it: the printed value and the built value have to agree. Two
	// derivations would let the pinned version and the built version drift, and
	// the drift would appear as a set of packages whose dependencies name a
	// version never produced.
	//
	// The count is asserted rather than a substring, because one surviving call
	// site satisfies a substring check while the other silently derives its own
	// version. That is the defect this assertion exists to catch, and a
	// presence-only check was measured to pass with the build site bypassed.
	if got := strings.Count(script, `resolve_version || die "cannot resolve the package version"`); got != 2 {
		t.Fatalf("the packaging script resolves the version at %d sites, want 2 (the printed value and the built value), so the two can disagree", got)
	}
}
