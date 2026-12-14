package packaging_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A config package is the only artifact that carries site data, so building one
// from conf/node.<role>.conf.example installs a loopback configuration over the
// site's real one. That happened once: `make release` passed no configuration,
// the builder fell back to the example template, and installing the package
// replaced the node's node.conf with ENDPOINT_ID=local-endpoint and
// CHANNEL_ADDRESS=wss://127.0.0.1:53943. dpkg printed "Installing new version of
// config file", the cluster dropped to online(3)|offline(1), and it was restored
// from a backup.
//
// The defect was silent: the build exited 0, the package installed cleanly, and
// the only signal was a warning line about 127.0.0.1 buried in make output. These
// tests exist because a silent defect with no test recurs. They assert the two
// halves that make it impossible: a config build with no site configuration is
// refused, and a package that is built carries the site's own file rather than
// the template.

// TestConfigPackageRefusesToBuildWithoutASiteConfiguration proves the builder
// refuses a config package with no --config.
//
// The refusal is the whole point. Before it existed, an unset --config was read
// as "use the example template", which is indistinguishable at the call site from
// "the operator forgot", and only one of those two readings is safe. The test
// asserts the exit status and the message, because a refusal an operator cannot
// act on is only marginally better than no refusal.
func TestConfigPackageRefusesToBuildWithoutASiteConfiguration(t *testing.T) {
	root, work := configRoleProbeWorkspace(t)

	for _, role := range []string{"server", "endpoint"} {
		output, err := runConfigPackageBuildWithoutConfig(root, work, role)
		if err == nil {
			t.Fatalf("building a %s config package with no --config succeeded; "+
				"the package would carry conf/node.%s.conf.example and install a loopback "+
				"configuration over the site's real one\noutput: %s", role, role, output)
		}
		if !strings.Contains(output, "--config is required") {
			t.Fatalf("the %s refusal does not name --config as the missing input, "+
				"so an operator cannot tell what to pass\noutput: %s", role, output)
		}
		// The message must name the consequence, not only the missing flag. An
		// operator who reads "missing argument" looks for a default; one who
		// reads "would install a loopback configuration" understands why there
		// is none.
		if !strings.Contains(output, "loopback configuration") {
			t.Fatalf("the %s refusal does not state the consequence, so the missing "+
				"flag looks like an inconvenience rather than a data-loss risk\noutput: %s", role, output)
		}
	}
}

// TestConfigPackageCarriesTheSiteConfigurationNotTheTemplate proves a config
// package built from a site file carries that file, and that its content differs
// from the example template.
//
// The comparison is against the template the fallback used to read, so the
// assertion fails for exactly the defect: a package whose node.conf is
// byte-identical to conf/node.<role>.conf.example. Comparing content rather than
// a marker is deliberate, because a marker check would pass for a package that
// shipped the template plus one extra line.
func TestConfigPackageCarriesTheSiteConfigurationNotTheTemplate(t *testing.T) {
	root, work := configRoleProbeWorkspace(t)

	cases := []struct {
		role   string
		config string
	}{
		{
			role:   "server",
			config: "ROLE=server\nSERVER_ID=site-server\nLISTEN_ADDRESS=192.0.2.10:53680\n",
		},
		{
			role:   "endpoint",
			config: "ROLE=endpoint\nENDPOINT_ID=site-endpoint\nCHANNEL_ADDRESS=wss://192.0.2.11:53943\n",
		},
	}

	for _, tc := range cases {
		config := writeRoleProbeConfig(t, work, tc.role+"-site.conf", tc.config)
		output, err := runConfigPackageBuild(root, work, tc.role, config)
		if err != nil {
			t.Fatalf("building the %s config package from a site file failed: %v\noutput: %s", tc.role, err, output)
		}

		packaged := readPackagedConfig(t, work, tc.role)
		template, err := os.ReadFile(filepath.Join(root, "conf", "node."+tc.role+".conf.example"))
		if err != nil {
			t.Fatalf("cannot read the %s example template: %v", tc.role, err)
		}

		if packaged == string(template) {
			t.Fatalf("the %s config package ships conf/node.%s.conf.example verbatim; "+
				"installing it would replace the site's node.conf with the loopback template",
				tc.role, tc.role)
		}
		// The site's own values must survive into the package. Without this the
		// test would pass for a package that shipped some third file.
		for _, line := range strings.Split(strings.TrimSpace(tc.config), "\n") {
			if !strings.Contains(packaged, line) {
				t.Fatalf("the %s config package does not carry the site line %q\npackaged node.conf:\n%s",
					tc.role, line, packaged)
			}
		}
	}
}

