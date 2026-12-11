package main

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

// The version output contract is recorded in the topsailai-data note
// note--topsailai--binary-version-output-contract. Every binary in the product line
// answers -v and --version with the same nine fields, so one inspection script
// parses every component.
//
// This Provider repeats the implementation instead of importing a Cluster package,
// because it is an independent Go module. The duplication is only acceptable while
// the shape stays identical, so this test asserts the shape here, in the module that
// owns the copy. Without it a drift would be discovered by a consumer that parses
// the document, which is the worst place to learn about it.

// contractKeys is the closed key set of the structured form.
//
// It is written out rather than derived from the struct, because a test that reads
// the struct's own tags would pass for any struct. The list is the contract.
var contractKeys = []string{
	"arch",
	"buildDate",
	"commit",
	"compiler",
	"component",
	"os",
	"toolchain",
	"treeState",
	"version",
}

// TestProviderVersionJSONCarriesTheContractKeys proves the structured form carries
// exactly the contract's key set.
//
// The count is asserted as well as the membership, because a superset would satisfy
// a membership check while adding a field no consumer expects. A consumer that
// rejects unknown keys would then fail against a binary that looks correct.
func TestProviderVersionJSONCarriesTheContractKeys(t *testing.T) {
	var buffer bytes.Buffer
	if err := writeProviderVersionJSON(&buffer); err != nil {
		t.Fatalf("writeProviderVersionJSON returned an error: %v", err)
	}

	output := buffer.String()
	if strings.Count(output, "\n") != 1 || !strings.HasSuffix(output, "\n") {
		t.Fatalf("the structured form must be exactly one terminated line; output: %q", output)
	}

	var document map[string]any
	if err := json.Unmarshal([]byte(output), &document); err != nil {
		t.Fatalf("the structured form is not valid JSON: %v; output: %q", err, output)
	}

	got := make([]string, 0, len(document))
	for key := range document {
		got = append(got, key)
	}
	sort.Strings(got)

	if len(got) != len(contractKeys) {
		t.Fatalf("the structured form carries %d keys, the contract fixes %d; got: %v",
			len(got), len(contractKeys), got)
	}
	for index, want := range contractKeys {
		if got[index] != want {
			t.Fatalf("structured key %d is %q, the contract fixes %q; got: %v",
				index, got[index], want, got)
		}
	}
}

// TestProviderVersionJSONValuesAreNeverEmpty proves every field carries a value.
//
// An empty string is not an absent value: the contract names the marker for each
// field that can be unknown, so a consumer can distinguish "not recorded" from
// "recorded as empty". A blank field would force every consumer to special-case it.
func TestProviderVersionJSONValuesAreNeverEmpty(t *testing.T) {
	var buffer bytes.Buffer
	if err := writeProviderVersionJSON(&buffer); err != nil {
		t.Fatalf("writeProviderVersionJSON returned an error: %v", err)
	}

	var document map[string]string
	if err := json.Unmarshal(buffer.Bytes(), &document); err != nil {
		t.Fatalf("the structured form is not a string-valued document: %v", err)
	}
	for _, key := range contractKeys {
		if document[key] == "" {
			t.Errorf("field %q is empty; the contract requires a value or its documented marker", key)
		}
	}
}

// TestProviderVersionHumanFormIsSixAlignedLines proves the human form matches the
// contract layout.
//
// The layout is asserted line by line rather than by substring, because a substring
// check on a label passes while the value sits in the wrong column. The value column
// is 13: two leading spaces, a label padded to 10, and one separator space.
func TestProviderVersionHumanFormIsSixAlignedLines(t *testing.T) {
	var buffer bytes.Buffer
	if err := writeProviderVersion(&buffer); err != nil {
		t.Fatalf("writeProviderVersion returned an error: %v", err)
	}

	lines := strings.Split(strings.TrimSuffix(buffer.String(), "\n"), "\n")
	if len(lines) != 6 {
		t.Fatalf("the human form must be 6 lines, got %d: %q", len(lines), lines)
	}

	// The first line is the component and the version, because the two most common
	// machine uses are `head -1` and `awk 'NR==1{print $2}'`.
	first := strings.Fields(lines[0])
	if len(first) != 2 {
		t.Fatalf("the first line must be exactly two fields, got %q", lines[0])
	}
	if first[0] != providerComponent {
		t.Errorf("the first line names %q, the contract requires the executable name %q",
			first[0], providerComponent)
	}
	if first[1] != providerVersion {
		t.Errorf("the first line reports version %q, the binary carries %q", first[1], providerVersion)
	}

	// The remaining five lines are label and value, with the value starting in the
	// same column on every one of them.
	for index, want := range []string{"commit:", "treeState:", "buildDate:", "toolchain:", "compiler:"} {
		line := lines[index+1]
		if !strings.HasPrefix(line, "  "+want) {
			t.Errorf("line %d does not start with the label %q: %q", index+2, want, line)
			continue
		}
		if len(line) <= 13 {
			t.Errorf("line %d carries no value after the label: %q", index+2, line)
			continue
		}
		if line[12] != ' ' {
			t.Errorf("line %d has no separator at column 13: %q", index+2, line)
		}
		if line[13] == ' ' {
			t.Errorf("line %d starts its value with a space, so the column is not fixed: %q",
				index+2, line)
		}
	}
}

