// Package version reports the identity of one cluster binary.
//
// The values are injected at build time through -ldflags -X, so a packaged
// binary can state which release it came from while a binary that was never
// packaged cannot claim a release identity. They are variables rather than
// constants because -X is silently ineffective on a constant: the build
// succeeds, exits zero, and leaves the literal in place.
//
// The output shape is a product-wide contract, not a local choice. Every binary
// in the product line answers -v and --version with the same nine fields, so one
// inspection script parses every component and an operator reading a pasted block
// knows which program and which build answered. The contract is recorded in the
// topsailai-data note note--topsailai--binary-version-output-contract.
package version

import (
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"strings"
)

// Version is the release the binary was built from.
//
// The default is deliberately not version-shaped, because a binary that was
// never packaged must not claim a release identity. An operator who sees this
// value knows the binary is a local build rather than a shipped one.
var Version = "0.0.0-unpackaged"

// Commit is the source revision the binary was built from.
//
// It is the full forty-character hash with no suffix. A dirty tree is reported
// through TreeState instead of a "-dirty" suffix, so this value stays a pure hash
// that `git cat-file -t` accepts and a consumer never performs string surgery to
// read it.
var Commit = "unknown"

// TreeState is "clean" or "dirty", decided at build time.
//
// It is a separate field rather than a suffix on Commit because a dirty tree means
// the binary contains code that is not in HEAD: reporting the bare hash would point
// an investigation at source that does not match the running bytes. The Go
// ecosystem already models it this way, so a consumer that reads kubectl or helm
// output reads this one the same way.
//
// The value is decided by the build, never by the running process. A binary cannot
// observe the tree state of the machine it happens to run on, and a runtime probe
// would answer a different question than the one this field exists for.
var TreeState = "unknown"

// BuildDate is the UTC instant the binary was built, in RFC 3339 form.
//
// The offset is kept because a build time is metadata compared across machines and
// time zones: dropping it would make two builds eight hours apart look identical.
var BuildDate = "unknown"