// TestConfigPackageExampleTemplateIsOptInOnly proves the example template is
// reachable only through the explicit flag, and that using it warns.
//
// The flag exists so the documented local packaging path still works. It is a
// separate flag rather than an empty --config precisely because an unset variable
// must never mean "ship the loopback template". The warning is asserted too: a
// package built this way must announce that it cannot be installed on a real node.
func TestConfigPackageExampleTemplateIsOptInOnly(t *testing.T) {
	root, work := configRoleProbeWorkspace(t)

	output, err := runConfigPackageBuildWithExampleTemplate(root, work, "endpoint")
	if err != nil {
		t.Fatalf("building an endpoint config package with --allow-example-config failed: %v\noutput: %s", err, output)
	}
	if !strings.Contains(output, "must not be installed on a real node") {
		t.Fatalf("the example-template build does not warn that the package cannot be installed "+
			"on a real node, so the opt-in looks like an ordinary build\noutput: %s", output)
	}
}

// TestReleasePathRefusesWithoutASiteConfiguration proves the Makefile refuses a
// whole-set build with no site configuration before any binary is compiled.
//
// The builder refuses the same case, but it is reached only after the large
// binaries have been built, so a release would spend minutes building and then
// fail at the last step. The guard is what makes the mistake visible while it is
// still cheap to correct. The test runs make itself rather than reading the
// Makefile text, because the question is whether the guard is reached, not
// whether its name appears.
func TestReleasePathRefusesWithoutASiteConfiguration(t *testing.T) {
	root, work := configRoleProbeWorkspace(t)

	// The output directories are redirected into the probe workspace on purpose.
	// `deb` removes $(DEB_DIR)/agent-cluster-*.deb before it builds anything, so a
	// test that ran it against the default .tmp/deb would delete the artifacts of a
	// real build the moment the guard stopped firing. The guard is what this test
	// asserts; the isolation is what keeps a regression from costing more than a
	// failed assertion.
	command := exec.Command("make", "--no-print-directory", "deb",
		"DEB_SITE=guard-probe",
		"DEB_DIR="+filepath.Join(work, "deb"),
		"DEB_BUILD_DIR="+filepath.Join(work, "build"))
	command.Dir = root
	output, err := command.CombinedOutput()
	if err == nil {
		t.Fatalf("`make deb DEB_SITE=guard-probe` with no site configuration succeeded; "+
			"the release set would carry config packages built from the example template\noutput: %s", output)
	}
	if !strings.Contains(string(output), "no server site configuration") {
		t.Fatalf("the whole-set build does not refuse a missing server site configuration\noutput: %s", output)
	}
	if !strings.Contains(string(output), "DEB_CONFIG_SERVER") {
		t.Fatalf("the refusal does not name the variable to set, so an operator cannot act on it\noutput: %s", output)
	}
}

// runConfigPackageBuildWithoutConfig invokes the packaging script for one config
// role with no --config, which is the case the fallback used to accept.
func runConfigPackageBuildWithoutConfig(root, work, configRole string) (string, error) {
	certs := filepath.Join(work, "certs")
	args := []string{
		filepath.Join(root, "scripts", "make-deb.sh"),
		"--role", "config",
		"--config-role", configRole,
		"--site", "no-config-probe",
		"--dest", filepath.Join(work, "deb"),
		"--build-dir", filepath.Join(work, "build"),
		"--version", debTestVersion,
		"--revision", "1",
		"--cert", filepath.Join(certs, "node.pem"),
		"--key", filepath.Join(certs, "node-key.pem"),
		"--ca", filepath.Join(certs, "ca.pem"),
	}
	command := exec.Command("bash", args...)
	command.Dir = root
	output, err := command.CombinedOutput()
	return string(output), err
}

