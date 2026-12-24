package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writePersonalizationFile creates one readable markdown file and returns its path.
func writePersonalizationFile(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write personalization file: %v", err)
	}
	return path
}

// TestResolvePersonalizationKeepsOrderAndDropsUnusablePaths pins the two properties
// the injection depends on. Order matters because the operator wrote the list in
// the order the files should be read. Dropping matters because the core reads these
// files at import time and raises FileNotFoundError for a missing one, so a stale
// path forwarded verbatim would fail the launch instead of degrading.
func TestResolvePersonalizationKeepsOrderAndDropsUnusablePaths(t *testing.T) {
	first := writePersonalizationFile(t, "first.md", "# first\n")
	second := writePersonalizationFile(t, "second.md", "# second\n")
	directory := t.TempDir()

	environment := []string{
		"PATH=/usr/bin",
		personalizationEnvironment + "=" + first + ", relative.md, " + directory + ",, " + second + ", /nowhere/absent.md",
	}
	got := resolvePersonalization(environment)
	want := []string{first, second}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("resolvePersonalization = %v, want %v in the configured order", got, want)
	}
}

// TestResolvePersonalizationIsEmptyWhenUnconfigured pins the fail-closed default: a
// node whose operator wrote no personalization must receive content nobody chose.
func TestResolvePersonalizationIsEmptyWhenUnconfigured(t *testing.T) {
	for name, environment := range map[string][]string{
		"absent":     {"PATH=/usr/bin"},
		"empty":      {personalizationEnvironment + "="},
		"blank":      {personalizationEnvironment + "=   "},
		"separators": {personalizationEnvironment + "=,,"},
	} {
		if got := resolvePersonalization(environment); len(got) != 0 {
			t.Fatalf("%s: resolvePersonalization = %v, want no files", name, got)
		}
	}
}

// TestPersonalizationEnvArgIsAbsentWhenUnconfigured pins that an unconfigured
// Endpoint adds no launch option at all. Passing an empty value would clear a
// personalization the deployment configured elsewhere.
func TestPersonalizationEnvArgIsAbsentWhenUnconfigured(t *testing.T) {
	if got := personalizationEnvArg(nil); got != nil {
		t.Fatalf("personalizationEnvArg(nil) = %v, want no argument", got)
	}
	if got := personalizationEnvArg([]string{}); got != nil {
		t.Fatalf("personalizationEnvArg(empty) = %v, want no argument", got)
	}
	got := personalizationEnvArg([]string{"/p/a.md", "/p/b.md"})
	want := "SYSTEM_PROMPT_EXTRA_FILES=/p/a.md,/p/b.md"
	if len(got) != 2 || got[0] != "--env" || got[1] != want {
		t.Fatalf("personalizationEnvArg = %v, want [--env %s]", got, want)
	}
}

// TestAgentStartArgvInjectsPersonalization drives the real argv builder and asserts
// the exact tail, because a rewrite that dropped the option would still produce a
// valid launch that silently injected nothing.
func TestAgentStartArgvInjectsPersonalization(t *testing.T) {
	payload := json.RawMessage(`{"folder":"/work/demo","task":"do it"}`)

	configured, err := agentStartArgs([]string{"/p/a.md", "/p/b.md"}, payload)
	if err != nil {
		t.Fatalf("agentStartArgs: %v", err)
	}
	tail := strings.Join(configured[len(configured)-2:], " ")
	if tail != "--env SYSTEM_PROMPT_EXTRA_FILES=/p/a.md,/p/b.md" {
		t.Fatalf("agent.start argv tail = %q, want the injection option last", tail)
	}

	plain, err := agentStartArgs(nil, payload)
	if err != nil {
		t.Fatalf("agentStartArgs: %v", err)
	}
	for _, arg := range plain {
		if strings.HasPrefix(arg, "--env") || strings.Contains(arg, systemPromptExtraFilesEnvironment) {
			t.Fatalf("agent.start argv = %v, want no injection option when nothing is configured", plain)
		}
	}
}

// TestAgentStartInjectsPersonalizationThroughTheProvider proves the wiring rather
// than only the builder: the files resolved at startup must reach the argv the
// Provider actually runs. A builder test alone would stay green while the launch
// path dropped the value on the way in.
func TestAgentStartInjectsPersonalizationThroughTheProvider(t *testing.T) {
	path := writePersonalizationFile(t, "ac-test.md", "# personalization\n")
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		strings.Join([]string{"workspace", "agent", "/work/demo", "--background", "--json", "--non-interactive", "--task=do it", "--env", "SYSTEM_PROMPT_EXTRA_FILES=" + path}, "\x00"): answer(`{"ok":true,"session_id":"s-1"}`),
	}}
	provider := newProvider(runner, controlCatalog{}, supportedPlatform, t.TempDir(), "", resolvePersonalization([]string{personalizationEnvironment + "=" + path}))

	_, err := provider.execute(context.Background(), request{
		version:      currentVersion(),
		RequestID:    "request-1",
		Function:     functionExecute,
		AdapterID:    "topsailai-primary",
		DeadlineAtMS: 1_700_000_030_000,
		InvocationID: "inv-1",
		Target: &target{
			ResourceKind:        resourceLaunchProfile,
			ProviderResourceKey: launchProfileKey,
			ExpectedGeneration:  launchProfileRevision,
		},
		Operation: &namedContract{Name: operationAgentStart, Version: "v1"},
		Payload:   json.RawMessage(`{"folder":"/work/demo","task":"do it"}`),
	})
	if err != nil {
		t.Fatalf("execute refused an agent.start: %v", err)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("the provider ran %d commands, want 1", len(runner.calls))
	}
	args := runner.calls[0].args
	if args[len(args)-2] != "--env" || args[len(args)-1] != "SYSTEM_PROMPT_EXTRA_FILES="+path {
		t.Fatalf("provider argv = %v, want the injection option last", args)
	}
}

// TestAgentStartWithoutPersonalizationRunsNoInjectionOption proves the other half:
// an unconfigured Endpoint must not add the option at all, because an empty value
// would clear a personalization the deployment configured elsewhere.
func TestAgentStartWithoutPersonalizationRunsNoInjectionOption(t *testing.T) {
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		strings.Join([]string{"workspace", "agent", "/work/demo", "--background", "--json", "--non-interactive", "--task=do it"}, "\x00"): answer(`{"ok":true,"session_id":"s-1"}`),
	}}
	provider := newProvider(runner, controlCatalog{}, supportedPlatform, t.TempDir(), "", nil)

	_, err := provider.execute(context.Background(), request{
		version:      currentVersion(),
		RequestID:    "request-1",
		Function:     functionExecute,
		AdapterID:    "topsailai-primary",
		DeadlineAtMS: 1_700_000_030_000,
		InvocationID: "inv-1",
		Target: &target{
			ResourceKind:        resourceLaunchProfile,
			ProviderResourceKey: launchProfileKey,
			ExpectedGeneration:  launchProfileRevision,
		},
		Operation: &namedContract{Name: operationAgentStart, Version: "v1"},
		Payload:   json.RawMessage(`{"folder":"/work/demo","task":"do it"}`),
	})
	if err != nil {
		t.Fatalf("execute refused an agent.start: %v", err)
	}
	for _, arg := range runner.calls[0].args {
		if strings.HasPrefix(arg, "--env") || strings.Contains(arg, systemPromptExtraFilesEnvironment) {
			t.Fatalf("provider argv = %v, want no injection option when nothing is configured", runner.calls[0].args)
		}
	}
}
