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

// TestDebBuilderNeverInfersAReleaseFromACleanTree proves the packaging script
// cannot produce a release revision as a side effect of the working tree.
//
// The defect this guards against was measured, not imagined: the script used to
// run `git diff --quiet HEAD` and echo `1` when the tree was clean, so a clean
// tree with a committed VERSION produced a release package even though no human
// had approved shipping it. The skill's release rule states the opposite: the
// default state is development, and a release needs a committed VERSION *and*
// explicit human approval, both at once. Cleanliness proves the work is
// committed; it proves nothing about authorisation.
//
// The assertion is structural because the property is structural. A test build
// always passes `--revision`, so `default_revision` never runs there and no
// runtime check can observe this branch. Reading the script is the only way to
// prove the branch is gone.
func TestDebBuilderNeverInfersAReleaseFromACleanTree(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "make-deb.sh"))
	if err != nil {
		t.Fatalf("cannot read the packaging script: %v", err)
	}
	script := string(raw)

	// The cleanliness probe must not appear inside `default_revision`. A
	// surviving `git diff --quiet HEAD` there is the exact expression that turned
	// a clean tree into a release, and it is short enough to survive a review that
	// reads the surrounding comments as correct.
	//
	// The assertion is scoped to the function body rather than the whole script,
	// because the same expression legitimately appears in the `treeState` probe.
	// A whole-file search was measured to fail on that unrelated site, which is
	// the recorded lesson that a substring match is not an identity match: the
	// token is present, but not where the rule applies.
	body := functionBody(t, script, "default_revision")
	if strings.Contains(body, "diff --quiet HEAD") {
		t.Fatal("default_revision still infers a release revision from a clean tree, so an unapproved release can be built")
	}

	// The release revision must be reachable only through the explicit flag.
	// Without this, removing the cleanliness probe could be replaced by another
	// inference and the test above would still pass.
	if !strings.Contains(script, "REVISION=\"${2}\"") && !strings.Contains(script, "--revision)") {
		t.Fatal("the packaging script no longer accepts an explicit --revision, so a release cannot be requested deliberately")
	}

	// A snapshot has no git metadata, so the revision cannot be derived. It must
	// refuse rather than fall back to the release revision, because a snapshot is
	// not evidence that anyone approved a release. The failure direction matters:
	// a silent `1` here would ship a release from an archive.
	if !strings.Contains(script, "cannot derive a development revision without git metadata") {
		t.Fatal("the packaging script does not refuse a snapshot without git metadata, so it can silently produce a release revision")
	}
}