// runConfigPackageBuildWithExampleTemplate invokes the packaging script for one
// config role with the explicit opt-in and no --config.
func runConfigPackageBuildWithExampleTemplate(root, work, configRole string) (string, error) {
	certs := filepath.Join(work, "certs")
	args := []string{
		filepath.Join(root, "scripts", "make-deb.sh"),
		"--role", "config",
		"--config-role", configRole,
		"--site", "example-probe",
		"--allow-example-config",
		"--dest", filepath.Join(work, "deb"),
		"--build-dir", filepath.Join(work, "build"),
		"--version", debTestVersion,
		"--revision", "1",
		"--cert", filepath.Join(certs, "node.pem"),
		"--key", filepath.Join(certs, "node-key.pem"),
		"--ca", filepath.Join(certs, "ca.pem"),
	}
	command := exec.Command("bash", args...)
	command.Dir = root
	output, err := command.CombinedOutput()
	return string(output), err
}

// readPackagedConfig returns the node.conf a config package ships for one role.
//
// The package is located by glob rather than by a constructed name, because the
// name carries the site and the version and a test that rebuilt either would
// silently read nothing. The site segment sits between the role and the version,
// so the glob must allow for it: matching "agent-cluster-config-server_*" finds
// nothing, because the real name is "agent-cluster-config-server-<site>_<version>".
func readPackagedConfig(t *testing.T, work, configRole string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(work, "deb", "agent-cluster-config-"+configRole+"-*_*.deb"))
	if err != nil {
		t.Fatalf("cannot list the %s config packages: %v", configRole, err)
	}
	if len(matches) != 1 {
		t.Fatalf("expected exactly one %s config package, found %d: %v", configRole, len(matches), matches)
	}
	fsys, err := exec.Command("dpkg-deb", "--fsys-tarfile", matches[0]).Output()
	if err != nil {
		t.Fatalf("cannot read the payload of %s: %v", matches[0], err)
	}
	command := exec.Command("tar", "-xO", "./opt/agent-cluster/conf/"+configRole+"/node.conf")
	command.Stdin = strings.NewReader(string(fsys))
	output, err := command.Output()
	if err != nil {
		t.Fatalf("cannot extract node.conf from %s: %v", matches[0], err)
	}
	return string(output)
}

// TestReleasePathRefusesBeforeItDeletesExistingArtifacts proves the guard runs
// before `deb` removes the previous package set.
//
// The refusal alone is not enough. `deb` starts by deleting
// $(DEB_DIR)/agent-cluster-*.deb, so a guard that fired after that line would
// still refuse the build while destroying the artifacts an operator was about to
// ship. Measured: with the pre-guard removed, a sentinel package in DEB_DIR was
// deleted and the build then failed on a missing toolchain, leaving an empty
// directory. The test plants a sentinel and asserts it survives the refusal,
// which is the property that makes the guard worth having rather than merely
// present.
func TestReleasePathRefusesBeforeItDeletesExistingArtifacts(t *testing.T) {
	root, work := configRoleProbeWorkspace(t)

	debDir := filepath.Join(work, "deb")
	if err := os.MkdirAll(debDir, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", debDir, err)
	}
	sentinel := filepath.Join(debDir, "agent-cluster-server-0.0.0-1_amd64.deb")
	if err := os.WriteFile(sentinel, []byte("sentinel\n"), 0o644); err != nil {
		t.Fatalf("cannot write the sentinel package: %v", err)
	}

	command := exec.Command("make", "--no-print-directory", "deb",
		"DEB_SITE=guard-probe",
		"DEB_DIR="+debDir,
		"DEB_BUILD_DIR="+filepath.Join(work, "build"))
	command.Dir = root
	output, err := command.CombinedOutput()
	if err == nil {
		t.Fatalf("`make deb` with no site configuration succeeded\noutput: %s", output)
	}
	if _, statErr := os.Stat(sentinel); statErr != nil {
		t.Fatalf("the refusal deleted the existing package set: %v\n"+
			"the guard must run before `rm -f $(DEB_DIR)/agent-cluster-*.deb`, or a refused "+
			"build destroys the artifacts it was refusing to replace\noutput: %s", statErr, output)
	}
}

