// Author: DawsonLin
// Purpose: Contract tests for the init-system integration the role packages ship.
//
// These tests exist because the unit and the maintainer scripts are the only part of
// the package that decides whether a node is supervised, and nothing else in the
// suite reads them. A unit that names a non-existent ExecStart, or a postinst that
// starts a service on a node without an init system, installs cleanly and fails only
// at boot, which is the worst moment to discover it.
package packaging_test

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

// TestRolePackagesShipAnInitSystemUnit proves each role package carries a unit named
// after the role.
//
// The unit ships with the binary package rather than the config package, so a node
// that installs the binary alone still has a unit. That placement is what makes the
// failure mode a missing EnvironmentFile at start instead of a node with no
// supervision at all, and it is the reason this assertion belongs to the role
// package.
func TestRolePackagesShipAnInitSystemUnit(t *testing.T) {
	packages := buildDebPackages(t)
	for _, role := range []string{"server", "endpoint"} {
		pkg := packages[role]
		unit := "./lib/systemd/system/agent-cluster-" + role + ".service"
		entry, ok := pkg.entries[unit]
		if !ok {
			t.Fatalf("%s package does not ship %s", role, unit)
		}
		if entry.mode != "rw-r--r--" {
			t.Errorf("%s unit mode = %q, want rw-r--r--", role, entry.mode)
		}
	}
}

// TestRoleUnitRunsTheForegroundAction proves the unit's ExecStart reaches the
// controller's foreground action rather than its background one.
//
// This is the assertion that keeps the unit from supervising a forking wrapper. The
// `start` action forks and returns, so a unit naming it would hold the wrapper as its
// main process and leave the daemon outside its custody: a stop would signal the
// wrapper while the daemon kept serving. The `exec` action replaces the controller
// with the daemon, so the supervised process and the serving process are the same
// one, and only that spelling makes the unit's stop meaningful.
func TestRoleUnitRunsTheForegroundAction(t *testing.T) {
	packages := buildDebPackages(t)
	for _, role := range []string{"server", "endpoint"} {
		body := packageFile(t, packages[role], "./lib/systemd/system/agent-cluster-"+role+".service")
		if !strings.Contains(body, " exec\n") {
			t.Errorf("%s unit ExecStart does not reach the exec action:\n%s", role, body)
		}
		// The background action must not appear as the ExecStart target. A unit that
		// named `start` would look correct in review because the word is the obvious
		// one, and the defect would appear only as a service that reports stopped
		// while it is still listening.
		if strings.Contains(body, "node.conf start\n") {
			t.Errorf("%s unit ExecStart reaches the forking start action", role)
		}
	}
}

// TestRoleUnitKeepsAgentsAliveAcrossARestart proves the unit does not signal the
// whole control group.
//
// The Endpoint starts a Provider CLI as a child, and the Provider starts the Agents,
// so those Agents inherit the unit's cgroup. The default KillMode=control-group sends
// SIGTERM to every process in that cgroup, which would make an Endpoint restart an
// Agent outage. The architecture forbids that: the Endpoint is a controller, not an
// Agent supervisor. This assertion is the only thing standing between a future
// "simplify the unit" edit and that outage, because the directive looks redundant to
// anyone who has not read the Provider's process model.
func TestRoleUnitKeepsAgentsAliveAcrossARestart(t *testing.T) {
	packages := buildDebPackages(t)
	for _, role := range []string{"server", "endpoint"} {
		body := packageFile(t, packages[role], "./lib/systemd/system/agent-cluster-"+role+".service")
		if !strings.Contains(body, "KillMode=process\n") {
			t.Errorf("%s unit does not set KillMode=process, so a restart would kill every Agent in the cgroup:\n%s", role, body)
		}
	}
}