// TestMakefileRequiresAnExplicitReleaseTarget proves the release path is a
// deliberate act rather than a property of the tree.
//
// Two independent facts are asserted, because either one alone leaves the defect
// reachable. `DEB_REVISION` must default to empty, so `make deb` cannot produce a
// release revision. And a `release` target must exist, so the deliberate path is
// available and the release sequence has one entry point.
func TestMakefileRequiresAnExplicitReleaseTarget(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatalf("cannot read the Makefile: %v", err)
	}
	makefile := string(raw)

	// A default of `1` is what made every clean-tree build a release. The
	// assignment must be present and empty; a missing assignment would let the
	// builder derive its own value, which is the behaviour under test.
	if !strings.Contains(makefile, "DEB_REVISION :=\n") {
		t.Fatal("DEB_REVISION does not default to empty, so `make deb` can produce a release revision without approval")
	}
	if strings.Contains(makefile, "DEB_REVISION := 1") {
		t.Fatal("DEB_REVISION still defaults to the release revision, so a clean tree ships a release nobody authorised")
	}

	// The release target is the only place a release revision is stated. Without
	// it, the deliberate path would be a hand-written variable on every build,
	// which is the kind of step that gets skipped.
	if !strings.Contains(makefile, "\nrelease:\n") {
		t.Fatal("the Makefile has no release target, so the release sequence has no single entry point")
	}
	// The variable is named REVISION because that is the name the release
	// documentation spells. A second spelling would let a documented command
	// silently fall back to the default, which is the worst failure direction:
	// no error, no warning, and a release built at the wrong revision.
	if !strings.Contains(makefile, "\nREVISION ?= 1\n") {
		t.Fatal("the release target does not state its revision, so two people can pick different revisions for one version")
	}
	if strings.Contains(makefile, "RELEASE_REVISION") {
		t.Fatal("the Makefile still uses RELEASE_REVISION, so the documented `make release REVISION=n` is silently ignored")
	}

	// The release target does the whole chain, because running it is the human
	// approval. A release that needs the operator to remember a follow-up
	// command is a release that will be half-done, so the tag is created here
	// rather than printed as a next step.
	//
	// The tag step lives in scripts/release-tag.sh, for the reason stated at the
	// top of verify-release-artifacts.sh: an inline recipe condition has no seam a
	// test can run, and the condition that used to live here never read the
	// revision its own message told the operator to pass. The recipe must still
	// invoke it, and the script must still create, push and verify the tag, so the
	// property is asserted on both sides rather than dropped.
	if !strings.Contains(makefile, "bash $(RELEASE_TAG_SCRIPT) create") {
		t.Fatal("the release target does not create the tag, so a release leaves the tag local and has published nothing")
	}
	tagScript, err := os.ReadFile(filepath.Join("..", "..", "scripts", "release-tag.sh"))
	if err != nil {
		t.Fatalf("cannot read scripts/release-tag.sh: %v", err)
	}
	for _, want := range []string{`git -C "$REPO" tag -a "$TAG"`, `git -C "$REPO" push "$REMOTE" "$TAG"`, "ls-remote --tags"} {
		if !strings.Contains(string(tagScript), want) {
			t.Fatalf("scripts/release-tag.sh does not contain %q, so the release publishes no verified tag", want)
		}
	}

	// Both artifacts are verified before the tag is created. A tag names a
	// release, and a release whose artifacts disagree about what they are cannot
	// be rolled back to one pair. The verification lives in a script so a test can
	// execute it; the recipe must still invoke it, and must pass both versions,
	// because the package version and the image label are different fields by
	// design and the script cannot derive one from the other.
	if !strings.Contains(makefile, "bash $(RELEASE_VERIFIER) --release-version") {
		t.Fatal("the release target does not run the artifact verifier, so a mismatched package or image is tagged as a release")
	}
	if !strings.Contains(makefile, "--base-version \"$$version\"") {
		t.Fatal("the release target does not pass the product version to the verifier, so the image label is compared against the wrong field")
	}

	// The output directory is cleared by the release itself. Relying on
	// `make clean` leaves a stale package behind, and a "newest artifact"
	// lookup then reads the old value.
	if !strings.Contains(makefile, "$(MAKE) --no-print-directory deb-clean") {
		t.Fatal("the release target does not clear the packaging output directory, so a stale package can be read as the release")
	}
}

// TestPlainDebRefusesAReleaseRevision proves a release revision cannot be
// reached through the plain build target.
//
// `make deb DEB_REVISION=1` produces a release package while a separate
// `make image-build` produces a development image, so the two artifacts of one
// build disagree about which release they belong to. The plumbing that forwards
// DEB_REVISION must stay, because `release` legitimately uses it, so the guard
// is a marker only `release` sets rather than removing the variable.
func TestPlainDebRefusesAReleaseRevision(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatalf("cannot read the Makefile: %v", err)
	}
	makefile := string(raw)

	// The marker is declared empty, so an ordinary build never carries it.
	if !strings.Contains(makefile, "DEB_RELEASE_REQUESTED :=\n") {
		t.Fatal("the release marker is not declared empty, so the guard has nothing to test against")
	}

	// The guard refuses a non-empty revision unless the marker is set. Both
	// halves matter: dropping the first half lets any revision through, and
	// dropping the second half blocks `release` itself.
	if !strings.Contains(makefile, `[ -z "$(DEB_REVISION)" ] || [ "$(DEB_RELEASE_REQUESTED)" = "1" ]`) {
		t.Fatal("the deb target does not refuse a release revision, so a release package can be built beside a development image")
	}

	// The refusal names the remedy, because a bare rejection sends the operator
	// to look for a flag that does not exist.
	if !strings.Contains(makefile, "DEB_REVISION decides a release, so it is not a site value") {
		t.Fatal("the refusal does not name the remedy, so the operator cannot tell what to run instead")
	}

	// `release` sets the marker, which is what lets it through. Without this the
	// guard would block the one target allowed to pass it.
	//
	// The assertion names the pairing rather than the target it is passed to.
	// `release` calls `deb-all` so the release set includes the optional Provider
	// and the ac_tool plugin, and an assertion pinned to `deb` failed on a
	// Makefile that was correct: the marker was set, on the aggregate target.
	// What the guard needs is that a release revision is always accompanied by
	// the marker, so that is what is asserted.
	if !strings.Contains(makefile, "DEB_REVISION=$(REVISION) DEB_RELEASE_REQUESTED=1") {
		t.Fatal("the release target does not set the marker, so the guard blocks the only target allowed to supply a release revision")
	}

	// The revision is not advertised as a site value. A documented site value is
	// an invitation to set it, and the whole point of the guard is that setting
	// it on a plain build is a defect rather than a supported use.
	if strings.Contains(makefile, "Site values: DEB_VERSION DEB_REVISION") {
		t.Fatal("DEB_REVISION is still advertised as a site value, so the documented surface invites the release flag the guard refuses")
	}
}

