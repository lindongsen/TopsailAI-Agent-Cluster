package packaging_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The release guard used to be an inline condition in `release-check`:
//
//	if git rev-parse -q --verify "refs/tags/v$version" >/dev/null 2>&1; then
//	    echo "ERROR: tag v$version already exists; ... needs REVISION=2 ..." >&2; exit 1
//	fi
//
// The condition never read $(REVISION), so it refused REVISION=2 exactly as it
// refused REVISION=1, while its own message told the operator to pass REVISION=2.
// The remedy it named was the value it rejected, and the release path had no way
// forward for a repackaging. The tag step was unconditional too, so even a
// relaxed guard would have failed at `git tag -a v$version`.
//
// These tests exercise the decision through scripts/release-tag.sh, which is a
// script for the reason stated at the top of verify-release-artifacts.sh: an
// inline recipe condition has no seam a test can run, so a grep is the only
// available check and a grep cannot notice that the condition ignores the
// variable it mentions. Each test builds a real repository, because the decision
// is about real tag state.

// releaseTagProbeRepo creates a throwaway repository with one commit and returns
// its path. A bare remote is created alongside it so `create` can be exercised
// without touching any real remote.
func releaseTagProbeRepo(t *testing.T) (repo, remote string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("cannot resolve the project root: %v", err)
	}
	base, err := os.MkdirTemp(filepath.Join(root, ".tmp"), "release-tag-probe-")
	if err != nil {
		t.Fatalf("cannot create the probe workspace: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Errorf("cannot remove %s: %v", base, err)
		}
	})

	repo = filepath.Join(base, "repo")
	remote = filepath.Join(base, "remote.git")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", repo, err)
	}
	runGit(t, repo, "init", "-q", ".")
	runGit(t, repo, "config", "user.email", "probe@example.invalid")
	runGit(t, repo, "config", "user.name", "probe")
	runGit(t, repo, "config", "commit.gpgsign", "false")
	runGit(t, repo, "config", "tag.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(repo, "VERSION"), []byte("0.1.1\n"), 0o644); err != nil {
		t.Fatalf("cannot write VERSION: %v", err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "one")

	runGit(t, base, "init", "-q", "--bare", remote)
	runGit(t, repo, "remote", "add", "origin", remote)
	runGit(t, repo, "push", "-q", "origin", "HEAD:refs/heads/main")
	return repo, remote
}

// runGit runs one git command in dir and fails the test when it fails.
func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = dir
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed in %s: %v\noutput: %s", strings.Join(args, " "), dir, err, output)
	}
	return string(output)
}

// runReleaseTag invokes the script and returns its combined output and error.
func runReleaseTag(t *testing.T, mode, repo, version, revision string) (string, error) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("cannot resolve the project root: %v", err)
	}
	command := exec.Command("bash",
		filepath.Join(root, "scripts", "release-tag.sh"), mode,
		"--repo", repo, "--version", version, "--revision", revision)
	command.Dir = root
	output, err := command.CombinedOutput()
	return string(output), err
}

// TestReleaseGuardRefusesAnExistingTagAtRevisionOne proves the first packaging of
// an already-tagged version is still refused. This is the half of the old guard
// that was correct, and it must survive the fix: a tag is never moved, so
// REVISION=1 cannot be a second packaging of a released version.
func TestReleaseGuardRefusesAnExistingTagAtRevisionOne(t *testing.T) {
	repo, _ := releaseTagProbeRepo(t)
	runGit(t, repo, "tag", "-a", "v0.1.1", "-m", "release 0.1.1")

	output, err := runReleaseTag(t, "check", repo, "0.1.1", "1")
	if err == nil {
		t.Fatalf("the guard accepted REVISION=1 for an already-tagged version; "+
			"a release is never retagged\noutput: %s", output)
	}
	if !strings.Contains(output, "needs REVISION=2") {
		t.Fatalf("the refusal does not name the remedy, so an operator cannot act on it\noutput: %s", output)
	}
}

// TestReleaseGuardAllowsARepackagingOfTheTaggedCommit proves REVISION=2 is
// accepted when the existing tag names the commit being packaged.
//
// This is the case the old guard made impossible. It is the whole defect: the
// refusal message told the operator to pass REVISION=2, and the condition
// refused REVISION=2 as well, so the documented remedy was unreachable.
func TestReleaseGuardAllowsARepackagingOfTheTaggedCommit(t *testing.T) {
	repo, _ := releaseTagProbeRepo(t)
	runGit(t, repo, "tag", "-a", "v0.1.1", "-m", "release 0.1.1")

	output, err := runReleaseTag(t, "check", repo, "0.1.1", "2")
	if err != nil {
		t.Fatalf("the guard refused REVISION=2 for a tag that names the commit being packaged; "+
			"the remedy the refusal message names is then unreachable\noutput: %s", output)
	}
	if !strings.Contains(output, "without a second tag") {
		t.Fatalf("the acceptance does not state that no second tag is created, "+
			"so an operator cannot tell whether the tag will be duplicated\noutput: %s", output)
	}
}