// TestRoleUnitDoesNotUseEnvironmentFile proves the unit leaves node.conf to the
// controller.
//
// node.conf carries ADAPTERS as a multi-line single-quoted JSON document, and the
// controller reads the file with `set -a` followed by `. node.conf`, which keeps that
// value whole. systemd's EnvironmentFile parser has no multi-line rule: measured on
// this host it read ROLE and ENDPOINT_ID correctly and produced an empty ADAPTERS, so
// a unit relying on it would start an Endpoint with zero adapters while the file on
// disk declared a full capability set. That failure is silent, because the Endpoint
// connects, reports healthy and advertises nothing.
func TestRoleUnitDoesNotUseEnvironmentFile(t *testing.T) {
	packages := buildDebPackages(t)
	for _, role := range []string{"server", "endpoint"} {
		body := packageFile(t, packages[role], "./lib/systemd/system/agent-cluster-"+role+".service")
		for _, line := range strings.Split(body, "\n") {
			trimmed := strings.TrimSpace(line)
			// A comment may name the directive while explaining why it is absent, so
			// only an active assignment counts as a violation.
			if strings.HasPrefix(trimmed, "#") {
				continue
			}
			if strings.HasPrefix(trimmed, "EnvironmentFile=") {
				t.Errorf("%s unit declares %q, which cannot parse the multi-line ADAPTERS value", role, trimmed)
			}
		}
	}
}

// TestRoleUnitSetsHomeForTheProviderCli proves the unit supplies HOME, because a
// system service does not inherit one and the Provider CLI derives its task
// directory from it.
//
// Measured on this host: with HOME unset, `topsailai workspace list --json --local`
// fell back to the hardcoded /topsailai, found no task directory, and returned
// `{"items": [], "total": 0}`. With HOME=/root the same command returned four live
// sessions. The Endpoint therefore connected, reported healthy, published a fresh
// observation time, and advertised an empty inventory, so every signal said the node
// was working while the table said the machine had no agents.
//
// The value must be `%h` rather than a literal path, so it follows a future `User=`
// directive instead of pinning one account's home. The directive must also be an
// active assignment: a comment that explains the reason is not a fix.
func TestRoleUnitSetsHomeForTheProviderCli(t *testing.T) {
	packages := buildDebPackages(t)
	for _, role := range []string{"server", "endpoint"} {
		body := packageFile(t, packages[role], "./lib/systemd/system/agent-cluster-"+role+".service")
		found := false
		for _, line := range strings.Split(body, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "#") {
				continue
			}
			if trimmed == "Environment=HOME=%h" {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s unit does not set Environment=HOME=%%h, so the Provider CLI resolves its task directory to the /topsailai fallback and reports an empty inventory:\n%s", role, body)
		}
	}
}

// TestRoleUnitRemovesThePidFileAfterStop proves the unit cleans up the pid file that
// the foreground action writes.
//
// systemd signals the main process directly, so the controller's own stop path never
// runs and the pid file survives. A surviving file is not a correctness failure,
// because the controller validates the recorded pid with `kill -0` before trusting it,
// but it makes `status` print a pid that no longer exists. The command must run
// through a shell: systemd executes ExecStopPost without one, so a `*.pid` glob would
// be passed to `rm` literally and match nothing while `rm -f` still exited zero.
func TestRoleUnitRemovesThePidFileAfterStop(t *testing.T) {
	packages := buildDebPackages(t)
	for _, role := range []string{"server", "endpoint"} {
		body := packageFile(t, packages[role], "./lib/systemd/system/agent-cluster-"+role+".service")
		if !strings.Contains(body, "ExecStopPost=") {
			t.Errorf("%s unit has no ExecStopPost, so a stopped service leaves a stale pid file:\n%s", role, body)
			continue
		}
		if !strings.Contains(body, "/bin/sh -c") {
			t.Errorf("%s unit ExecStopPost does not run through a shell, so its glob cannot expand", role)
		}
	}
}

// TestRolePackagesShipMaintainerScripts proves both hooks are present and executable.
//
// dpkg runs a maintainer script only when it is executable, and a non-executable hook
// is skipped without a diagnostic: the package installs, the unit is unpacked, and
// nothing enables or starts it. The mode is therefore part of the contract, not a
// packaging detail.
func TestRolePackagesShipMaintainerScripts(t *testing.T) {
	packages := buildDebPackages(t)
	for _, role := range []string{"server", "endpoint"} {
		pkg := packages[role]
		for _, script := range []string{"postinst", "prerm"} {
			// The mode is read from the control archive listing rather than from the
			// payload entries, because maintainer scripts live in the control area and
			// never appear in the payload. dpkg silently skips a hook that is not
			// executable, so the mode is part of the contract.
			mode := controlFileMode(t, pkg, script)
			if mode == "" {
				t.Fatalf("%s package does not ship %s", role, script)
			}
			if mode != "rwxr-xr-x" {
				t.Errorf("%s %s mode = %q, want rwxr-xr-x; dpkg silently skips a non-executable hook", role, script, mode)
			}
		}
	}
}

