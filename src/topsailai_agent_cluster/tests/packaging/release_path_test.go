package packaging_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// recipeOf returns the recipe of one Makefile target as logical lines.
//
// A backslash continuation is joined, because make hands the whole continuation
// to one shell: the question "does this line run git tag" is a question about the
// shell line, not about the physical line. Joining is what makes the assertion
// match the behaviour.
//
// The assertion is scoped to one target rather than the whole file, because the
// same token is legitimate elsewhere: `$(MAKE)` appears in `deb` and in every
// `deb-*` target, and `git tag` appears in `release-check` as a read-only probe.
// A whole-file search would answer "does this text appear anywhere", which is not
// the question either defect asks.
func recipeOf(t *testing.T, makefile, target string) []string {
	t.Helper()
	lines := strings.Split(makefile, "\n")
	start := -1
	for i, line := range lines {
		if line == target+":" {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("the Makefile has no %q target", target)
	}

	var recipe []string
	var current strings.Builder
	continuing := false
	for i := start + 1; i < len(lines); i++ {
		line := lines[i]
		if !continuing && !strings.HasPrefix(line, "\t") {
			break
		}
		body := strings.TrimPrefix(line, "\t")
		continuing = strings.HasSuffix(body, "\\")
		if continuing {
			body = strings.TrimSuffix(body, "\\")
		}
		current.WriteString(body)
		if continuing {
			current.WriteString(" ")
			continue
		}
		recipe = append(recipe, current.String())
		current.Reset()
	}
	if len(recipe) == 0 {
		t.Fatalf("the %q target has an empty recipe", target)
	}
	return recipe
}

// TestReleaseRecipeKeepsMakeAndGitOnSeparateLines proves `make -n release` is a
// safe rehearsal.
//
// GNU make does not skip a recipe line that contains `$(MAKE)`; it runs that line
// so the sub-make can be invoked with the same flags, and the sub-make then
// honours `-n` for its own recipes. Measured on this host: with `-n`, a recipe
// line holding `$(MAKE) ...` executed and wrote a marker file, while the
// sub-make's own recipe did not run. So a `git tag` or `git push` sharing a shell
// line with `$(MAKE)` is executed during a dry run, which turns the rehearsal
// into the release it was meant to preview.
//
// The invariant is therefore positional: a mutating git command must live on a
// shell line that contains no `$(MAKE)`. This is asserted structurally because
// the behavioural check is unsafe: a test that runs `make -n release` and
// observes a tag would create and push that tag on the very regression it is
// meant to catch.
func TestReleaseRecipeKeepsMakeAndGitOnSeparateLines(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatalf("cannot read the Makefile: %v", err)
	}
	recipe := recipeOf(t, string(raw), "release")

	for _, line := range recipe {
		if !strings.Contains(line, "$(MAKE)") {
			continue
		}
		for _, mutating := range []string{"git tag", "git push"} {
			if strings.Contains(line, mutating) {
				t.Fatalf("the release recipe runs %q on a shell line that also contains $(MAKE):\n\t%s\n"+
					"make executes such a line even under -n, so `make -n release` would create and push "+
					"the tag it was only meant to preview", mutating, line)
			}
		}
	}

	// The tag must still be created and pushed by the release, so the split must
	// not have dropped them. A rehearsal-safe recipe that never tags has released
	// nothing.
	//
	// The tag step is a script call now, so the recipe is asserted to invoke it and
	// the script is asserted to do the work. Asserting only the recipe would pass
	// for a script that creates nothing; asserting only the script would pass for a
	// recipe that never calls it.
	joined := strings.Join(recipe, "\n")
	if !strings.Contains(joined, "bash $(RELEASE_TAG_SCRIPT) create") {
		t.Fatal("the release recipe no longer creates the tag, so the release publishes no tag")
	}
	tagScript, err := os.ReadFile(filepath.Join("..", "..", "scripts", "release-tag.sh"))
	if err != nil {
		t.Fatalf("cannot read scripts/release-tag.sh: %v", err)
	}
	for _, want := range []string{`git -C "$REPO" tag -a "$TAG"`, `git -C "$REPO" push "$REMOTE" "$TAG"`} {
		if !strings.Contains(string(tagScript), want) {
			t.Fatalf("scripts/release-tag.sh does not contain %q, so the release publishes no tag", want)
		}
	}
}