// TestPlainDebRefusesASuppliedProductVersion proves the product version cannot be
// supplied on the command line.
//
// The version comes from the VERSION file, so a value passed to `make deb` has no
// legitimate use. Removing it from the argument list alone would be worse than
// leaving it: the value would then be silently ignored, which is indistinguishable
// from a build that honoured it. The guard refuses it and names the real source.
//
// The guard is a shared prerequisite rather than six copies of one line, because a
// duplicated guard drifts: the next target added would simply not have it.
func TestPlainDebRefusesASuppliedProductVersion(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatalf("cannot read the Makefile: %v", err)
	}
	makefile := string(raw)

	// Both variables are declared empty. DEB_VERSION exists only so a supplied
	// value can be recognised and refused; DEB_VERSION_PINNED is the internal
	// channel `deb` uses to pin one derived version across every package.
	if !strings.Contains(makefile, "DEB_VERSION :=\n") {
		t.Fatal("DEB_VERSION is not declared empty, so a supplied value has nothing to be tested against")
	}
	if !strings.Contains(makefile, "DEB_VERSION_PINNED :=\n") {
		t.Fatal("the pinned-version variable is not declared empty, so an ordinary build carries a version")
	}

	// The argument list reads the pinned variable, never the user-facing one.
	// Reading DEB_VERSION here would let a supplied value reach the builder.
	if strings.Contains(makefile, "deb_arg,--version,$(DEB_VERSION)") {
		t.Fatal("the argument list still reads DEB_VERSION, so a supplied version reaches the builder")
	}
	if !strings.Contains(makefile, "deb_arg,--version,$(DEB_VERSION_PINNED)") {
		t.Fatal("the argument list does not read the pinned version, so packages cannot agree on one version")
	}

	// The guard target exists and refuses with a message naming the real source.
	if !strings.Contains(makefile, "deb-version-guard:\n") {
		t.Fatal("the shared version guard target does not exist")
	}
	if !strings.Contains(makefile, "DEB_VERSION is not a site value; the product version comes from the VERSION file") {
		t.Fatal("the guard does not name the VERSION file as the real source, so the operator cannot tell what to change")
	}

	// Every package target depends on the guard. `deb` alone is not enough,
	// because each single-package target is a public entry point.
	//
	// The dependency list is matched by prefix rather than by the whole line,
	// because the config targets carry a second guard that refuses a missing
	// site configuration. Requiring the exact line would make this test fail
	// for a correct Makefile and invite weakening the config guard instead.
	for _, target := range []string{
		"deb-node", "deb-server", "deb-endpoint",
		"deb-config-server", "deb-config-endpoint", "deb-provider",
	} {
		if !strings.Contains(makefile, target+": deb-version-guard") {
			t.Fatalf("%s does not depend on the version guard, so it accepts a supplied product version", target)
		}
	}

	// The config targets additionally depend on the guard that refuses a
	// missing site configuration, so a config package can never be built from
	// the example template by accident.
	for _, target := range []string{"deb-config-server", "deb-config-endpoint"} {
		role := strings.TrimPrefix(target, "deb-config-")
		if !strings.Contains(makefile, target+": deb-version-guard deb-config-guard-"+role) {
			t.Fatalf("%s does not depend on the %s config guard, so it can silently package the example template", target, role)
		}
	}

	// `deb` carries the guard inline as well, because it derives the version
	// itself before delegating and must refuse before doing that work.
	if !strings.Contains(makefile, `[ -z "$(DEB_VERSION)" ] || { echo "DEB_VERSION is not a site value`) {
		t.Fatal("the deb target does not refuse a supplied product version before deriving one")
	}

	// `release` pins the derived version through the internal variable, which is
	// the one legitimate way a version reaches the builder.
	if !strings.Contains(makefile, "DEB_VERSION_PINNED=") {
		t.Fatal("the release target does not pin a derived version, so packages cannot agree on one version")
	}

	// The version is not advertised as a site value. A documented site value is
	// an invitation to set it, and the guard exists precisely because setting it
	// is a defect rather than a supported use.
	if strings.Contains(makefile, "Site values: DEB_VERSION") {
		t.Fatal("DEB_VERSION is still advertised as a site value, so the documented surface invites the flag the guard refuses")
	}
}

