package packaging_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// verifierRunTimeout bounds one verifier invocation. A test that expects a
// failure is exactly the case where the child may not exit, so the deadline is
// what turns a hang into a diagnosable failure instead of an orphan.
const verifierRunTimeout = 30 * time.Second

// stubTools writes a `docker` and a `dpkg-deb` stand-in into one directory and
// returns that directory.
//
// The verifier is exercised through its real command line with these stubs on
// PATH, because the defect it replaces was a comparison between two fields that
// are defined to differ. Asserting the script's text would repeat the mistake the
// old check made: a grep cannot tell whether the two sides of a comparison are
// the same kind of version. Running it can.
//
// The stubs answer from environment variables rather than from a real daemon, so
// the test states the artifact facts it wants and asserts the verdict. A real
// `docker image inspect` would make the test depend on which images this host
// happens to hold.
func stubTools(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	// The existence probe and the label read are two separate calls, so the stub
	// distinguishes them by the presence of --format. A stub that answered both
	// the same way would let the verifier's two branches collapse into one and
	// hide the conflation this fix removes.
	docker := `#!/usr/bin/env bash
set -euo pipefail
if [ "${1:-}" != "image" ] || [ "${2:-}" != "inspect" ]; then
    echo "stub docker: unsupported invocation: $*" >&2
    exit 1
fi
if [ "${STUB_IMAGE_EXISTS:-1}" != "1" ]; then
    echo "Error response from daemon: No such image: ${3:-}" >&2
    exit 1
fi
for argument in "$@"; do
    if [ "${argument}" = "--format" ]; then
        printf '%s\n' "${STUB_IMAGE_LABEL:-}"
        exit 0
    fi
done
exit 0
`
	dpkgDeb := `#!/usr/bin/env bash
set -euo pipefail
if [ "${1:-}" != "-f" ]; then
    echo "stub dpkg-deb: unsupported invocation: $*" >&2
    exit 1
fi
printf '%s\n' "${STUB_PACKAGE_VERSION:-}"
`
	for name, body := range map[string]string{"docker": docker, "dpkg-deb": dpkgDeb} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatalf("cannot write the %s stub: %v", name, err)
		}
	}
	return dir
}

// verifierResult is one verifier invocation's outcome.
type verifierResult struct {
	exitCode int
	output   string
}

// runVerifier runs the real verifier with the stubs on PATH and the given
// artifact facts.
//
// The package file is created because the verifier locates the artifact by its
// exact release name before reading its version. Its content is irrelevant: the
// stub answers the version question, and the point of the case is the verdict,
// not the bytes of a package.
func runVerifier(t *testing.T, releaseVersion, baseVersion, packageVersion, imageLabel string, imageExists bool) verifierResult {
	t.Helper()
	root := moduleRootByName(t)

	debDir := t.TempDir()
	packagePath := filepath.Join(debDir, "agent-cluster-server_"+releaseVersion+"_amd64.deb")
	if err := os.WriteFile(packagePath, []byte("stub package\n"), 0o644); err != nil {
		t.Fatalf("cannot create the stub package: %v", err)
	}

	// The plugin package is part of the release set, so the fixture must contain
	// it: the verifier checks it unconditionally, and a fixture holding only the
	// role packages would fail on a missing plugin before reaching the image
	// verdict each of these cases is about. Its name is the hyphenated form the
	// Cython packager produces, with no `_<arch>` suffix, which is also why the
	// verifier reads its version from the control file instead of the filename.
	pluginPath := filepath.Join(debDir, "topsailai-plugin-ac-tool-"+releaseVersion+".deb")
	if err := os.WriteFile(pluginPath, []byte("stub plugin package\n"), 0o644); err != nil {
		t.Fatalf("cannot create the stub plugin package: %v", err)
	}

	stubDir := stubTools(t)

	ctx, cancel := context.WithTimeout(context.Background(), verifierRunTimeout)
	t.Cleanup(cancel)

	command := exec.CommandContext(ctx, "bash",
		filepath.Join(root, "scripts", "verify-release-artifacts.sh"),
		"--release-version", releaseVersion,
		"--base-version", baseVersion,
		"--deb-dir", debDir,
	)
	command.Dir = root
	command.Env = append(os.Environ(),
		"PATH="+stubDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB_PACKAGE_VERSION="+packageVersion,
		"STUB_IMAGE_LABEL="+imageLabel,
		"STUB_IMAGE_EXISTS="+boolFlag(imageExists),
	)
	output, err := command.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("the verifier did not exit within %s; output:\n%s", verifierRunTimeout, output)
	}

	exitCode := 0
	if err != nil {
		exitError, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("cannot run the verifier: %v", err)
		}
		exitCode = exitError.ExitCode()
	}
	return verifierResult{exitCode: exitCode, output: string(output)}
}

// boolFlag renders a bool as the 1/0 the stubs read.
func boolFlag(value bool) string {
	if value {
		return "1"
	}
	return "0"
}

