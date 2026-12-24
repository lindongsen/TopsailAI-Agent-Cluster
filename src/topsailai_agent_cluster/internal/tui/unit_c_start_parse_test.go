package tui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

// TestUnitCStartDraftParserMissingFieldsInOrder verifies the exact parser or renderer contract.
func TestUnitCStartDraftParserMissingFieldsInOrder(t *testing.T) {
	tests := []struct {
		name string
		line string
		want [4]bool
	}{
		{"empty", "", [4]bool{true, true, true, true}},
		{"endpoint", "endpoint-1", [4]bool{false, true, true, true}},
		{"resource", "endpoint-1 resource-1", [4]bool{false, false, true, true}},
		{"profile", "endpoint-1 resource-1 --profile p", [4]bool{false, false, false, true}},
		{"complete", "endpoint-1 resource-1 --profile p --profile-revision r", [4]bool{false, false, false, false}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			draft, err := parseInteractiveStartDraft(test.line)
			if err != nil {
				t.Fatalf("parseInteractiveStartDraft: %v", err)
			}
			if draft.missing != test.want {
				t.Fatalf("missing=%v, want %v", draft.missing, test.want)
			}
		})
	}
}

// TestUnitCStartDraftParserPreservesStrictFailures verifies the exact parser or renderer contract.
func TestUnitCStartDraftParserPreservesStrictFailures(t *testing.T) {
	for _, line := range []string{
		"endpoint resource --bogus",
		"endpoint resource --payload nope",
		"endpoint resource --folder",
		"endpoint resource extra",
		"endpoint resource --json",
	} {
		if _, err := parseInteractiveStartDraft(line); err == nil {
			t.Errorf("%q unexpectedly accepted", line)
		}
	}
}

// TestUnitCStartAnswerTreatsQuotedControlsAsValues verifies the exact parser or renderer contract.
func TestUnitCStartAnswerTreatsQuotedControlsAsValues(t *testing.T) {
	for _, line := range []string{"'q'", `"r"`, "'start'"} {
		value, err := parseStartAnswer(line)
		if err != nil || value != strings.Trim(line, "\"'") {
			t.Fatalf("parseStartAnswer(%q) = %q, %v", line, value, err)
		}
	}
}

// TestUnitCStartDraftMissingFieldMasks verifies the exact parser or renderer contract.
func TestUnitCStartDraftMissingFieldMasks(t *testing.T) {
	for mask := 0; mask < 16; mask++ {
		draft := startDraft{}
		for field := 0; field < len(draft.missing); field++ {
			draft.missing[field] = mask&(1<<field) != 0
		}
		field, ok := firstMissingField(draft)
		if mask == 0 {
			if ok {
				t.Fatalf("complete mask returned field %v", field)
			}
			continue
		}
		want := startDraftField(0)
		for !draft.missing[want] {
			want++
		}
		if !ok || field != want {
			t.Fatalf("mask %04b first field=%v,%t want=%v,true", mask, field, ok, want)
		}
	}
}

// TestUnitCStartDraftParserGrammarMatrix verifies the exact parser or renderer contract.
func TestUnitCStartDraftParserGrammarMatrix(t *testing.T) {
	cases := []struct {
		name        string
		line        string
		wantMissing [4]bool
		wantErr     bool
	}{
		{"start", "", [4]bool{true, true, true, true}, false},
		{"endpoint", "e", [4]bool{false, true, true, true}, false},
		{"endpoint-resource", "e r", [4]bool{false, false, true, true}, false},
		{"profile-only", "--profile p", [4]bool{true, true, false, true}, false},
		{"revision-only", "--profile-revision v", [4]bool{true, true, true, false}, false},
		{"unknown-option", "e r --unknown x", [4]bool{}, true},
		{"bad-quote", `e "unterminated`, [4]bool{}, true},
		{"json-option", "e r --json", [4]bool{}, true},
		{"rejected-payload", "e r --payload nope", [4]bool{}, true},
		{"missing-folder", "e r --folder", [4]bool{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			draft, err := parseInteractiveStartDraft(tc.line)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("accepted invalid grammar: %q", tc.line)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseInteractiveStartDraft(%q): %v", tc.line, err)
			}
			if draft.missing != tc.wantMissing {
				t.Fatalf("missing=%v, want %v", draft.missing, tc.wantMissing)
			}
		})
	}
}

// TestUnitCStartAnswerTokenizerBoundaries verifies the exact parser or renderer contract.
func TestUnitCStartAnswerTokenizerBoundaries(t *testing.T) {
	cases := []struct {
		line string
		want string
	}{
		{"1", "1"},
		{"001", "001"},
		{`"q"`, "q"},
		{`'start'`, "start"},
		{`"unicode-测试"`, "unicode-测试"},
		{`"path\\segment"`, `path\\segment`},
	}
	for _, tc := range cases {
		got, err := parseStartAnswer(tc.line)
		if err != nil || got != tc.want {
			t.Errorf("parseStartAnswer(%q)=%q,%v want %q", tc.line, got, err, tc.want)
		}
	}
}

