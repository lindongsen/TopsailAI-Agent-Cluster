package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
	"topsailai_agent_cluster/internal/tui"
)

// startPathStub advertises agent.start so a standalone start can reach the
// payload path, and records the admitted intents.
type startPathStub struct {
	actionPathStub
}

func (s *startPathStub) GetCapabilities(context.Context, string) (protocol.CapabilityDescriptor, error) {
	return protocol.CapabilityDescriptor{Revision: "rev-1", Capabilities: []protocol.Capability{
		{Name: protocol.OperationAgentStart},
	}}, nil
}

// sendPathStub advertises message.send, because a send is refused before any
// payload is read when the endpoint does not publish that capability. The start
// stub cannot serve these cases: it advertises agent.start only, so a send test
// built on it would fail on capability resolution instead of on the sentinel.
type sendPathStub struct {
	actionPathStub
}

func (s *sendPathStub) GetCapabilities(context.Context, string) (protocol.CapabilityDescriptor, error) {
	return protocol.CapabilityDescriptor{Revision: "rev-1", Capabilities: []protocol.Capability{
		{Name: protocol.OperationMessageSend},
	}}, nil
}

// runStartAction executes one standalone start with an explicit colour policy.
func runStartAction(t *testing.T, input string, color tui.ColorPolicy, args ...string) (string, string, *startPathStub, error) {
	t.Helper()
	stub := &startPathStub{}
	var out, diagnostics strings.Builder
	err := action(context.Background(), stub, &out, strings.NewReader(input), &diagnostics, color, args, true, false, 100, "profile-1", "rev-1", "", "", "", "", "")
	return out.String(), diagnostics.String(), stub, err
}

// TestStandaloneStartWithoutTaskReadsMultiLineBlock proves a start with no task
// enters multi-line task mode and the terminator never becomes task content.
func TestStandaloneStartWithoutTaskReadsMultiLineBlock(t *testing.T) {
	out, _, stub, err := runStartAction(t, "first line\nsecond line\nEOF\n", tui.ColorPolicy{}, "start", "ep", "session")
	if err != nil {
		t.Fatal(err)
	}
	if len(stub.intents) != 1 {
		t.Fatalf("intent count=%d", len(stub.intents))
	}
	var payload map[string]string
	if err := json.Unmarshal(stub.intents[0].Payload, &payload); err != nil {
		t.Fatalf("payload=%s error=%v", stub.intents[0].Payload, err)
	}
	if got, want := payload["task"], "first line\nsecond line"; got != want {
		t.Fatalf("task=%q want=%q", got, want)
	}
	if strings.Contains(payload["task"], tui.MultiLineTerminator) {
		t.Fatalf("terminator leaked into the task: %q", payload["task"])
	}
	if !strings.Contains(out, tui.TaskEchoHeader) {
		t.Fatalf("accepted task was not echoed: %q", out)
	}
}

// TestStandaloneStartMultiLineEndsAtEndOfInput proves Ctrl+D finishes the task
// block without a terminator line.
func TestStandaloneStartMultiLineEndsAtEndOfInput(t *testing.T) {
	_, _, stub, err := runStartAction(t, "only line\n", tui.ColorPolicy{}, "start", "ep", "session")
	if err != nil {
		t.Fatal(err)
	}
	if len(stub.intents) != 1 {
		t.Fatalf("intent count=%d", len(stub.intents))
	}
	var payload map[string]string
	if err := json.Unmarshal(stub.intents[0].Payload, &payload); err != nil {
		t.Fatalf("payload=%s error=%v", stub.intents[0].Payload, err)
	}
	if got, want := payload["task"], "only line"; got != want {
		t.Fatalf("task=%q want=%q", got, want)
	}
}

// TestStandaloneStartEchoesTaskVerbatimWithColor proves the echo reproduces the
// accepted task exactly, with colour, so the operator can verify it.
func TestStandaloneStartEchoesTaskVerbatimWithColor(t *testing.T) {
	out, _, _, err := runStartAction(t, "first line\n  indented line\nEOF\n", tui.ColorPolicy{Enabled: true}, "start", "ep", "session")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "\x1b[1;36m"+tui.TaskEchoHeader+"\x1b[0m") {
		t.Fatalf("echo header missing or unstyled: %q", out)
	}
	for _, line := range []string{"first line", "  indented line"} {
		if !strings.Contains(out, "\x1b[32m"+line+"\x1b[0m") {
			t.Fatalf("echo line %q missing or unstyled: %q", line, out)
		}
	}
}

