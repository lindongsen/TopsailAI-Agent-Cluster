package version

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// TestRequestedRecognisesBothSpellings proves the two spellings are one request.
//
// An operator who learned -v from another tool and one who writes --version must
// receive the same answer, because a spelling that silently does nothing reads as
// "this binary has no version" rather than "you typed the other one".
func TestRequestedRecognisesBothSpellings(t *testing.T) {
	for _, args := range [][]string{
		{"-v"},
		{"--version"},
		{"list", "-v"},
		{"--json", "-v"},
		{"-v", "--json"},
	} {
		if !Requested(args, nil) {
			t.Fatalf("Requested(%q) = false, want true", args)
		}
	}
}

// TestRequestedIgnoresDataAfterTerminator proves a literal -v stays data.
//
// After "--" every token belongs to the command, so "exec ... -- ls -v" must pass
// -v to ls. Answering it here would make a version flag steal an argument from a
// command that was explicitly told where its data begins.
func TestRequestedIgnoresDataAfterTerminator(t *testing.T) {
	if Requested([]string{"exec", "ep", "res", "gen", "--", "ls", "-v"}, nil) {
		t.Fatal("Requested answered a -v written after the -- terminator")
	}
}

// TestRequestedSkipsAValueThatLooksLikeTheFlag proves a value is not a request.
//
// A value-taking option owns the following argument, so "--endpoint -v" names an
// endpoint called "-v" rather than asking for the version. Without this the
// version flag would be unreachable for any command that takes a value, because
// the value would be consumed as the request instead.
func TestRequestedSkipsAValueThatLooksLikeTheFlag(t *testing.T) {
	valueOptions := map[string]bool{"endpoint": true}
	if Requested([]string{"--endpoint", "-v", "list"}, valueOptions) {
		t.Fatal("Requested read an option value as the version request")
	}
	if !Requested([]string{"--endpoint", "ep", "-v"}, valueOptions) {
		t.Fatal("Requested missed a -v written after an option and its value")
	}
}

// TestRequestedMatchesWholeTokensOnly proves an assignment is not the request.
//
// "-v=false" and "--v" are not the documented spellings. A scan that matched the
// option name would answer both, and an operator who wrote an assignment would
// receive a version banner instead of the error their command should have
// produced. The assertion names the two rejected forms rather than checking that
// some other form still works, because a name match would satisfy the latter.
func TestRequestedMatchesWholeTokensOnly(t *testing.T) {
	for _, args := range [][]string{
		{"-v=false"},
		{"--v"},
		{"--version=1"},
	} {
		if Requested(args, nil) {
			t.Fatalf("Requested(%q) answered a spelling that is not the documented request", args)
		}
	}
}

// TestJSONRequestedHonoursTheTerminatorAndAnExplicitFalse proves the structured
// form is selected by the same rules the version request uses.
//
// --json has the identical positional problem as -v, so it is scanned on the raw
// arguments too. The explicit false case is the one that matters: a caller that
// stated the opposite must not receive a document, and a scan that ignored the
// attached value would answer it anyway.
func TestJSONRequestedHonoursTheTerminatorAndAnExplicitFalse(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want bool
	}{
		{name: "bare option", args: []string{"-v", "--json"}, want: true},
		{name: "option before the request", args: []string{"--json", "-v"}, want: true},
		{name: "explicit false", args: []string{"-v", "--json=false"}, want: false},
		{name: "after the terminator", args: []string{"-v", "--", "--json"}, want: false},
		{name: "absent", args: []string{"-v"}, want: false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := JSONRequested(testCase.args, nil); got != testCase.want {
				t.Fatalf("JSONRequested(%q) = %v, want %v", testCase.args, got, testCase.want)
			}
		})
	}
}

// TestJSONRequestedIgnoresAPositionalWordThatSpellsTheOption proves a payload word
// cannot select the format.
//
// The scan sees every token including the positional ones, so a command whose last
// positional happens to be "json" must not change the answer. The observed defect
// was exactly this: a version request that stated no --json answered in JSON
// because the positional word was read as the option.
func TestJSONRequestedIgnoresAPositionalWordThatSpellsTheOption(t *testing.T) {
	if JSONRequested([]string{"-v", "project", "add", "ep", "/tmp/x", "json"}, nil) {
		t.Fatal("JSONRequested read a positional word as the --json option")
	}
}