// TestUnitCStartPromptRendererExactScopeBytes verifies the exact parser or renderer contract.
func TestUnitCStartPromptRendererExactScopeBytes(t *testing.T) {
	longEndpoint := "endpoint/with\\controls\n" + strings.Repeat("宽", 30)
	cases := []struct {
		name  string
		scope ScopeState
		bad   bool
		want  string
	}{
		{"workspace", ScopeState{Kind: ScopeWorkspace}, false, "workspace> "},
		{"endpoint-fallback", ScopeState{Kind: ScopeEndpoint, EndpointID: "ep-1"}, false, "endpoint[ep-1]> "},
		{"endpoint-host", ScopeState{Kind: ScopeEndpoint, Hostname: "host", EndpointID: "ep-1"}, false, "endpoint[host/ep-1]> "},
		{"session-default-provider", ScopeState{Kind: ScopeSession, EndpointID: "ep-1"}, false, "session[ep-1/-]> "},
		{"session-invalidated", ScopeState{Kind: ScopeSession, Hostname: "host", ProviderSessionID: "provider", EndpointID: "ep-1"}, true, "session[host/provider!]> "},
		{"sanitized-and-unclipped", ScopeState{Kind: ScopeEndpoint, Hostname: longEndpoint, EndpointID: "ep-1"}, false, "endpoint[endpoint∕with\\\\controls�宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽宽/ep-1]> "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			if err := RenderPrompt(&output, tc.scope, tc.bad, ColorPolicy{}); err != nil {
				t.Fatal(err)
			}
			if got := output.String(); got != tc.want {
				t.Fatalf("prompt bytes=%q, want %q", got, tc.want)
			}
		})
	}
}

// TestUnitCStartStandaloneHelpMatchesCurrentPreCContract pins outputs verified against pre-C 15ee593f.
// TestUnitCStartStandaloneHelpMatchesCurrentPreCContract verifies the exact parser or renderer contract.
func TestUnitCStartStandaloneHelpMatchesCurrentPreCContract(t *testing.T) {
	for _, tc := range []struct {
		target, digest string
		size           int
	}{
		{"", "2fffe06952587e7c0d5f068f24a6369adcafef4b3600eb3600ecb76ecda84f58", 9322},
		{"list", "731ad79e27d26b1a0b11f52695124f92dbe46b22aa288542e8b81da7f072c47a", 6250},
		{"start", "f603121b8db5c52797e9455e2b0ea79fa5d23ac0ae7eb4b1b3f8fdbd3faed69e", 2126},
		{"btw", "dc23dccbdc22f96c8152eaf6bc96f905ecbfb201a7943cde38629b4c24ac89ed", 1181},
		{"control", "687f9ba133d29a477be40b43b8a73628df8ed59cd6f85869e2d9091f24f516b7", 1119},
	} {
		var output bytes.Buffer
		if err := PrintCommandHelp(&output, tc.target); err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(output.Bytes())); got != tc.digest || output.Len() != tc.size {
			t.Fatalf("standalone %q digest=%s size=%d want=%s/%d", tc.target, got, output.Len(), tc.digest, tc.size)
		}
	}
}

// TestStandaloneHelpStatesTheFolderRequirementAndTheSendConfirmation proves the
// two corrected sentences are present as text, not only as a digest.
//
// A digest pin cannot say what changed: it fails with two opaque hex strings, so
// a reverted sentence and an unrelated edit look identical. These assertions name
// the fact each sentence carries, so a regression reports the wrong claim instead
// of a hash mismatch.
func TestStandaloneHelpStatesTheFolderRequirementAndTheSendConfirmation(t *testing.T) {
	var start bytes.Buffer
	if err := PrintNonInteractiveCommandHelp(&start, "start"); err != nil {
		t.Fatal(err)
	}
	// --folder is required by the provider, and the refusal arrives on a zero
	// exit status, so the help must not call it optional.
	if !strings.Contains(start.String(), "it is required, because the provider refuses an empty folder") {
		t.Fatalf("start help must state the folder requirement: %q", start.String())
	}
	if strings.Contains(start.String(), "--folder: optional working folder") {
		t.Fatalf("start help must not call --folder optional: %q", start.String())
	}

	var send bytes.Buffer
	if err := PrintNonInteractiveCommandHelp(&send, "send"); err != nil {
		t.Fatal(err)
	}
	// The standalone surface confirms every mutating command, so the interactive
	// sentence "without a confirmation question" is false here.
	if !strings.Contains(send.String(), "still needs --yes") {
		t.Fatalf("send help must state the --yes requirement: %q", send.String())
	}
	if strings.Contains(send.String(), "without a confirmation question") {
		t.Fatalf("send help must not claim no confirmation is needed: %q", send.String())
	}
}