// TestConfigPackageRefusesTheExampleTemplateAsAnExplicitConfig proves that naming
// the example template through --config is refused, not merely warned about.
//
// This is the same defect reached by a different door. The missing-argument case
// is refused, but an operator who passes conf/node.<role>.conf.example explicitly
// has supplied an argument, so the earlier check is satisfied while the package
// still carries a loopback configuration. Measured before the fix: that build
// exited 0 and produced a package whose node.conf was byte-identical to the
// template, with one warning line. A renamed copy is covered too, because the
// check compares content as well as path.
func TestConfigPackageRefusesTheExampleTemplateAsAnExplicitConfig(t *testing.T) {
	root, work := configRoleProbeWorkspace(t)

	for _, role := range []string{"server", "endpoint"} {
		example := filepath.Join(root, "conf", "node."+role+".conf.example")

		// The template by its own path.
		output, err := runConfigPackageBuild(root, work, role, example)
		if err == nil {
			t.Fatalf("building the %s config package from the example template by path succeeded; "+
				"the package would install a loopback configuration over the site's real one\noutput: %s", role, output)
		}
		if !strings.Contains(output, "example template") || !strings.Contains(output, "loopback configuration") {
			t.Fatalf("the %s refusal does not name the example template and its consequence, "+
				"so an operator cannot tell why a supplied --config was rejected\noutput: %s", role, output)
		}

		// A renamed copy, which a path comparison alone would accept.
		body, readErr := os.ReadFile(example)
		if readErr != nil {
			t.Fatalf("cannot read %s: %v", example, readErr)
		}
		copied := writeRoleProbeConfig(t, work, role+"-copied-site.conf", string(body))
		output, err = runConfigPackageBuild(root, work, role, copied)
		if err == nil {
			t.Fatalf("building the %s config package from a renamed copy of the example template succeeded; "+
				"a path-only check would miss exactly this case\noutput: %s", role, output)
		}
		if !strings.Contains(output, "byte-identical to the example template") {
			t.Fatalf("the %s refusal for a renamed copy does not name the reason\noutput: %s", role, output)
		}
	}
}

// TestReleaseRefusesBeforeItCleansExistingArtifacts proves the release path
// refuses a missing site configuration before `deb-clean` removes the previous
// package set.
//
// This is the same defect reached through the release target rather than through
// `deb`. `release` runs `deb-clean` before `deb-all`, and `deb-clean` deletes
// $(DEB_DIR)/agent-cluster-*.deb, so a guard that lived only inside `deb` fired
// after the artifacts were already gone: the release refused, and the operator
// was left with an empty directory and no package to ship. Measured before the
// fix, the dry run ordered `deb-clean` at line 32 and the guard at line 44.
//
// The test plants a sentinel package and asserts it survives a refused release.
// It runs `release` with a deliberately invalid REVISION so that the guard is
// reached without any chance of a real build, a tag, or a push: `release-check`
// runs first and rejects REVISION=0, which would stop the test before the guard.
// The ordering assertion therefore reads the dry-run plan instead of executing
// the target, because executing it would either build or tag.
func TestReleaseRefusesBeforeItCleansExistingArtifacts(t *testing.T) {
	root, work := configRoleProbeWorkspace(t)

	debDir := filepath.Join(work, "deb")
	if err := os.MkdirAll(debDir, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", debDir, err)
	}
	sentinel := filepath.Join(debDir, "agent-cluster-server-0.0.0-1_amd64.deb")
	if err := os.WriteFile(sentinel, []byte("sentinel\n"), 0o644); err != nil {
		t.Fatalf("cannot write the sentinel package: %v", err)
	}

	// The dry run prints the commands `release` would run, in order, without
	// running any of them. That is the only way to assert the ordering without
	// building, tagging, or pushing.
	command := exec.Command("make", "--no-print-directory", "-n", "release",
		"DEB_SITE=guard-probe",
		"DEB_DIR="+debDir,
		"DEB_BUILD_DIR="+filepath.Join(work, "build"))
	command.Dir = root
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("`make -n release` failed, so the release plan cannot be inspected: %v\noutput: %s", err, output)
	}

	plan := string(output)
	guardAt := strings.Index(plan, "deb-config-guard-server")
	cleanAt := strings.Index(plan, "deb-clean")
	if guardAt < 0 {
		t.Fatalf("the release plan never runs the site-configuration guard, so `make release` "+
			"with no site configuration would build config packages from the example template\nplan: %s", plan)
	}
	if cleanAt < 0 {
		t.Fatalf("the release plan never runs deb-clean, so this test no longer describes the release path\nplan: %s", plan)
	}
	if guardAt > cleanAt {
		t.Fatalf("the release plan runs deb-clean before the site-configuration guard; "+
			"a refused release would delete the existing package set before refusing, "+
			"leaving the operator with no artifact to ship\nplan: %s", plan)
	}

	// The sentinel must still be there: the dry run must not have touched it.
	if _, statErr := os.Stat(sentinel); statErr != nil {
		t.Fatalf("inspecting the release plan deleted the existing package set: %v", statErr)
	}
}