// TestReleaseGuardRefusesARepackagingOfADifferentCommit proves REVISION=2 is
// refused when the tag names an older commit.
//
// REVISION=2 repackages the upstream version the tag already names. Accepting it
// for a later commit would let a tag describe code it does not contain, which is
// the same class of error as moving the tag.
func TestReleaseGuardRefusesARepackagingOfADifferentCommit(t *testing.T) {
	repo, _ := releaseTagProbeRepo(t)
	runGit(t, repo, "tag", "-a", "v0.1.1", "-m", "release 0.1.1")

	if err := os.WriteFile(filepath.Join(repo, "later.txt"), []byte("later\n"), 0o644); err != nil {
		t.Fatalf("cannot write the later commit's file: %v", err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "two")

	output, err := runReleaseTag(t, "check", repo, "0.1.1", "2")
	if err == nil {
		t.Fatalf("the guard accepted REVISION=2 for a tag naming an older commit; "+
			"the tag would describe code it does not contain\noutput: %s", output)
	}
	if !strings.Contains(output, "must point at the commit being packaged") {
		t.Fatalf("the refusal does not explain why the commit matters\noutput: %s", output)
	}
}

// TestReleaseGuardAcceptsAnUntaggedVersion proves a version with no tag is
// accepted at REVISION=1, so the fix does not block the ordinary release.
func TestReleaseGuardAcceptsAnUntaggedVersion(t *testing.T) {
	repo, _ := releaseTagProbeRepo(t)

	output, err := runReleaseTag(t, "check", repo, "0.1.1", "1")
	if err != nil {
		t.Fatalf("the guard refused an untagged version at REVISION=1, so no release could ever start\noutput: %s", output)
	}
	if !strings.Contains(output, "does not exist yet") {
		t.Fatalf("the acceptance does not state that the tag will be created\noutput: %s", output)
	}
}

// TestReleaseTagCreationDoesNotDuplicateTheTag proves the tag step creates one
// tag and, on a repackaging, creates none.
//
// The old tag step was unconditional, so relaxing the guard alone would have
// failed here with "tag already exists". A fix that only touched the guard would
// pass the check tests above and still be unable to release, which is why this
// test exists separately.
func TestReleaseTagCreationDoesNotDuplicateTheTag(t *testing.T) {
	repo, remote := releaseTagProbeRepo(t)

	output, err := runReleaseTag(t, "create", repo, "0.1.1", "1")
	if err != nil {
		t.Fatalf("creating the first tag failed: %v\noutput: %s", err, output)
	}
	if !strings.Contains(output, "verified on remote") {
		t.Fatalf("the tag creation does not confirm the tag reached the remote\noutput: %s", output)
	}

	// A repackaging must not create a second tag.
	output, err = runReleaseTag(t, "create", repo, "0.1.1", "2")
	if err != nil {
		t.Fatalf("a repackaging of the tagged commit failed at the tag step; "+
			"the guard was relaxed but the tag step still tries to create a duplicate\noutput: %s", output)
	}
	if !strings.Contains(output, "no second tag is created") {
		t.Fatalf("the repackaging does not state that no second tag was created\noutput: %s", output)
	}

	local := strings.TrimSpace(runGit(t, repo, "tag", "-l"))
	if local != "v0.1.1" {
		t.Fatalf("the repository holds tags %q after one release and one repackaging; "+
			"exactly one tag is expected", local)
	}
	remoteTags := strings.TrimSpace(runGit(t, repo, "ls-remote", "--tags", remote))
	if count := len(strings.Split(remoteTags, "\n")); count != 2 {
		// An annotated tag appears twice in ls-remote: the tag object and the
		// commit it peels to. Two lines is one tag.
		t.Fatalf("the remote holds %d tag refs after one release and one repackaging; "+
			"one annotated tag is expected (two lines: the tag and its peel)\nrefs:\n%s", count, remoteTags)
	}
}

// TestReleaseTagCreationRefusesALocalOnlyTag proves a tag that exists locally but
// not on the remote is refused rather than silently accepted.
//
// The old tag block pushed and then verified the remote, so a local-only tag was
// caught. Replacing that block with a "the tag already exists, so do nothing"
// branch would lose the check, and a release whose tag never reached the remote
// is not published.
func TestReleaseTagCreationRefusesALocalOnlyTag(t *testing.T) {
	repo, _ := releaseTagProbeRepo(t)
	runGit(t, repo, "tag", "-a", "v0.1.1", "-m", "release 0.1.1")

	output, err := runReleaseTag(t, "create", repo, "0.1.1", "2")
	if err == nil {
		t.Fatalf("a tag that exists only locally was accepted; the release would not be published\noutput: %s", output)
	}
	if !strings.Contains(output, "not on remote") {
		t.Fatalf("the refusal does not name the missing remote tag\noutput: %s", output)
	}
}

// TestReleaseTagRejectsAnInvalidRevision proves a non-numeric or zero revision is
// a usage error rather than a release decision.
//
// The revision reaches dpkg, so a bad value must be refused before anything is
// built. The old guard validated it in release-check; the script must keep that
// validation, or the check moves to a place that runs after the build.
func TestReleaseTagRejectsAnInvalidRevision(t *testing.T) {
	repo, _ := releaseTagProbeRepo(t)

	for _, revision := range []string{"0", "abc", "-1"} {
		output, err := runReleaseTag(t, "check", repo, "0.1.1", revision)
		if err == nil {
			t.Fatalf("revision %q was accepted; it would reach dpkg and fail after the build\noutput: %s", revision, output)
		}
		if !strings.Contains(output, "revision") {
			t.Fatalf("the refusal for revision %q does not name the revision\noutput: %s", revision, output)
		}
	}
}