// TestRoleMaintainerScriptsNameTheirOwnRole proves the role substitution reached both
// hooks.
//
// One template serves both roles, so an unsubstituted @ROLE@ would make the Server
// package enable and start the Endpoint unit. That failure is worse than a missing
// unit: the wrong service starts, the right one never does, and the package reports
// success.
func TestRoleMaintainerScriptsNameTheirOwnRole(t *testing.T) {
	packages := buildDebPackages(t)
	for _, role := range []string{"server", "endpoint"} {
		pkg := packages[role]
		for _, script := range []string{"postinst", "prerm"} {
			body := controlFile(t, pkg, script)
			if strings.Contains(body, "@ROLE@") {
				t.Errorf("%s %s still contains the @ROLE@ placeholder", role, script)
			}
			if !strings.Contains(body, `ROLE="`+role+`"`) {
				t.Errorf("%s %s does not name role %q:\n%s", role, script, role, body)
			}
		}
	}
}

// TestRoleMaintainerScriptsGuardTheInitSystem proves the hooks do not call systemctl
// on a node whose init system is not systemd.
//
// The same package installs into a container image, where PID 1 is not systemd and
// calling systemctl fails with a message about the bus that reads like a broken
// deployment rather than an absent init system. The guard is `/run/systemd/system`,
// which exists only while systemd is running, so it distinguishes "systemd is the
// init system" from "the systemctl binary happens to be installed".
func TestRoleMaintainerScriptsGuardTheInitSystem(t *testing.T) {
	packages := buildDebPackages(t)
	for _, role := range []string{"server", "endpoint"} {
		pkg := packages[role]
		for _, script := range []string{"postinst", "prerm"} {
			body := controlFile(t, pkg, script)
			if !strings.Contains(body, "/run/systemd/system") {
				t.Errorf("%s %s does not guard on /run/systemd/system:\n%s", role, script, body)
			}
		}
	}
}

// TestRoleMaintainerScriptsHonourThePolicyLayer proves the hooks start and stop the
// service through deb-systemd-invoke rather than systemctl.
//
// deb-systemd-invoke consults policy-rc.d, which is what keeps a package build from
// starting a daemon inside the build environment. A hook that called systemctl
// directly would ignore that policy and start a service in an image builder.
func TestRoleMaintainerScriptsHonourThePolicyLayer(t *testing.T) {
	packages := buildDebPackages(t)
	for _, role := range []string{"server", "endpoint"} {
		pkg := packages[role]
		postinst := controlFile(t, pkg, "postinst")
		if !strings.Contains(postinst, "deb-systemd-invoke start") {
			t.Errorf("%s postinst does not start through deb-systemd-invoke:\n%s", role, postinst)
		}
		prerm := controlFile(t, pkg, "prerm")
		if !strings.Contains(prerm, "deb-systemd-invoke stop") {
			t.Errorf("%s prerm does not stop through deb-systemd-invoke:\n%s", role, prerm)
		}
	}
}