// TestReleasePinsTheRevisionIntoThePackageVersion proves the release path builds
// `0.1.0-1` rather than a development string.
//
// The defect this guards was measured: `deb` asked the builder for the version
// without passing the revision, so it pinned the development string
// `0.1.0-0.dev<time>.<sha>`. The role builds then received `--revision 1` as
// well, and the builder appends a revision only when the pinned value carries
// none, so the two were concatenated into `0.1.0-0.dev<time>.<sha>-1`. The
// release target looks for `agent-cluster-server_0.1.0-1*_amd64.deb`, found
// nothing, and failed with "no server package named 0.1.0-1 was produced".
//
// Two halves are asserted together, because either one alone leaves the defect
// reachable. The pin must be asked for with the revision, and the role builds
// must not forward the revision a second time.
func TestReleasePinsTheRevisionIntoThePackageVersion(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatalf("cannot read the Makefile: %v", err)
	}
	recipe := recipeOf(t, string(raw), "deb")

	var pinLine string
	for _, line := range recipe {
		if strings.Contains(line, "--print-version") {
			pinLine = line
			break
		}
	}
	if pinLine == "" {
		t.Fatal("the deb target does not resolve the version through the packaging script")
	}

	// The pin must carry the revision. Without it the pinned value is the
	// development string, and the release looks for a package name that was never
	// produced.
	if !strings.Contains(pinLine, "--revision") {
		t.Fatalf("the deb target asks for the version without the revision:\n\t%s\n"+
			"the pinned value is then the development string, so a release builds "+
			"0.1.0-0.dev... instead of 0.1.0-1", pinLine)
	}

	// The revision must not be forwarded again. The builder appends a revision
	// only when the pinned value carries none, so passing both concatenates them
	// into 0.1.0-1-1. The empty assignment is what clears it for the sub-make.
	if !strings.Contains(pinLine, "DEB_REVISION=") {
		t.Fatalf("the deb target forwards the revision to the role builds:\n\t%s\n"+
			"the pinned value already carries it, so the builder concatenates the two "+
			"into 0.1.0-1-1", pinLine)
	}
}

// TestPrintVersionHonoursAnExplicitRevision proves the builder's printed value is
// the release version when a revision is supplied.
//
// This is the behavioural half of the pin: the Makefile can pass `--revision`
// only if the script honours it. The development form is asserted absent for the
// same reason the release asserts it: a script that ignored the flag would print
// a development string and the Makefile assertion above would still pass.
func TestPrintVersionHonoursAnExplicitRevision(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("cannot resolve the project root: %v", err)
	}
	versionBytes, err := os.ReadFile(filepath.Join(root, "VERSION"))
	if err != nil {
		t.Fatalf("cannot read VERSION: %v", err)
	}
	version := strings.TrimSpace(string(versionBytes))

	command := exec.Command("bash", filepath.Join(root, "scripts", "make-deb.sh"),
		"--print-version", "--revision", "1")
	command.Dir = root
	output, err := command.Output()
	if err != nil {
		t.Fatalf("--print-version --revision 1 failed: %v", err)
	}
	got := strings.TrimSpace(string(output))
	want := version + "-1"
	if got != want {
		t.Fatalf("--print-version --revision 1 printed %q, want %q; the release path "+
			"cannot pin a release version if the builder ignores the revision", got, want)
	}
	if strings.Contains(got, "dev") {
		t.Fatalf("--print-version --revision 1 printed the development form %q, so a "+
			"release would build a package the release target cannot find", got)
	}
}