// TestProviderVersionToolchainOmitsThePlatform proves the human toolchain line
// carries the platform while the structured toolchain field does not.
//
// The platform appears once, in the human line, because the structured form carries
// os and arch as their own keys. Repeating it inside toolchain would state one fact
// twice, and the two copies could disagree.
func TestProviderVersionToolchainOmitsThePlatform(t *testing.T) {
	var buffer bytes.Buffer
	if err := writeProviderVersionJSON(&buffer); err != nil {
		t.Fatalf("writeProviderVersionJSON returned an error: %v", err)
	}

	var document map[string]string
	if err := json.Unmarshal(buffer.Bytes(), &document); err != nil {
		t.Fatalf("the structured form is not a string-valued document: %v", err)
	}
	if strings.Contains(document["toolchain"], "/") {
		t.Errorf("toolchain %q contains a platform; the contract keeps os and arch in their own fields",
			document["toolchain"])
	}

	var human bytes.Buffer
	if err := writeProviderVersion(&human); err != nil {
		t.Fatalf("writeProviderVersion returned an error: %v", err)
	}
	want := document["toolchain"] + " " + document["os"] + "/" + document["arch"]
	if !strings.Contains(human.String(), want) {
		t.Errorf("the human toolchain line does not carry %q; output: %q", want, human.String())
	}
}

// TestProviderVersionRequestedMatchesWholeTokens proves the request is recognised
// only as the documented spelling.
//
// The match is on whole tokens rather than on option names, because "-v=false" and
// "--v" are not the documented request. A name-based match would answer a version
// request the operator never made, and the answer would replace the real command.
//
// This Provider accepts no argv options at all: it reads one request from stdin and
// writes one response. There is therefore no value-taking option whose value could be
// mistaken for the flag, and no case for one is asserted here. The Mock does accept
// options, and its own test covers that case.
func TestProviderVersionRequestedMatchesWholeTokens(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want bool
	}{
		{"short form", []string{"-v"}, true},
		{"long form", []string{"--version"}, true},
		{"after a positional", []string{"serve", "--version"}, true},
		{"with other options", []string{"--json", "-v"}, true},
		{"no request", []string{"serve"}, false},
		{"empty argv", nil, false},
		{"assigned short form", []string{"-v=false"}, false},
		{"abbreviated long form", []string{"--v"}, false},
		{"after the terminator", []string{"--", "-v"}, false},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := providerVersionRequested(testCase.args); got != testCase.want {
				t.Fatalf("providerVersionRequested(%q) = %t, want %t", testCase.args, got, testCase.want)
			}
		})
	}
}

// TestProviderVersionJSONRequestedHonoursTheTerminatorAndExplicitFalse proves the
// structured form is selected only when the caller asked for it.
//
// An explicit "--json=false" must win over a later bare "--json", because the caller
// stated the opposite and the first statement is the decision. The scan therefore
// returns on the first match instead of continuing.
func TestProviderVersionJSONRequestedHonoursTheTerminatorAndExplicitFalse(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want bool
	}{
		{"bare flag", []string{"--json"}, true},
		{"after the version flag", []string{"--version", "--json"}, true},
		{"explicit true", []string{"--json=true"}, true},
		{"explicit false", []string{"--json=false"}, false},
		{"explicit false before a bare flag", []string{"--json=false", "--json"}, false},
		{"after the terminator", []string{"--", "--json"}, false},
		{"bare word", []string{"json"}, false},
		{"no request", []string{"--version"}, false},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := providerVersionJSONRequested(testCase.args); got != testCase.want {
				t.Fatalf("providerVersionJSONRequested(%q) = %t, want %t",
					testCase.args, got, testCase.want)
			}
		})
	}
}
