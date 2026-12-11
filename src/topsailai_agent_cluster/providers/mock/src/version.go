package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"runtime"
	"strings"
)

// This file implements the product-wide binary version output contract for the
// Mock Provider.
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
//
// The Mock is a test artifact, but it is also the executable reference the
// conformance and BDD suites drive. A reference implementation that answered a
// different shape would teach every future Provider the wrong contract.

// mockCommit is the source revision this binary was built from.
//
// It is a var rather than a const so a build can set it with `-ldflags -X`. A const
// cannot be overridden: `-X` on a const is a silent no-op that exits 0 and leaves
// the literal in place.
var mockCommit = "unknown"

// mockTreeState is "clean" or "dirty", decided at build time.
//
// It is a separate field rather than a suffix on the commit, because a dirty tree
// means the binary contains code that is not in HEAD.
var mockTreeState = "unknown"

// mockBuildDate is the UTC instant this binary was built, in RFC 3339 form.
var mockBuildDate = "unknown"

// mockVersion is the version this binary reports.
//
// The fallback is deliberately not a release number, because a binary built outside
// the packaging script has no package version to inherit.
var mockVersion = "0.0.0-unpackaged"

// mockComponent is the name this binary reports.
const mockComponent = "agent-cluster-provider-mock"

// mockIdentity is the machine-readable form of the same facts.
//
// It is a struct rather than a map so the field order is stable and a script can
// rely on the shape. The key set is the contract and must not change without a
// deliberate migration.
type mockIdentity struct {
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

// currentMockIdentity returns the identity of this binary.
func currentMockIdentity() mockIdentity {
	toolchain := runtime.Version()
	if toolchain == "" {
		// An empty runtime version is not a version, so it is reported as absent
		// rather than as a blank value a consumer would have to special-case.
		toolchain = "unknown"
	}
	return mockIdentity{
		Component: mockComponent,
		Version:   mockVersion,
		Commit:    mockCommit,
		TreeState: mockTreeState,
		BuildDate: mockBuildDate,
		Toolchain: toolchain,
		Compiler:  runtime.Compiler,
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
	}
}

// writeMockVersion renders the identity for a human who is diagnosing a
// deployment.
//
// The first line carries the component name and the version, because the two most
// common machine uses are `head -1` and `awk 'NR==1{print $2}'`. The labels are
// padded so every value starts in the same column, and the platform is merged into
// the toolchain line because the JSON form carries os and arch as separate keys.
func writeMockVersion(out io.Writer) error {
	identity := currentMockIdentity()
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

// writeMockVersionJSON renders the same facts as one structured line.
//
// It is one line so grep, cut and `jq -r` all work, and it replaces the
// human-readable output instead of appending to it.
func writeMockVersionJSON(out io.Writer) error {
	encoded, err := json.Marshal(currentMockIdentity())
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%s\n", encoded)
	return err
}

// mockValueOptionNames reports the options that consume the following argument.
//
// The set is derived from the same declaration parseOptions uses, so the two cannot
// disagree: a newly added option is covered without a second list. A hand-written
// list would silently stop protecting the moment an option was added, and the
// addition would look unrelated to the version scan.
//
// The distinction is the one flag package makes: a boolean option never consumes the
// following argument, so its value cannot be mistaken for an option. Every other
// kind does, including a Func option, which takes exactly one argument.
func mockValueOptionNames() map[string]bool {
	var options mockOptions
	flags := flag.NewFlagSet(mockComponent, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	registerOptions(flags, &options)

	names := make(map[string]bool)
	flags.VisitAll(func(one *flag.Flag) {
		if _, isBoolean := one.Value.(interface{ IsBoolFlag() bool }); isBoolean {
			return
		}
		names[one.Name] = true
	})
	return names
}

// mockVersionRequested reports whether the raw arguments ask for the identity.
//
// The request is detected on the raw arguments rather than through the flag set
// because Go's flag package stops parsing at the first positional argument, and the
// Mock accepts positional-free argv only by convention. A "--" terminator ends the
// scan, because after it every token is data.
//
// valueOptions names the options that consume the following argument, so a value
// that happens to be "-v" is not misread as the flag. The Mock accepts many such
// options, and "--record-file -v" names a file called "-v": a scan that ignored the
// value would answer a version request the operator never made, and the answer would
// replace the command they did write.
//
// The two spellings are matched as whole tokens rather than by option name, because
// "-v=false" and "--v" are not the documented request.
func mockVersionRequested(args []string) bool {
	return mockScan(args, func(name string, hasValue bool, arg string) (bool, bool) {
		if arg == "-v" || arg == "--version" {
			return true, true
		}
		return false, false
	})
}

// mockVersionJSONRequested reports whether the raw arguments ask for the structured
// form.
//
// It scans the raw arguments for the same reason mockVersionRequested does, and it
// honours the "--" terminator and an explicit "--json=false" because a caller that
// stated the opposite must not receive a document. The first --json decides the
// answer: continuing past an explicit false would let a later bare --json override a
// statement the operator made deliberately.
func mockVersionJSONRequested(args []string) bool {
	return mockScan(args, func(name string, hasValue bool, arg string) (bool, bool) {
		if name != "json" {
			return false, false
		}
		if !hasValue {
			return true, true
		}
		return true, strings.TrimPrefix(arg, "--json=") != "false"
	})
}

// mockScan walks the raw arguments once, skipping the value of a value-taking
// option.
//
// The walk lives here rather than in each caller because the two scans differ only in
// what they look for. A second copy of the value-skipping rule would agree today and
// diverge the first time an option spelling changed, and the divergence would be
// invisible because both copies would still compile.
func mockScan(args []string, match func(name string, hasValue bool, arg string) (bool, bool)) bool {
	valueOptions := mockValueOptionNames()
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			return false
		}
		name, hasValue := mockSplitOptionName(arg)
		if name == "" {
			// A bare word is data, never an option. Without this guard a
			// positional value that happens to spell "json" would select the
			// structured form.
			continue
		}
		if matched, answer := match(name, hasValue, arg); matched {
			return answer
		}
		if !hasValue && valueOptions[name] && index+1 < len(args) {
			index++
		}
	}
	return false
}

// mockSplitOptionName reports the option name without its leading dashes and whether
// the value was attached with "=".
//
// An argument that is not spelled as an option reports no name at all, so a bare
// positional word can never be read as an option.
func mockSplitOptionName(arg string) (string, bool) {
	if !strings.HasPrefix(arg, "-") || arg == "-" {
		return "", false
	}
	name := strings.TrimLeft(arg, "-")
	if index := strings.Index(name, "="); index >= 0 {
		return name[:index], true
	}
	return name, false
}
