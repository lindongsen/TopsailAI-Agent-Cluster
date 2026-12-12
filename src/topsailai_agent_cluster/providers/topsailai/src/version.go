package main

import (
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"strings"
)

// This file implements the product-wide binary version output contract for this
// Provider.
//
// The contract is recorded in the topsailai-data note
// note--topsailai--binary-version-output-contract, and every binary in the product
// line answers -v and --version with the same nine fields so one inspection script
// parses every component.
//
// The implementation is repeated here rather than imported, because this Provider
// is an independent Go module and must not depend on a Cluster package. The
// duplication is deliberate and bounded: the shape is fixed by the contract, and
// the guard test in this module asserts the field set so a drift is caught here
// instead of being discovered by a consumer.

// providerCommit is the source revision this Provider was built from.
//
// It is a var rather than a const so the packaging build can set it with
// `-ldflags -X`. A const cannot be overridden: `-X` on a const is a silent no-op
// that exits 0 and leaves the literal in place.
var providerCommit = "unknown"

// providerTreeState is "clean" or "dirty", decided at build time.
//
// It is a separate field rather than a suffix on the commit, because a dirty tree
// means the binary contains code that is not in HEAD: reporting the bare hash would
// point an investigation at source that does not match the running bytes.
var providerTreeState = "unknown"

// providerBuildDate is the UTC instant this Provider was built, in RFC 3339 form.
var providerBuildDate = "unknown"

// providerIdentity is the machine-readable form of the same facts.
//
// It is a struct rather than a map so the field order is stable and a script can
// rely on the shape. The key set is the contract and must not change without a
// deliberate migration.
type providerIdentity struct {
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

// providerComponent is the name this binary reports.
//
// It is the executable name with no directory and no extension, so an operator who
// receives a pasted block can tell which program produced it.
const providerComponent = "agent-cluster-provider-topsailai"

// currentProviderIdentity returns the identity of this binary.
func currentProviderIdentity() providerIdentity {
	toolchain := runtime.Version()
	if toolchain == "" {
		// An empty runtime version is not a version, so it is reported as absent
		// rather than as a blank value a consumer would have to special-case.
		toolchain = "unknown"
	}
	return providerIdentity{
		Component: providerComponent,
		Version:   providerVersion,
		Commit:    providerCommit,
		TreeState: providerTreeState,
		BuildDate: providerBuildDate,
		Toolchain: toolchain,
		Compiler:  runtime.Compiler,
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
	}
}

// writeProviderVersion renders the identity for a human who is diagnosing a
// deployment.
//
// The first line carries the component name and the version, because the two most
// common machine uses are `head -1` and `awk 'NR==1{print $2}'`. The labels are
// padded so every value starts in the same column, and the platform is merged into
// the toolchain line because the JSON form carries os and arch as separate keys.
func writeProviderVersion(out io.Writer) error {
	identity := currentProviderIdentity()
	_, err := fmt.Fprintf(out,
		"%s %s\n  %-10s %s\n  %-10s %s\n  %-10s %s\n  %-10s %s\n  %-10s %s\n",
		identity.Component, identity.Version,
		"commit:", identity.Commit,
		"treeState:", identity.TreeState,
		"buildDate:", identity.BuildDate,
		"toolchain:", identity.Toolchain+" "+identity.OS+"/"+identity.Arch,
		"compiler:", identity.Compiler,
	)
	return err
}

// writeProviderVersionJSON renders the same facts as one structured line.
//
// It is one line so grep, cut and `jq -r` all work, and it replaces the
// human-readable output instead of appending to it.
func writeProviderVersionJSON(out io.Writer) error {
	encoded, err := json.Marshal(currentProviderIdentity())
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%s\n", encoded)
	return err
}

// providerVersionRequested reports whether the raw arguments ask for the identity.
//
// The request is detected on the raw arguments rather than through the flag set
// because Go's flag package stops parsing at the first positional argument. A "--"
// terminator ends the scan, because after it every token is data.
//
// The two spellings are matched as whole tokens rather than by option name, because
// "-v=false" and "--v" are not the documented request.
func providerVersionRequested(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "-v" || arg == "--version" {
			return true
		}
	}
	return false
}

// providerVersionJSONRequested reports whether the raw arguments ask for the
// structured form.
//
// It scans the raw arguments for the same reason providerVersionRequested does, and
// it honours the "--" terminator and an explicit "--json=false" because a caller
// that stated the opposite must not receive a document.
func providerVersionJSONRequested(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			// A bare word is data, never an option. Without this guard a
			// positional value that happens to spell "json" would select the
			// structured form.
			continue
		}
		name := strings.TrimLeft(arg, "-")
		hasValue := false
		if index := strings.Index(name, "="); index >= 0 {
			name = name[:index]
			hasValue = true
		}
		if name != "json" {
			continue
		}
		if !hasValue {
			return true
		}
		return strings.TrimPrefix(arg, "--json=") != "false"
	}
	return false
}