// Identity is the machine-readable form of the same facts. It is a struct rather
// than a map so the field order is stable and a script can rely on the shape.
//
// The key set is the contract. It must not change without a deliberate migration,
// because a script that reads one key would silently read nothing after a rename.
type Identity struct {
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

// Current returns the identity of one component. The component name is the
// executable name, so the same helper serves every binary without each one
// inventing its own layout.
func Current(component string) Identity {
	return Identity{
		Component: component,
		Version:   Version,
		Commit:    Commit,
		TreeState: TreeState,
		BuildDate: BuildDate,
		Toolchain: toolchain(),
		Compiler:  runtime.Compiler,
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
	}
}

// toolchain reports the compiler's own version string without the platform.
//
// The platform travels in the separate os and arch fields, so repeating it here
// would state one fact twice and let the two copies disagree. The name is
// "toolchain" rather than "go" because the product line also ships components
// built by other toolchains, and each fills this field with its own version
// string.
func toolchain() string {
	if value := runtime.Version(); value != "" {
		return value
	}
	// An empty runtime version is not a version, so it is reported as absent
	// rather than as a blank value a consumer would have to special-case.
	return "unknown"
}

// Write renders the identity for a human who is diagnosing a deployment.
//
// The first line carries the component name and the version, because the two most
// common machine uses are `head -1` and `awk 'NR==1{print $2}'`. A layout that put
// the version last would force every caller into `tail -1` or a `grep`, which
// breaks the moment a detail line changes.
//
// The labels are padded so every value starts in the same column. The longest
// label is "treeState:" at ten characters, so that label fixes the value column;
// adding a longer label later requires re-padding every line rather than only the
// new one.
//
// The commit and the build date are printed because they are the facts that
// actually distinguish two builds of the same release; a version number alone
// cannot tell a rebuilt binary from the one that was shipped.
func Write(out io.Writer, component string) error {
	identity := Current(component)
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

// WriteJSON renders the same facts as one structured line, so a script can read
// the version without parsing the human-readable layout.
//
// It is one line so grep, cut and `jq -r` all work, and the field order is fixed by
// the struct rather than by a map. It replaces the human-readable output instead of
// appending to it, because a caller that asked for a document must not have to
// strip a banner first.
func WriteJSON(out io.Writer, component string) error {
	encoded, err := json.Marshal(Current(component))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%s\n", encoded)
	return err
}

// Requested reports whether the raw arguments ask for the binary identity.
//
// The request is detected on the raw arguments rather than through the flag set
// because Go's flag package stops parsing at the first positional argument, so a
// command-level "-v" would never reach the flag set at all. A "--" terminator
// ends the scan: after it every token is data, so
// "exec <endpoint> <resource> <generation> -- ls -v" still passes -v to ls.
//
// valueOptions names the options that consume the following argument, so a value
// that happens to be "-v" is not misread as the flag. The next argument is
// consumed unconditionally, because that is what Go's flag package does: for a
// non-boolean option the following argument is its value even when it begins with
// a dash.
//
// Every caller must pass its own option set. A nil map is only correct for a
// program that accepts no value options at all, and no cluster binary is such a
// program: "--tls-certificate-file -v" names a file called "-v", and a scan that
// ignored the value would answer a version request the operator never made. The
// daemons derive the set from the same declaration their parser uses, so the two
// cannot disagree.
func Requested(args []string, valueOptions map[string]bool) bool {
	return scan(args, valueOptions, func(name string, hasValue bool, arg string) (bool, bool) {
		// The two spellings are matched as whole tokens rather than by option
		// name, because "-v=false" and "--v" are not the documented request. A
		// name match would answer both, and an operator who wrote an assignment
		// would receive a version banner instead of the error their command
		// should have produced.
		if arg == "-v" || arg == "--version" {
			return true, true
		}
		return false, false
	})
}

// JSONRequested reports whether the raw arguments ask for the structured form.
//
// It scans the raw arguments for the same reason Requested does: --json has the
// identical positional problem, so a "--json" written after a command word would
// never reach the flag set. It also honours the "--" terminator and an explicit
// "--json=false", because a caller that stated the opposite must not receive a
// document.
//
// The first --json decides the answer. Continuing past an explicit false would let
// a later bare --json override a statement the operator made deliberately.
func JSONRequested(args []string, valueOptions map[string]bool) bool {
	return scan(args, valueOptions, func(name string, hasValue bool, arg string) (bool, bool) {
		if name != "json" {
			return false, false
		}
		if !hasValue {
			return true, true
		}
		// An explicit "--json=false" states the opposite, so it must not be read
		// as a request for structured output.
		return true, strings.TrimPrefix(arg, "--json=") != "false"
	})
}

// scan walks the raw arguments once, skipping the value of a value-taking option.
//
// The walk lives here rather than in each caller because the two scans differ only
// in what they look for. A second copy of the value-skipping rule would agree today
// and diverge the first time an option spelling changed, and the divergence would be
// invisible because both copies would still compile.
//
// match reports whether the option is the one being looked for, and if so what the
// answer is. A matched option ends the scan, because an explicit statement such as
// "--json=false" must not be overridden by a later token.
func scan(args []string, valueOptions map[string]bool, match func(name string, hasValue bool, arg string) (bool, bool)) bool {
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			return false
		}
		name, hasValue := SplitOptionName(arg)
		if name == "" {
			// A bare word is data, never an option. The guard lives in
			// SplitOptionName so a positional value cannot be read as an option
			// here or at any other raw scan.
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

// SplitOptionName reports the option name without its leading dashes and whether
// the value was attached with "=".
//
// An argument that is not spelled as an option reports no name at all, so a bare
// positional word can never be read as an option. The guard lives here rather than
// at each caller because a caller that forgets it reads a positional value as an
// option, and the mistake is invisible: the scan still returns a plausible answer.
// The observed case was a version request that stated no --json option answering in
// JSON because the positional word "json" was read as that option.
//
// It is exported because the CLI already had this exact helper for its own raw
// argument scans, and a second copy would drift: the two would disagree the first
// time an option spelling changed, and the disagreement would be invisible because
// both copies would still compile. The CLI's own helper now delegates here, so one
// implementation serves every raw scan in the program.
func SplitOptionName(arg string) (string, bool) {
	// A lone "-" is a conventional stdin placeholder, not an option, and an
	// argument with no leading dash is data. Both report no name.
	if !strings.HasPrefix(arg, "-") || arg == "-" {
		return "", false
	}
	name := strings.TrimLeft(arg, "-")
	if idx := strings.Index(name, "="); idx >= 0 {
		return name[:idx], true
	}
	return name, false
}