// TestWriteRendersTheContractLayout proves the human-readable form matches the
// product-wide contract, not merely that it is non-empty.
//
// The layout is asserted line by line because the contract fixes three things a
// substring check cannot see: the first line carries the component and the
// version, every value starts in one column, and the platform is merged into the
// toolchain line instead of occupying a line of its own. A renderer that printed
// the same facts in a different shape would satisfy a "contains" assertion while
// breaking every operator who reads a pasted block.
func TestWriteRendersTheContractLayout(t *testing.T) {
	previous := snapshot()
	defer restore(previous)
	Version = "0.1.0"
	Commit = "c8d14e294fc6ebf640338dfc42798c3956fb031b"
	TreeState = "clean"
	BuildDate = "2026-12-11T04:46:00Z"

	var out bytes.Buffer
	if err := Write(&out, "agent-cluster-cli"); err != nil {
		t.Fatalf("Write returned %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 6 {
		t.Fatalf("the human form has %d lines, want 6:\n%s", len(lines), out.String())
	}
	if lines[0] != "agent-cluster-cli 0.1.0" {
		t.Fatalf("the first line is %q, want the component and the version", lines[0])
	}
	// Every detail line must start its value in the same column, so a diff
	// between two builds lines up. The column is fixed by the longest label:
	// two leading spaces, the label padded to ten characters, and one separator
	// space, so the value begins at index 13.
	const valueColumn = 2 + 10 + 1
	for _, line := range lines[1:] {
		if len(line) <= valueColumn {
			t.Fatalf("the detail line %q is shorter than the value column", line)
		}
		if line[valueColumn-1] != ' ' {
			t.Fatalf("the detail line %q does not pad its label to the value column", line)
		}
		if line[valueColumn] == ' ' {
			t.Fatalf("the detail line %q starts its value before the value column", line)
		}
	}
	for _, want := range []string{
		"commit:    c8d14e294fc6ebf640338dfc42798c3956fb031b",
		"treeState: clean",
		"buildDate: 2026-12-11T04:46:00Z",
		"compiler:  " + Current("agent-cluster-cli").Compiler,
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("the human form does not contain %q:\n%s", want, out.String())
		}
	}
	// The platform belongs on the toolchain line, because the JSON form carries
	// os and arch as separate keys and repeating them here would state one fact
	// twice.
	toolchainLine := lines[4]
	if !strings.HasPrefix(toolchainLine, "  toolchain: ") {
		t.Fatalf("the toolchain line is %q, want the padded label", toolchainLine)
	}
	if !strings.Contains(toolchainLine, Current("agent-cluster-cli").OS+"/"+Current("agent-cluster-cli").Arch) {
		t.Fatalf("the toolchain line %q does not carry the platform", toolchainLine)
	}
}

// TestWriteJSONCarriesEveryContractKey proves the structured form is the stable
// contract a script reads.
//
// The key set is asserted by name rather than by decoding into the struct, because
// decoding into the struct would pass even if a key were renamed: the struct and
// the renderer would agree with each other while disagreeing with every consumer.
func TestWriteJSONCarriesEveryContractKey(t *testing.T) {
	previous := snapshot()
	defer restore(previous)
	Version = "0.1.0"
	Commit = "c8d14e294fc6ebf640338dfc42798c3956fb031b"
	TreeState = "clean"
	BuildDate = "2026-12-11T04:46:00Z"

	var out bytes.Buffer
	if err := WriteJSON(&out, "agent-cluster-endpoint"); err != nil {
		t.Fatalf("WriteJSON returned %v", err)
	}
	trimmed := strings.TrimSuffix(out.String(), "\n")
	if strings.Contains(trimmed, "\n") {
		t.Fatalf("the structured form must be one line:\n%s", out.String())
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(trimmed), &document); err != nil {
		t.Fatalf("the structured form is not one JSON document: %v\n%s", err, out.String())
	}
	for _, key := range []string{"component", "version", "commit", "treeState", "buildDate", "toolchain", "compiler", "os", "arch"} {
		if _, present := document[key]; !present {
			t.Fatalf("the structured form omits the contract key %q: %s", key, trimmed)
		}
	}
	if len(document) != 9 {
		t.Fatalf("the structured form carries %d keys, want exactly the 9 the contract names: %s", len(document), trimmed)
	}
	if document["component"] != "agent-cluster-endpoint" || document["version"] != "0.1.0" {
		t.Fatalf("the structured form does not carry the injected identity: %s", trimmed)
	}
	// toolchain never repeats the platform in JSON, because os and arch are
	// separate keys and a repeated platform could disagree with them.
	if toolchainValue, _ := document["toolchain"].(string); strings.Contains(toolchainValue, "/") {
		t.Fatalf("toolchain %q repeats the platform, which belongs in os and arch", toolchainValue)
	}
}

