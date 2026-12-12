package main

import (
	"encoding/json"
	"strings"
	"testing"

	"topsailai_agent_cluster/internal/version"
)

// TestVersionFlagAnswersBeforeAnyCommand proves the flag is reachable through the
// real entry point, not only through the helper.
//
// The helper test proves the scan works; this one proves the wiring does. A
// version request that is answered only after flag parsing would fail here,
// because the invocation carries no command and the parser would reject it as
// "a command is required" before the flag was ever consulted.
func TestVersionFlagAnswersBeforeAnyCommand(t *testing.T) {
	for _, args := range [][]string{{"-v"}, {"--version"}} {
		var output, diagnostics strings.Builder
		if err := runWithIO(args, strings.NewReader(""), &output, &diagnostics, false, nil); err != nil {
			t.Fatalf("runWithIO(%q) returned %v; stderr=%q", args, err, diagnostics.String())
		}
		rendered := output.String()
		if !strings.Contains(rendered, "agent-cluster-cli") {
			t.Fatalf("runWithIO(%q) did not name the component:\n%s", args, rendered)
		}
		if !strings.Contains(rendered, version.Version) {
			t.Fatalf("runWithIO(%q) did not report the injected version %q:\n%s", args, version.Version, rendered)
		}
		if diagnostics.String() != "" {
			t.Fatalf("runWithIO(%q) wrote a diagnostic for a successful request: %q", args, diagnostics.String())
		}
	}
}

// TestVersionFlagIsReachableAfterACommand proves the flag survives the parser
// boundary that stops at the first positional argument.
//
// This is the case that a flag-set registration alone cannot serve: Go's flag
// package stops parsing at "list", so a -v written after it would never reach the
// flag set and the invocation would instead try to run the command.
func TestVersionFlagIsReachableAfterACommand(t *testing.T) {
	var output, diagnostics strings.Builder
	if err := runWithIO([]string{"list", "-v"}, strings.NewReader(""), &output, &diagnostics, false, nil); err != nil {
		t.Fatalf("runWithIO returned %v; stderr=%q", err, diagnostics.String())
	}
	if !strings.Contains(output.String(), "agent-cluster-cli") {
		t.Fatalf("a -v written after the command was not answered:\n%s", output.String())
	}
}

// TestVersionFlagHonoursJSON proves the structured form is selected by the same
// flag every other command uses.
//
// The assertion parses the document rather than searching for a substring, because
// a substring check would pass on the human-readable layout too and would not prove
// that a script can read the result.
func TestVersionFlagHonoursJSON(t *testing.T) {
	var output, diagnostics strings.Builder
	if err := runWithIO([]string{"--json", "-v"}, strings.NewReader(""), &output, &diagnostics, false, nil); err != nil {
		t.Fatalf("runWithIO returned %v; stderr=%q", err, diagnostics.String())
	}
	var decoded version.Identity
	if err := json.Unmarshal([]byte(output.String()), &decoded); err != nil {
		t.Fatalf("--json -v did not produce one JSON document: %v\n%s", err, output.String())
	}
	if decoded.Component != "agent-cluster-cli" {
		t.Fatalf("decoded component = %q, want agent-cluster-cli", decoded.Component)
	}
}

// TestVersionFlagDoesNotStealAnOptionValue proves a value that looks like the flag
// stays a value.
//
// "--endpoint -v" names an endpoint called "-v". Answering the version request
// there would make the flag unreachable for any command that takes a value, and the
// operator would see a version banner instead of the endpoint they asked about.
func TestVersionFlagDoesNotStealAnOptionValue(t *testing.T) {
	if version.Requested([]string{"--endpoint", "-v", "list"}, versionValueOptions) {
		t.Fatal("the version request consumed an option value")
	}
}

// TestVersionFlagLeavesTerminatorDataAlone proves a literal -v after "--" is data.
//
// The exec command passes everything after "--" to the child process, so answering
// -v here would silently replace the operator's argument with a version banner.
func TestVersionFlagLeavesTerminatorDataAlone(t *testing.T) {
	if version.Requested([]string{"exec", "ep", "res", "gen", "--", "ls", "-v"}, versionValueOptions) {
		t.Fatal("the version request consumed an argument written after the -- terminator")
	}
}