// TestReleaseCheckRefusesAnExistingTag proves the gate is a pre-tag check.
//
// The previous version required HEAD to be already tagged, which meant it could
// only pass after the tag existed, so it could never stop a bad release. The
// release sequence tags after the artifacts are built and verified, so the gate
// must refuse when the tag is already there and proceed when it is not.
func TestReleaseCheckRefusesAnExistingTag(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatalf("cannot read the Makefile: %v", err)
	}
	makefile := string(raw)

	// The old shape asked git for an exact-match tag and compared it. That
	// expression is the defect: it reads the tag that already exists.
	if strings.Contains(makefile, "git describe --tags --exact-match") {
		t.Fatal("release-check still requires HEAD to be tagged, so it can only pass after the release it was meant to guard")
	}

	// The gate asks whether the tag exists and refuses when it does, and it does
	// so through scripts/release-tag.sh. The decision moved into a script because
	// the inline condition it replaced never read $(REVISION): it refused
	// REVISION=2 exactly as it refused REVISION=1 while its message told the
	// operator to pass REVISION=2, so the remedy it named was unreachable. A
	// recipe-text assertion cannot see that, which is why the property is now
	// asserted by executing the decision (release_tag_test.go) and the recipe is
	// only required to invoke it.
	if !strings.Contains(makefile, "bash $(RELEASE_TAG_SCRIPT) check") {
		t.Fatal("release-check does not run the tag guard, so a retag can pass the gate")
	}
	tagScript, err := os.ReadFile(filepath.Join("..", "..", "scripts", "release-tag.sh"))
	if err != nil {
		t.Fatalf("cannot read scripts/release-tag.sh: %v", err)
	}
	if !strings.Contains(string(tagScript), `refs/tags/${TAG}`) {
		t.Fatal("the tag guard does not test whether the tag already exists, so a retag can pass the gate")
	}
	if !strings.Contains(string(tagScript), "a release is never retagged") {
		t.Fatal("the tag guard does not explain why an existing tag is refused, so the refusal reads as a bug")
	}

	// The VERSION change must be committed, and that is a different question
	// from the tree being clean. Checking only cleanliness would pass when
	// VERSION itself is the uncommitted file.
	//
	// The pathspec is spelled from the repository root because the module
	// VERSION is a symlink to the root file. A bare `VERSION` pathspec matches
	// the symlink entry, whose content is the link target, so the check would
	// report clean while the root file changed.
	if !strings.Contains(makefile, "git diff --quiet HEAD -- :/VERSION") {
		t.Fatal("release-check does not verify that VERSION is committed, so a tag can point at a commit that lacks the version")
	}
	if strings.Contains(makefile, "git diff --quiet HEAD -- VERSION") {
		t.Fatal("release-check uses a module-relative VERSION pathspec, which matches the symlink entry rather than the root file, so a change to the root VERSION is reported as clean")
	}
	if strings.Contains(makefile, "git show HEAD:./VERSION") {
		t.Fatal("release-check reads HEAD:./VERSION, which returns the symlink target string rather than the version, so the committed comparison always fails")
	}

	// The gate must state what it cannot prove. Approval is not machine
	// checkable, and a gate that implied otherwise would be read as authority.
	if !strings.Contains(makefile, "cannot check") {
		t.Fatal("release-check does not state that human approval is outside its reach, so its pass reads as authorisation")
	}
}

// functionBody returns the body of one shell function, from its declaration line
// through the closing brace at column zero.
//
// A guard that searches a whole script for a token answers "does this text appear
// anywhere", which is not the question. The same expression can be correct in one
// function and a defect in another: `git diff --quiet HEAD` legitimately computes
// `treeState` and must never decide a release revision. A whole-file search was
// measured to fail on exactly that unrelated site, so the assertion is scoped to
// the function whose behaviour the rule governs.
func functionBody(t *testing.T, script, name string) string {
	t.Helper()
	lines := strings.Split(script, "\n")
	start := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "function "+name+"()") {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("cannot find the shell function %s in the packaging script", name)
	}
	for i := start + 1; i < len(lines); i++ {
		if lines[i] == "}" {
			return strings.Join(lines[start:i+1], "\n")
		}
	}
	t.Fatalf("the shell function %s has no closing brace at column zero", name)
	return ""
}