// TestStandaloneStartEchoIsPlainWithoutColor proves the echo is byte identical
// plain text when colour is disabled.
func TestStandaloneStartEchoIsPlainWithoutColor(t *testing.T) {
	out, _, _, err := runStartAction(t, "first line\n  indented line\nEOF\n", tui.ColorPolicy{}, "start", "ep", "session")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("plain echo carries ANSI styling: %q", out)
	}
	if !strings.Contains(out, tui.TaskEchoHeader+"\nfirst line\n  indented line\n") {
		t.Fatalf("echo=%q", out)
	}
}

// TestStandaloneStartJSONKeepsEchoOffStdout proves --json output stays
// machine-readable: the echo goes to the diagnostics stream instead.
func TestStandaloneStartJSONKeepsEchoOffStdout(t *testing.T) {
	stub := &startPathStub{}
	var out, diagnostics strings.Builder
	err := action(context.Background(), stub, &out, strings.NewReader("body line\nEOF\n"), &diagnostics, tui.ColorPolicy{Enabled: true}, []string{"start", "ep", "session"}, true, true, 100, "profile-1", "rev-1", "", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), tui.TaskEchoHeader) {
		t.Fatalf("echo corrupted the JSON output stream: %q", out.String())
	}
	if !strings.Contains(diagnostics.String(), tui.TaskEchoHeader) {
		t.Fatalf("echo missing from diagnostics: %q", diagnostics.String())
	}
}

// TestStandaloneStartRejectsEmptyBlock proves an immediately terminated block
// is an explicit error and admits no command.
func TestStandaloneStartRejectsEmptyBlock(t *testing.T) {
	for _, input := range []string{"EOF\n", "", "\n\nEOF\n"} {
		_, _, stub, err := runStartAction(t, input, tui.ColorPolicy{}, "start", "ep", "session")
		if err == nil || err.Error() != "payload must not be empty" {
			t.Fatalf("input=%q error=%v", input, err)
		}
		if len(stub.intents) != 0 {
			t.Fatalf("input=%q admitted %d intents", input, len(stub.intents))
		}
	}
}

// TestStandaloneStartRejectsOversizedBlock proves the task payload bound is
// enforced while reading, so an oversized task never reaches admission.
//
// The fixture is built from the contract ceiling rather than a fixed size, because
// a hardcoded block stops being oversized the moment the bound is raised: three
// 4000-byte lines were 12000 bytes, which the 96 KiB ceiling accepts, so the test
// asserted a refusal that no longer happens.
func TestStandaloneStartRejectsOversizedBlock(t *testing.T) {
	oversized := protocol.MaxInitialTaskCeilingBytes/4000 + 1
	input := strings.Repeat(strings.Repeat("x", 4000)+"\n", oversized) + "EOF\n"
	_, _, stub, err := runStartAction(t, input, tui.ColorPolicy{}, "start", "ep", "session")
	if err == nil || !strings.Contains(err.Error(), "task exceeds the maximum length") {
		t.Fatalf("error=%v", err)
	}
	if len(stub.intents) != 0 {
		t.Fatalf("admitted %d intents", len(stub.intents))
	}
}