// TestMetaOptionInPayloadIsDataNotARequest proves a dash-led payload word cannot
// answer a meta request.
//
// The help and version scans run before flag parsing, so they see the payload
// tokens too. Scanning the whole argv made "btw ep res -v gen" print a version
// banner and exit 0 while the message was never sent, and made a task containing
// "-h" print help instead of launching. Both outcomes are indistinguishable from
// success to a caller that checks the exit status, which is the documented way to
// check a read command, so the defect was silent in the direction that matters.
//
// The assertion drives the real entry point and names the refusal, because a test
// of metaScanArgs alone would pass while a caller still read the raw arguments.
func TestMetaOptionInPayloadIsDataNotARequest(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{name: "btw payload is -v", args: []string{"btw", "ep", "res", "-v", "gen"}},
		{name: "send payload is --version", args: []string{"send", "ep", "res", "--version", "gen"}},
		{name: "interrupt message is -v", args: []string{"interrupt", "soft", "ep", "res", "-v"}},
		{name: "start task word is -h", args: []string{"start", "ep", "res", "--task", "任务", "-h", "把CI修好"}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			var output, diagnostics strings.Builder
			err := runWithIO(testCase.args, strings.NewReader(""), &output, &diagnostics, false, nil)
			if err == nil {
				t.Fatalf("runWithIO(%q) answered a meta request instead of refusing the payload word; stdout=%q", testCase.args, output.String())
			}
			if strings.Contains(output.String(), version.Version) {
				t.Fatalf("runWithIO(%q) printed the version banner for a payload word:\n%s", testCase.args, output.String())
			}
			if !strings.Contains(err.Error(), "must be written before the command") {
				t.Fatalf("runWithIO(%q) error=%v, want the misplaced-option refusal", testCase.args, err)
			}
		})
	}
}

// TestMetaOptionStillAnswersInTheOptionRegion keeps the fix from removing the
// capability it protects.
//
// A guard that rejected every meta-option would make -v and --help unreachable,
// which is a capability loss rather than a safety gain. The two supported
// spellings are asserted here so the narrowing is visible: a meta-option before
// the command, and one after the command word but before its positionals.
func TestMetaOptionStillAnswersInTheOptionRegion(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "bare version", args: []string{"-v"}, want: version.Version},
		{name: "version after the command word", args: []string{"list", "-v"}, want: version.Version},
		{name: "version before the command word", args: []string{"-v", "list"}, want: version.Version},
		{name: "help names its target", args: []string{"help", "btw"}, want: "Syntax:"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			var output, diagnostics strings.Builder
			if err := runWithIO(testCase.args, strings.NewReader(""), &output, &diagnostics, false, nil); err != nil {
				t.Fatalf("runWithIO(%q) returned %v; stderr=%q", testCase.args, err, diagnostics.String())
			}
			if !strings.Contains(output.String(), testCase.want) {
				t.Fatalf("runWithIO(%q) did not answer the meta request; want %q in:\n%s", testCase.args, testCase.want, output.String())
			}
		})
	}
}

// TestStartRefusesTaskAndPositionalTogether proves a positional task cannot be
// silently discarded.
//
// "start ep res MARKER1 MARKER2 --task MARKER3" submitted only MARKER3 and
// reported success, so the operator's first two words were never sent and nothing
// in the output said so. The two spellings state one value, so accepting both
// leaves the command choosing between them; refusing the pair keeps the mistake
// visible instead of resolving it by precedence.
//
// The assertion names the discarded positional, because a refusal that only says
// "invalid" leaves the operator unable to tell which word was dropped.
func TestStartRefusesTaskAndPositionalTogether(t *testing.T) {
	var output, diagnostics strings.Builder
	err := runWithIO(
		[]string{"--yes", "start", "ep", "res", "MARKER1", "MARKER2", "--task", "MARKER3"},
		strings.NewReader(""), &output, &diagnostics, false, nil,
	)
	if err == nil {
		t.Fatalf("start accepted --task together with a positional task; stdout=%q", output.String())
	}
	if !strings.Contains(err.Error(), "not both") {
		t.Fatalf("error=%v, want the --task/positional conflict refusal", err)
	}
	if !strings.Contains(err.Error(), "MARKER1") {
		t.Fatalf("error=%v, want the discarded positional named", err)
	}
}

// TestStartAcceptsEitherTaskSpellingAlone keeps the guard from removing a form.
//
// A guard that refused every task would make both documented spellings
// unreachable, which is a capability loss rather than a safety gain. Each form is
// driven alone and must get past the conflict check, which is proven by the
// absence of that specific refusal rather than by a successful submission: the
// endpoint does not exist here, so a later failure is expected and irrelevant.
func TestStartAcceptsEitherTaskSpellingAlone(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{name: "positional task only", args: []string{"--yes", "start", "ep", "res", "MARKER1"}},
		{name: "flag task only", args: []string{"--yes", "start", "ep", "res", "--task", "MARKER3"}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			var output, diagnostics strings.Builder
			err := runWithIO(testCase.args, strings.NewReader(""), &output, &diagnostics, false, nil)
			if err != nil && strings.Contains(err.Error(), "not both") {
				t.Fatalf("runWithIO(%q) refused a single task spelling: %v", testCase.args, err)
			}
		})
	}
}