// TestVerifierAcceptsAReleaseWhoseLabelCarriesTheProductVersion is the case that
// could never pass before this fix.
//
// Measured on the pre-fix code: `make release` built the package `0.1.0-1` and
// the image `agent-cluster-server:0.1.0-1`, whose label read `0.1.0`, then failed
// with "image label reports 0.1.0, expected 0.1.0-1". The label is the product
// version by design: it is rendered from the same build argument that feeds the
// binary's own `version` field, and the Debian revision is packaging metadata
// that must never reach the binary. The release string is carried by the image
// tag. So a correct release has a label that differs from the package version,
// and the check must accept exactly that.
func TestVerifierAcceptsAReleaseWhoseLabelCarriesTheProductVersion(t *testing.T) {
	result := runVerifier(t, "0.1.0-1", "0.1.0", "0.1.0-1", "0.1.0", true)
	if result.exitCode != 0 {
		t.Fatalf("the verifier rejected a correct release (exit %d):\n%s\n"+
			"the image label is the product version and the package version carries the "+
			"Debian revision, so requiring them to be equal makes the release path unreachable",
			result.exitCode, result.output)
	}
	if !strings.Contains(result.output, "0.1.0-1") {
		t.Errorf("the verifier's success message does not name the release version:\n%s", result.output)
	}
}

// TestVerifierRefusesAStaleImageLabel proves the fix did not turn the check into
// a no-op.
//
// The label still has to name the product this release ships. An image left over
// from an earlier build carries a different product version, and tagging it as
// this release would publish bytes that are not this release.
func TestVerifierRefusesAStaleImageLabel(t *testing.T) {
	result := runVerifier(t, "0.1.0-1", "0.1.0", "0.1.0-1", "0.0.9", true)
	if result.exitCode == 0 {
		t.Fatalf("the verifier accepted an image labelled 0.0.9 for release 0.1.0-1:\n%s", result.output)
	}
	if !strings.Contains(result.output, "0.0.9") {
		t.Errorf("the refusal does not name the label it found, so the operator cannot see which image was stale:\n%s", result.output)
	}
}

// TestVerifierRefusesAMismatchedPackageVersion proves the package half still
// holds. A development package must never be tagged as a release.
func TestVerifierRefusesAMismatchedPackageVersion(t *testing.T) {
	result := runVerifier(t, "0.1.0-1", "0.1.0", "0.1.0-0.dev20261212000000.abc1234", "0.1.0", true)
	if result.exitCode == 0 {
		t.Fatalf("the verifier accepted a development package for release 0.1.0-1:\n%s", result.output)
	}
	if !strings.Contains(result.output, "Version") {
		t.Errorf("the refusal does not name the package version field:\n%s", result.output)
	}
}

// TestVerifierDistinguishesAMissingImageFromAMissingLabel proves the two failure
// causes are reported separately.
//
// The pre-fix check read the label with stderr discarded, so a missing image and
// an image without the label both produced an empty string and the same message
// "carries no version label". The remedies differ — build the image, or fix the
// Dockerfile — so one message for both sends the operator to the wrong place.
func TestVerifierDistinguishesAMissingImageFromAMissingLabel(t *testing.T) {
	missing := runVerifier(t, "0.1.0-1", "0.1.0", "0.1.0-1", "", false)
	if missing.exitCode == 0 {
		t.Fatalf("the verifier accepted a release whose image does not exist:\n%s", missing.output)
	}
	if !strings.Contains(missing.output, "does not exist") {
		t.Errorf("a missing image is not reported as missing:\n%s", missing.output)
	}
	if strings.Contains(missing.output, "no org.opencontainers.image.version label") {
		t.Errorf("a missing image is reported as a missing label, which sends the operator to the Dockerfile instead of the build:\n%s", missing.output)
	}

	unlabelled := runVerifier(t, "0.1.0-1", "0.1.0", "0.1.0-1", "", true)
	if unlabelled.exitCode == 0 {
		t.Fatalf("the verifier accepted an image with no version label:\n%s", unlabelled.output)
	}
	if !strings.Contains(unlabelled.output, "no org.opencontainers.image.version label") {
		t.Errorf("an image without the label is not reported as such:\n%s", unlabelled.output)
	}
}

// TestReleaseRecipeRunsTheVerifier proves the release path actually uses the
// check, so the script cannot pass its own tests while the release ignores it.
//
// The assertion is on the recipe rather than on the whole file, because the
// verifier's name is legitimate in a comment and a whole-file search would answer
// "does this text appear anywhere", which is not the question.
func TestReleaseRecipeRunsTheVerifier(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatalf("cannot read the Makefile: %v", err)
	}
	recipe := recipeOf(t, string(raw), "release")
	joined := strings.Join(recipe, "\n")

	if !strings.Contains(joined, "bash $(RELEASE_VERIFIER) --release-version") {
		t.Fatalf("the release recipe does not run the artifact verifier, so a mismatched package or image is tagged as a release:\n%s", joined)
	}
	if !strings.Contains(joined, "--base-version \"$$version\"") {
		t.Fatalf("the release recipe does not pass the product version to the verifier, so the image label is compared against the release version and the check can never pass:\n%s", joined)
	}

	// The old inline comparison must be gone. Leaving it beside the verifier call
	// would keep the unreachable check in the path while the new one passes, and
	// the release would still fail.
	if strings.Contains(joined, `"$$image_version" != "$$release_version"`) {
		t.Fatalf("the release recipe still compares the image label against the release version, which can never be equal:\n%s", joined)
	}
}