// TestUninjectedBuildDoesNotClaimARelease proves the defaults are honest.
//
// A binary that was never packaged must not report a version-shaped value,
// because an operator who reads "0.1.0" from a local build would believe they are
// running the shipped release. The absent markers are asserted too: "unknown" is
// distinct from a real hash and from an empty string, so a consumer can tell "not
// injected" from "injected but blank".
func TestUninjectedBuildDoesNotClaimARelease(t *testing.T) {
	previous := snapshot()
	defer restore(previous)
	Version = "0.0.0-unpackaged"
	Commit = "unknown"
	TreeState = "unknown"
	BuildDate = "unknown"

	var out bytes.Buffer
	if err := Write(&out, "agent-cluster-server"); err != nil {
		t.Fatalf("Write returned %v", err)
	}
	for _, want := range []string{"0.0.0-unpackaged", "treeState: unknown", "buildDate: unknown"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("an uninjected build does not report %q:\n%s", want, out.String())
		}
	}
}

// snapshot captures the injected values so a test can restore them.
func snapshot() [4]string {
	return [4]string{Version, Commit, TreeState, BuildDate}
}

// restore puts the injected values back, so one test cannot change what another
// observes.
func restore(values [4]string) {
	Version, Commit, TreeState, BuildDate = values[0], values[1], values[2], values[3]
}

// TestSplitOptionNameRejectsABareWord proves a positional value is never an option.
//
// The scan is used to read raw arguments before flag parsing, so it sees every
// token including the positional ones. A bare word that happens to spell an option
// name must report no name at all, because the alternative is that a positional
// value silently changes how the program answers.
func TestSplitOptionNameRejectsABareWord(t *testing.T) {
	for _, arg := range []string{"json", "session", "endpoint", "generation", "task", "profile", "folder", "lines", "limit", "-"} {
		name, hasValue := SplitOptionName(arg)
		if name != "" || hasValue {
			t.Fatalf("SplitOptionName(%q) = (%q, %v), want no option: a bare word is data", arg, name, hasValue)
		}
	}
}

// TestSplitOptionNameReadsEveryOptionSpelling proves the guard did not narrow the
// spellings the scan must still recognise.
//
// The bare-word guard is a rejection, so it is only correct if every real option
// spelling still reports its name. A guard that rejected too much would make the
// version and help scans stop seeing options at all, and both would then answer
// requests the operator never made.
func TestSplitOptionNameReadsEveryOptionSpelling(t *testing.T) {
	cases := []struct {
		arg      string
		wantName string
		wantHas  bool
	}{
		{"--json", "json", false},
		{"-v", "v", false},
		{"--max-chars=40", "max-chars", true},
		{"-c=40", "c", true},
		{"--endpoint", "endpoint", false},
	}
	for _, testCase := range cases {
		name, hasValue := SplitOptionName(testCase.arg)
		if name != testCase.wantName || hasValue != testCase.wantHas {
			t.Fatalf("SplitOptionName(%q) = (%q, %v), want (%q, %v)", testCase.arg, name, hasValue, testCase.wantName, testCase.wantHas)
		}
	}
}