// TestRolePrermStopsOnlyOnRemove proves an upgrade does not stop the service.
//
// The new package's postinst does not start the service again, so a prerm that
// stopped on upgrade would turn every package upgrade into a service outage. The
// running process is expected to keep serving across an upgrade, and the operator
// restarts it when they choose.
func TestRolePrermStopsOnlyOnRemove(t *testing.T) {
	packages := buildDebPackages(t)
	for _, role := range []string{"server", "endpoint"} {
		body := controlFile(t, packages[role], "prerm")
		// The stop must sit inside the remove branch. Checking the branch label and
		// the stop in one body is enough here because the script has exactly one stop
		// call, and the upgrade branch is asserted to be empty of one.
		// The stop must sit inside the remove branch, so the branch body is isolated
		// first. Searching the whole script for the stop call is not enough: the
		// comment above the branch names the same command while explaining why it is
		// used, so a whole-body search finds the comment and reports the stop as
		// happening before the branch.
		removeIndex := strings.Index(body, "\n    remove)")
		if removeIndex < 0 {
			t.Fatalf("%s prerm has no remove branch:\n%s", role, body)
		}
		branch := body[removeIndex:]
		if end := strings.Index(branch, ";;"); end >= 0 {
			branch = branch[:end]
		}
		if !strings.Contains(branch, "deb-systemd-invoke stop") {
			t.Errorf("%s prerm does not stop inside the remove branch, so a removal would leave the daemon running:\n%s", role, branch)
		}
		// The upgrade branch must not stop the service, because the new package's
		// postinst does not start it again.
		upgradeIndex := strings.Index(body, "upgrade | failed-upgrade")
		if upgradeIndex >= 0 {
			upgradeBranch := body[upgradeIndex:]
			if end := strings.Index(upgradeBranch, ";;"); end >= 0 {
				upgradeBranch = upgradeBranch[:end]
			}
			if strings.Contains(upgradeBranch, "deb-systemd-invoke stop") {
				t.Errorf("%s prerm stops on upgrade, which turns every upgrade into an outage", role)
			}
		}
	}
}

// packageFile reads one payload file out of a built package.
//
// The payload is read from the archive rather than from the staging tree, because the
// staging tree is what the build intended and the archive is what dpkg installs. A
// file that exists in staging but was never added to the package is exactly the
// defect these tests exist to catch.
func packageFile(t *testing.T, pkg *debPackage, path string) string {
	t.Helper()
	command := exec.Command("dpkg-deb", "--fsys-tarfile", pkg.path)
	archive, err := command.Output()
	if err != nil {
		t.Fatalf("reading %s: %v", pkg.path, err)
	}
	extract := exec.Command("tar", "-xO", path)
	extract.Stdin = bytes.NewReader(archive)
	body, err := extract.Output()
	if err != nil {
		t.Fatalf("extracting %s from %s: %v", path, pkg.path, err)
	}
	return string(body)
}

// controlFile reads one maintainer script out of a built package.
//
// The maintainer scripts live in the control area, which is a separate archive from
// the payload. Reading them from the payload archive would fail with "not found in
// archive" and look like a missing script, so the two readers are kept apart rather
// than sharing one helper with a conditional.
func controlFile(t *testing.T, pkg *debPackage, name string) string {
	t.Helper()
	command := exec.Command("dpkg-deb", "--ctrl-tarfile", pkg.path)
	archive, err := command.Output()
	if err != nil {
		t.Fatalf("reading control archive of %s: %v", pkg.path, err)
	}
	extract := exec.Command("tar", "-xO", "./"+name)
	extract.Stdin = bytes.NewReader(archive)
	body, err := extract.Output()
	if err != nil {
		t.Fatalf("extracting %s from %s: %v", name, pkg.path, err)
	}
	return string(body)
}

// controlFileMode reports the permission string of one control-area file, or an
// empty string when the file is absent.
//
// The listing is parsed rather than the file content, because the mode is what
// decides whether dpkg runs the hook at all. A hook with the right content and the
// wrong mode installs without a diagnostic and never executes.
func controlFileMode(t *testing.T, pkg *debPackage, name string) string {
	t.Helper()
	command := exec.Command("dpkg-deb", "--ctrl-tarfile", pkg.path)
	archive, err := command.Output()
	if err != nil {
		t.Fatalf("reading control archive of %s: %v", pkg.path, err)
	}
	list := exec.Command("tar", "-tv")
	list.Stdin = bytes.NewReader(archive)
	listing, err := list.Output()
	if err != nil {
		t.Fatalf("listing control archive of %s: %v", pkg.path, err)
	}
	for _, line := range strings.Split(string(listing), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		if fields[5] != "./"+name {
			continue
		}
		if len(fields[0]) == 10 {
			return fields[0][1:]
		}
	}
	return ""
}