// TestStandaloneHelpStatesTheYesRequirementForEveryMutatingCommand proves every
// standalone command that the confirmation gate guards documents --yes.
//
// The gate lives in CommandRunner.PrepareAction, so a command reaches it only
// when its standalone path builds an ActionRequest with Confirmed set from the
// --yes flag. A help body that omits the flag therefore advertises a command the
// operator cannot run: the refusal arrives as "confirmation required ... rerun
// with --yes" for a flag the help never mentioned.
//
// Each entry names the exact sentence that carries the requirement, because a
// bare "--yes" substring is satisfied by prose such as "still needs --yes" in a
// neighbouring parameter. That weaker assertion was measured to pass with the
// dedicated --yes line removed, so it certified nothing. The expected text is
// the claim itself, so a regression reports which command lost which sentence.
func TestStandaloneHelpStatesTheYesRequirementForEveryMutatingCommand(t *testing.T) {
	for _, tc := range []struct {
		target string
		claim  string
	}{
		{"start", "--yes: confirm the start"},
		{"resume", "--yes: confirm the resume"},
		{"stop", "--yes: confirm the stop"},
		{"clean", "--yes: required confirmation for this destructive operation"},
		{"drive", "generation is resolved automatically"},
		{"send", "--yes: confirm the send"},
		{"btw", "--yes: confirm the injection"},
		{"interrupt", "--yes: confirm the interrupt"},
		{"ctl", "--yes: confirm the control action"},
		{"exec", "--yes: confirm the command"},
		{"project", "--yes: confirm the mutation"},
		{"model", "requires --yes"},
	} {
		var output bytes.Buffer
		if err := PrintNonInteractiveCommandHelp(&output, tc.target); err != nil {
			t.Fatalf("standalone %q help: %v", tc.target, err)
		}
		if !strings.Contains(output.String(), tc.claim) {
			t.Fatalf("standalone %q help must state %q: %q", tc.target, tc.claim, output.String())
		}
	}
}

// TestStandaloneHelpDoesNotInheritTheInteractiveConfirmationClaim proves the
// standalone surface never repeats the REPL's no-confirmation sentence.
//
// The REPL submits an explicit text directly, so its catalog entry states that
// truthfully. The standalone surface confirms every mutating command, so the
// same sentence is false there. A command whose standalone body inherits the
// catalog entry therefore advertises the opposite of its own behaviour, which is
// exactly the defect this test refuses: it names the sentence, so a regression
// reports the wrong claim instead of a hash mismatch.
func TestStandaloneHelpDoesNotInheritTheInteractiveConfirmationClaim(t *testing.T) {
	for _, target := range []string{
		"start", "resume", "stop", "clean", "drive",
		"send", "btw", "interrupt", "ctl", "exec", "project", "model",
	} {
		var output bytes.Buffer
		if err := PrintNonInteractiveCommandHelp(&output, target); err != nil {
			t.Fatalf("standalone %q help: %v", target, err)
		}
		for _, claim := range []string{
			"without a confirmation question",
			"submits directly",
			"rejected in interactive mode",
		} {
			if strings.Contains(output.String(), claim) {
				t.Fatalf("standalone %q help must not claim %q: %q", target, claim, output.String())
			}
		}
	}
}

// TestStandaloneStopHelpStatesItsOwnGrammar proves stop no longer prints the
// interactive row-number grammar.
//
// stop overrode only its syntax, so its standalone body inherited the catalog
// entry: a bare row number, a current-session default and a rejected --json. The
// standalone surface has no rendered table and does accept --json, so all three
// were false. The row-number sentence is asserted absent by its own wording,
// because a row number is the one argument the standalone form cannot accept.
func TestStandaloneStopHelpStatesItsOwnGrammar(t *testing.T) {
	var output bytes.Buffer
	if err := PrintNonInteractiveCommandHelp(&output, "stop"); err != nil {
		t.Fatal(err)
	}
	rendered := output.String()
	if strings.Contains(rendered, "bare list row number") {
		t.Fatalf("standalone stop help must not advertise a row number: %q", rendered)
	}
	if strings.Contains(rendered, "rejected in interactive mode") {
		t.Fatalf("standalone stop help must not reject --json: %q", rendered)
	}
	if !strings.Contains(rendered, "--yes: confirm the stop") {
		t.Fatalf("standalone stop help must state the --yes requirement: %q", rendered)
	}
	if !strings.Contains(rendered, "--json: write the structured receipt") {
		t.Fatalf("standalone stop help must advertise --json: %q", rendered)
	}
}