// TestStandaloneStartTaskFlagWinsOverMultiLine proves --task stays authoritative
// and never consumes the command input stream.
func TestStandaloneStartTaskFlagWinsOverMultiLine(t *testing.T) {
	stub := &startPathStub{}
	var out, diagnostics strings.Builder
	input := &unreadableInput{}
	err := action(context.Background(), stub, &out, input, &diagnostics, tui.ColorPolicy{}, []string{"start", "ep", "session"}, true, false, 100, "profile-1", "rev-1", "", "flag task", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if input.reads != 0 {
		t.Fatalf("--task read the input stream %d times", input.reads)
	}
	if len(stub.intents) != 1 {
		t.Fatalf("intent count=%d", len(stub.intents))
	}
	var payload map[string]string
	if err := json.Unmarshal(stub.intents[0].Payload, &payload); err != nil {
		t.Fatalf("payload=%s error=%v", stub.intents[0].Payload, err)
	}
	if got, want := payload["task"], "flag task"; got != want {
		t.Fatalf("task=%q want=%q", got, want)
	}
	if strings.Contains(out.String(), tui.TaskEchoHeader) {
		t.Fatalf("--task was echoed: %q", out.String())
	}
}

// TestStandaloneStartPositionalTaskWinsOverMultiLine proves the positional task
// stays authoritative and never consumes the command input stream.
func TestStandaloneStartPositionalTaskWinsOverMultiLine(t *testing.T) {
	stub := &startPathStub{}
	var out, diagnostics strings.Builder
	input := &unreadableInput{}
	err := action(context.Background(), stub, &out, input, &diagnostics, tui.ColorPolicy{}, []string{"start", "ep", "session", "positional task"}, true, false, 100, "profile-1", "rev-1", "", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if input.reads != 0 {
		t.Fatalf("positional task read the input stream %d times", input.reads)
	}
	if len(stub.intents) != 1 {
		t.Fatalf("intent count=%d", len(stub.intents))
	}
	var payload map[string]string
	if err := json.Unmarshal(stub.intents[0].Payload, &payload); err != nil {
		t.Fatalf("payload=%s error=%v", stub.intents[0].Payload, err)
	}
	if got, want := payload["task"], "positional task"; got != want {
		t.Fatalf("task=%q want=%q", got, want)
	}
	if strings.Contains(out.String(), tui.TaskEchoHeader) {
		t.Fatalf("positional task was echoed: %q", out.String())
	}
}

// TestStandaloneStartTaskFlagSentinelReadsMultiLine proves "--task -" reads the
// block instead of submitting a literal dash, and that the accepted task is
// echoed so the operator can verify it before the launch is admitted.
//
// The sentinel is the whole point of the change: before it, "--task -" submitted
// the string "-" and the operator's piped task was never read, so the command
// reported success while sending nothing they wrote.
func TestStandaloneStartTaskFlagSentinelReadsMultiLine(t *testing.T) {
	stub := &startPathStub{}
	var out, diagnostics strings.Builder
	input := strings.NewReader("first line\nsecond line\nEOF\n")
	err := action(context.Background(), stub, &out, input, &diagnostics, tui.ColorPolicy{}, []string{"start", "ep", "session"}, true, false, 100, "profile-1", "rev-1", "", "-", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(stub.intents) != 1 {
		t.Fatalf("intent count=%d", len(stub.intents))
	}
	var payload map[string]string
	if err := json.Unmarshal(stub.intents[0].Payload, &payload); err != nil {
		t.Fatalf("payload=%s error=%v", stub.intents[0].Payload, err)
	}
	if got, want := payload["task"], "first line\nsecond line"; got != want {
		t.Fatalf("task=%q want=%q", got, want)
	}
	// The block form echoes the accepted task, so the operator can verify it.
	if !strings.Contains(out.String(), tui.TaskEchoHeader) {
		t.Fatalf("sentinel task was not echoed: %q", out.String())
	}
}

// TestStandaloneStartTaskFlagSentinelReadsTheStream proves the flag sentinel
// actually consumes the command input, which is the difference between reading a
// block and submitting the sentinel as text.
func TestStandaloneStartTaskFlagSentinelReadsTheStream(t *testing.T) {
	stub := &startPathStub{}
	var out, diagnostics strings.Builder
	input := strings.NewReader("piped task\nEOF\n")
	err := action(context.Background(), stub, &out, input, &diagnostics, tui.ColorPolicy{}, []string{"start", "ep", "session"}, true, false, 100, "profile-1", "rev-1", "", "-", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(stub.intents) != 1 {
		t.Fatalf("intent count=%d", len(stub.intents))
	}
	var payload map[string]string
	if err := json.Unmarshal(stub.intents[0].Payload, &payload); err != nil {
		t.Fatalf("payload=%s error=%v", stub.intents[0].Payload, err)
	}
	if got, want := payload["task"], "piped task"; got != want {
		t.Fatalf("task=%q want=%q", got, want)
	}
}

// TestStandaloneSendSentinelReadsMultiLine proves the positional sentinel works
// on send, where the text slot has no flag form at all.
func TestStandaloneSendSentinelReadsMultiLine(t *testing.T) {
	stub := &sendPathStub{}
	var out, diagnostics strings.Builder
	input := strings.NewReader("message body\nEOF\n")
	err := action(context.Background(), stub, &out, input, &diagnostics, tui.ColorPolicy{}, []string{"send", "ep", "session", "-"}, true, false, 100, "", "", "", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(stub.intents) != 1 {
		t.Fatalf("intent count=%d", len(stub.intents))
	}
	var payload map[string]string
	if err := json.Unmarshal(stub.intents[0].Payload, &payload); err != nil {
		t.Fatalf("payload=%s error=%v", stub.intents[0].Payload, err)
	}
	if got, want := payload["text"], "message body"; got != want {
		t.Fatalf("text=%q want=%q", got, want)
	}
}

// TestStandaloneSentinelKeepsLiteralDashReachable proves a literal "-" is still
// expressible, so the sentinel does not remove the ability to send that text.
//
// The escape hatch is the omitted form: the block reader treats every line as
// content, so a piped "-" is the message itself.
func TestStandaloneSentinelKeepsLiteralDashReachable(t *testing.T) {
	stub := &sendPathStub{}
	var out, diagnostics strings.Builder
	input := strings.NewReader("-\nEOF\n")
	err := action(context.Background(), stub, &out, input, &diagnostics, tui.ColorPolicy{}, []string{"send", "ep", "session"}, true, false, 100, "", "", "", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(stub.intents) != 1 {
		t.Fatalf("intent count=%d", len(stub.intents))
	}
	var payload map[string]string
	if err := json.Unmarshal(stub.intents[0].Payload, &payload); err != nil {
		t.Fatalf("payload=%s error=%v", stub.intents[0].Payload, err)
	}
	if got, want := payload["text"], "-"; got != want {
		t.Fatalf("text=%q want=%q", got, want)
	}
}

// TestStandaloneStartHintsMultiLineOnTerminal proves a bare start on a terminal
// announces how to finish the task block, so the operator never faces a silent
// wait.
func TestStandaloneStartHintsMultiLineOnTerminal(t *testing.T) {
	var output, diagnostics strings.Builder
	input := strings.NewReader("body line\nEOF\n")
	// The unreachable Server fails the command after the block is read; the hint
	// must already be visible by then.
	_ = runWithIO([]string{"--server-url", "http://127.0.0.1:1", "start", "ep", "res"}, input, &output, &diagnostics, true, nil)
	if !strings.Contains(diagnostics.String(), tui.MultiLineTaskHint) {
		t.Fatalf("diagnostics=%q", diagnostics.String())
	}
}

// TestStandaloneStartWithTaskFlagDoesNotHint proves an explicit --task needs no
// multi-line guidance.
func TestStandaloneStartWithTaskFlagDoesNotHint(t *testing.T) {
	var output, diagnostics strings.Builder
	_ = runWithIO([]string{"--server-url", "http://127.0.0.1:1", "--task", "do work", "start", "ep", "res"}, strings.NewReader(""), &output, &diagnostics, true, nil)
	if strings.Contains(diagnostics.String(), tui.MultiLineTaskHint) {
		t.Fatalf("diagnostics=%q", diagnostics.String())
	}
}

// TestMultiLineHint covers the hint matrix directly, so the guidance stays
// limited to the invocations that actually read a block.
//
// The "-" sentinel reads the block, so it must be hinted exactly like the
// omitted form. A hint that appeared only for the omitted spelling would leave
// the operator waiting silently on the spelling this change adds.
func TestMultiLineHint(t *testing.T) {
	cases := []struct {
		name      string
		operation string
		narg      int
		task      string
		text      string
		terminal  bool
		want      string
	}{
		{name: "send bare", operation: "send", narg: 3, terminal: true, want: tui.MultiLineHint},
		{name: "send with text", operation: "send", narg: 4, terminal: true},
		{name: "send with sentinel", operation: "send", narg: 4, text: "-", terminal: true, want: tui.MultiLineHint},
		{name: "btw with sentinel", operation: "btw", narg: 4, text: "-", terminal: true, want: tui.MultiLineContextHint},
		{name: "start bare", operation: "start", narg: 3, terminal: true, want: tui.MultiLineTaskHint},
		{name: "start with positional task", operation: "start", narg: 4, terminal: true},
		{name: "start with positional sentinel", operation: "start", narg: 4, text: "-", terminal: true, want: tui.MultiLineTaskHint},
		{name: "start with task flag", operation: "start", narg: 3, task: "do work", terminal: true},
		{name: "start with task flag sentinel", operation: "start", narg: 3, task: "-", terminal: true, want: tui.MultiLineTaskHint},
		{name: "start not a terminal", operation: "start", narg: 3, terminal: false},
		{name: "stop", operation: "stop", narg: 4, terminal: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := multiLineHint(tc.operation, tc.narg, tc.task, tc.text, tc.terminal); got != tc.want {
				t.Fatalf("hint=%q want=%q", got, tc.want)
			}
		})
	}
}

// TestDiscardedStdinHint covers the matrix that decides when a piped block is
// reported as discarded. The hint exists because the precedence is invisible:
// a positional text wins over stdin, so "printf ... | send ep res <generation>"
// submits the generation as the message and drops the piped message while
// printing a plausible confirmation line.
//
// The pending-input argument is "stdin carries pending input", not "stdin is not
// a terminal". The distinction is the whole point of the helper: a scripted call
// inherits /dev/null, which is not a terminal and holds nothing, so a
// terminal-based condition would warn on every ordinary invocation.
//
// The "-" sentinel is the opposite case: it consumes the pending stream, so it
// must never be reported as a discard. Reporting it would tell the operator the
// block was ignored at the moment it was read.
func TestDiscardedStdinHint(t *testing.T) {
	cases := []struct {
		name    string
		op      string
		narg    int
		task    string
		text    string
		pending bool
		want    bool
	}{
		{name: "send with positional text and a pipe", op: "send", narg: 4, text: "hello", pending: true, want: true},
		{name: "send with positional text and a generation", op: "send", narg: 5, text: "hello", pending: true, want: true},
		{name: "btw with positional text and a pipe", op: "btw", narg: 4, text: "hello", pending: true, want: true},
		{name: "start with positional task and a pipe", op: "start", narg: 4, text: "hello", pending: true, want: true},
		// A bare send reads the pipe, so nothing is discarded.
		{name: "send bare reads the pipe", op: "send", narg: 3, pending: true},
		{name: "btw bare reads the pipe", op: "btw", narg: 3, pending: true},
		{name: "start bare reads the pipe", op: "start", narg: 3, pending: true},
		// The sentinel reads the pipe, so it is not a discard either.
		{name: "send with sentinel reads the pipe", op: "send", narg: 4, text: "-", pending: true},
		{name: "btw with sentinel reads the pipe", op: "btw", narg: 4, text: "-", pending: true},
		{name: "start with positional sentinel reads the pipe", op: "start", narg: 4, text: "-", pending: true},
		// --task is an explicit statement of the task, so the pipe is not
		// reported: the operator already said what to send.
		{name: "start with task flag", op: "start", narg: 3, task: "do work", pending: true},
		// --task - reads the pipe, so it is not a discard.
		{name: "start with task flag sentinel", op: "start", narg: 3, task: "-", pending: true},
		// No pending stream, so there is nothing to discard and the hint would
		// be a false diagnostic.
		{name: "send with positional text and no stream", op: "send", narg: 4, text: "hello"},
		{name: "start with positional task and no stream", op: "start", narg: 4, text: "hello"},
		// Operations that never read a block are unaffected.
		{name: "stop", op: "stop", narg: 4, pending: true},
		{name: "resume", op: "resume", narg: 4, pending: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := discardedStdinHint(tc.op, tc.narg, tc.task, tc.text, tc.pending)
			if tc.want && got == "" {
				t.Fatal("expected a discard hint")
			}
			if !tc.want && got != "" {
				t.Fatalf("hint=%q want empty", got)
			}
		})
	}
}

// TestStdinCarriesPendingInput pins the condition that decides whether a
// discard can happen at all. /dev/null is the case that matters: it is not a
// terminal, so a terminal-based condition reported a discard on every scripted
// invocation, and the false diagnostic trained the operator to ignore the line
// that does matter.
func TestStdinCarriesPendingInput(t *testing.T) {
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	defer devNull.Close()
	if stdinCarriesPendingInput(devNull) {
		t.Fatal("/dev/null holds no block, so it must not be reported as pending input")
	}

	regular, err := os.CreateTemp(t.TempDir(), "pending")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	defer regular.Close()
	if !stdinCarriesPendingInput(regular) {
		t.Fatal("a regular file can hold a block, so it must be reported as pending input")
	}

	// A reader that is not an *os.File is an injected source, so a caller is
	// exercising the read and the hint must stay reachable.
	if !stdinCarriesPendingInput(strings.NewReader("PIPED\n")) {
		t.Fatal("an injected reader must be treated as pending input")
	}
}

// TestStandaloneSendWithPositionalTextWarnsAboutThePipe proves the hint reaches
// the diagnostics stream on the real dispatch path, not only through the helper.
// The endpoint is unreachable, so the command fails after the hint is written,
// which is the same order the operator sees.
func TestStandaloneSendWithPositionalTextWarnsAboutThePipe(t *testing.T) {
	var output, diagnostics strings.Builder
	_ = runWithIO([]string{"--server-url", "http://127.0.0.1:1", "--yes", "send", "ep", "res", "POSITIONAL"}, strings.NewReader("PIPED\n"), &output, &diagnostics, false, nil)
	if !strings.Contains(diagnostics.String(), "the block is ignored") {
		t.Fatalf("diagnostics=%q", diagnostics.String())
	}
	// The warning must never reach stdout, because --json output has to stay
	// machine-readable.
	if strings.Contains(output.String(), "the block is ignored") {
		t.Fatalf("output=%q", output.String())
	}
}

// TestStandaloneSendWithoutTextDoesNotWarn proves the warning is limited to the
// invocation that actually discards the pipe.
func TestStandaloneSendWithoutTextDoesNotWarn(t *testing.T) {
	var output, diagnostics strings.Builder
	_ = runWithIO([]string{"--server-url", "http://127.0.0.1:1", "--yes", "send", "ep", "res"}, strings.NewReader("PIPED\n"), &output, &diagnostics, false, nil)
	if strings.Contains(diagnostics.String(), "the block is ignored") {
		t.Fatalf("diagnostics=%q", diagnostics.String())
	}
}

// TestTaskEchoWriter covers the stream selection that keeps --json clean.
func TestTaskEchoWriter(t *testing.T) {
	var output, diagnostics strings.Builder
	if got := taskEchoWriter(&output, &diagnostics, false); got != &output {
		t.Fatal("plain mode must echo to the output stream")
	}
	if got := taskEchoWriter(&output, &diagnostics, true); got != &diagnostics {
		t.Fatal("JSON mode must echo to the diagnostics stream")
	}
}

// TestStandaloneStartValidatesProfileBeforeReadingTask proves an incomplete start
// fails before the task block is read, so the operator never types a whole task
// only to have the invocation rejected.
func TestStandaloneStartValidatesProfileBeforeReadingTask(t *testing.T) {
	input := &unreadableInput{}
	var out, diagnostics strings.Builder
	err := action(context.Background(), &startPathStub{}, &out, input, &diagnostics, tui.ColorPolicy{}, []string{"start", "ep", "session"}, true, false, 100, "", "", "", "", "", "", "")
	if err == nil {
		t.Fatal("a start without a launch profile must fail")
	}
	if !strings.Contains(err.Error(), "--profile") {
		t.Fatalf("error=%v", err)
	}
	if input.reads != 0 {
		t.Fatalf("the task block was read %d times before the profile check", input.reads)
	}
	if strings.Contains(out.String(), tui.TaskEchoHeader) {
		t.Fatalf("a rejected start must not echo a task: %q", out.String())
	}
}
