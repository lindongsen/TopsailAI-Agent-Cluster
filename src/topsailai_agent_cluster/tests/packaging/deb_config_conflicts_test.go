// Author: DawsonLin
// Purpose: Contract tests for the Conflicts field the config packages declare.
//
// Two config packages for the same role install the same certificate paths and
// the same node.conf, so they cannot coexist on one machine. The package name
// carries the site, which keeps two sites' artifacts distinguishable, but a name
// alone does not stop dpkg from unpacking the second one. The builder therefore
// declares a conflict against the unsuffixed virtual package, which every
// site-suffixed config package provides, so one entry covers every site without
// naming any of them.
//
// That declaration was missing for a long time: the comment above the call
// described it, but both call sites passed an empty string, so write_control's
// `if [ -n "${conflicts}" ]` never fired and no control file ever carried the
// field. Nothing failed, because dpkg's own file-clash detection still refused
// the second package — with an error that names a certificate path instead of
// saying that two sites cannot coexist. These tests pin the field itself, so the
// refusal stays the explicit one the comment promises.
package packaging_test

import (
	"strings"
	"testing"
)

// TestConfigPackagesDeclareAConflictOnTheirVirtualName proves each config
// package carries a Conflicts field naming the unsuffixed virtual package for
// its role.
//
// The assertion is on the virtual name rather than on a site-suffixed name
// because that is what makes one declaration cover every site: a package that
// conflicted with one concrete site would let a third site install alongside it.
func TestConfigPackagesDeclareAConflictOnTheirVirtualName(t *testing.T) {
	packages := buildDebPackages(t)
	for _, role := range []string{"config-server", "config-endpoint"} {
		pkg := packages[role]
		configRole := strings.TrimPrefix(role, "config-")
		want := "agent-cluster-config-" + configRole
		if pkg.conflicts == "" {
			t.Fatalf("%s declares no Conflicts field; a second config package for the same role "+
				"would be refused only by dpkg's file-clash detection, which reports a certificate "+
				"path instead of naming the conflict", role)
		}
		if pkg.conflicts != want {
			t.Fatalf("%s declares Conflicts: %q, want %q; a conflict on a concrete site name "+
				"would let a third site install alongside it", role, pkg.conflicts, want)
		}
	}
}

// TestConfigPackageConflictMatchesItsOwnVirtualName proves the conflict names the
// same virtual package the package itself provides.
//
// A conflict on a name the package does not provide would be inert: dpkg compares
// the conflict against what other installed packages provide, so a typo in either
// field silently disables the guard. Comparing the two fields catches that
// divergence without needing a second package to install.
func TestConfigPackageConflictMatchesItsOwnVirtualName(t *testing.T) {
	packages := buildDebPackages(t)
	for _, role := range []string{"config-server", "config-endpoint"} {
		pkg := packages[role]
		if pkg.provides == "" {
			t.Fatalf("%s declares no Provides field, so the binary package cannot depend on a "+
				"stable name and the conflict has nothing to match", role)
		}
		// Provides carries a version in parentheses, so only the name is compared.
		providedName := strings.Fields(pkg.provides)[0]
		if pkg.conflicts != providedName {
			t.Fatalf("%s provides %q but conflicts with %q; the two must name the same virtual "+
				"package or the conflict never matches", role, providedName, pkg.conflicts)
		}
	}
}

// TestBinaryPackagesDeclareNoConflict proves the conflict is confined to the
// config packages.
//
// The binary packages are generic and interchangeable between machines, so a
// conflict on one of them would make a legitimate multi-role node uninstallable.
// The node package in particular is a dependency of every other package, so a
// conflict there would refuse the whole product.
func TestBinaryPackagesDeclareNoConflict(t *testing.T) {
	packages := buildDebPackages(t)
	for _, role := range []string{"node", "server", "endpoint", "provider-topsailai"} {
		pkg := packages[role]
		if pkg.conflicts != "" {
			t.Fatalf("%s declares Conflicts: %q; the binary packages are generic and must stay "+
				"installable beside each other", role, pkg.conflicts)
		}
	}
}