// TestStandaloneHelpExamplesCarryTheYesFlag proves every standalone example line
// for a mutating command is an invocation the operator can actually run.
//
// A parameter list that states --yes is not enough: the examples are the lines an
// operator copies, and the catalog examples are the interactive spelling, which
// carries no endpoint, no resource and no --yes. A command that overrides its
// parameters but inherits the catalog examples therefore documents the flag and
// then demonstrates an invocation that exits 2 with "confirmation required".
//
// The assertion parses the rendered Examples block instead of the source slice,
// because the defect is a missing override: the inherited slice is not visible in
// the command's own case block, so only the rendered output shows what the
// operator reads. Commands that mix read-only and mutating forms are listed with
// the subcommand word that makes an example mutating, so a read-only example is
// not required to carry a flag it does not need.
func TestStandaloneHelpExamplesCarryTheYesFlag(t *testing.T) {
	for _, tc := range []struct {
		target string
		// mutatingWord is empty when every example of the command mutates.
		mutatingWord string
	}{
		{target: "start"},
		{target: "resume"},
		{target: "stop"},
		{target: "clean"},
		{target: "send"},
		{target: "btw"},
		{target: "interrupt"},
		{target: "ctl"},
		{target: "exec"},
		{target: "drive", mutatingWord: "drive start"},
		{target: "drive", mutatingWord: "drive stop"},
		{target: "project", mutatingWord: "project add"},
		{target: "project", mutatingWord: "project remove"},
		{target: "model", mutatingWord: "model set"},
	} {
		var output bytes.Buffer
		if err := PrintNonInteractiveCommandHelp(&output, tc.target); err != nil {
			t.Fatalf("standalone %q help: %v", tc.target, err)
		}
		examples := renderedExamples(output.String())
		if len(examples) == 0 {
			t.Fatalf("standalone %q help rendered no examples: %q", tc.target, output.String())
		}
		matched := 0
		for _, example := range examples {
			if tc.mutatingWord != "" && !strings.Contains(example, tc.mutatingWord) {
				continue
			}
			matched++
			if !strings.Contains(example, "--yes") {
				t.Fatalf("standalone %q example %q must carry --yes, because the command is confirmed on this surface", tc.target, example)
			}
		}
		if matched == 0 {
			t.Fatalf("standalone %q help rendered no example for %q: %v", tc.target, tc.mutatingWord, examples)
		}
	}
}

// renderedExamples returns the example lines of a rendered help body, without the
// two-space indent the renderer adds. It stops at the first line that is neither
// indented nor blank, so a later section is never read as an example.
func renderedExamples(rendered string) []string {
	lines := strings.Split(rendered, "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "Examples:" {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return nil
	}
	var examples []string
	for _, line := range lines[start:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !strings.HasPrefix(line, "  ") {
			break
		}
		examples = append(examples, strings.TrimSpace(line))
	}
	return examples
}

// TestUnitCStartAuthorityStateSnapshotCanBeComparedExactly verifies the exact parser or renderer contract.
func TestUnitCStartAuthorityStateSnapshotCanBeComparedExactly(t *testing.T) {
	state := seedUnitCState()
	state.Scope.Kind = ScopeSession
	before := cloneUnitCState(state)
	api := newUnitCAPI()
	var out, diag bytes.Buffer
	exit, err := executeInteractiveLine(context.Background(), api, &state, "start", make(chan lineReadResult), &out, io.Discard, &diag, InteractiveOptions{})
	if exit || err == nil || !strings.Contains(err.Error(), "session") || !reflect.DeepEqual(state, before) || out.Len() != 0 || diag.Len() != 0 {
		t.Fatalf("authority rejection exit=%v err=%v stateEqual=%v output=%q diag=%q", exit, err, reflect.DeepEqual(state, before), out.String(), diag.String())
	}
	assertNoAPIActivity(t, api)
}

// TestUnitCStartDraftParserRejectsExplicitMalformedPositions verifies the exact parser or renderer contract.
func TestUnitCStartDraftParserRejectsExplicitMalformedPositions(t *testing.T) {
	for _, line := range []string{
		"'' r --profile p --profile-revision v",
		"e '' --profile p --profile-revision v",
		"-e r --profile p --profile-revision v",
	} {
		t.Run(line, func(t *testing.T) {
			if _, err := parseInteractiveStartDraft(line); err == nil {
				t.Fatalf("parseInteractiveStartDraft(%q) accepted malformed positional value", line)
			}
		})
	}
}
