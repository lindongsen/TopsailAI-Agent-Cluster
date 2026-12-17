package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

type runnerAnswer struct {
	stdout string
	stderr string
	err    error
}
type recordedCall struct{ args []string }
type scriptedRunner struct {
	t       *testing.T
	answers map[string][]runnerAnswer
	calls   []recordedCall
}

func (r *scriptedRunner) Run(_ context.Context, args []string, _ []byte) ([]byte, []byte, error) {
	key := strings.Join(args, "\x00")
	r.calls = append(r.calls, recordedCall{append([]string(nil), args...)})
	values := r.answers[key]
	if len(values) == 0 {
		r.t.Fatalf("unexpected CLI call: %v", args)
	}
	answer := values[0]
	r.answers[key] = values[1:]
	return []byte(answer.stdout), []byte(answer.stderr), answer.err
}

// supportedPlatform is a host that can stop a provider process with the strongest
// available binding. It is the value the startup probe reports on a Linux host with
// a readable process table and a working pidfd, so a test that exercises agent.stop
// states the host it assumes instead of inheriting whatever the test machine happens
// to be.
var supportedPlatform = platformCapabilities{ProcAvailable: true, PidfdAvailable: true}

// identityRecheckPlatform is a host that can stop a provider process without a pidfd.
//
// This is the deployment that lost the capability: the kernel supports pidfd_open, so
// the Go probe succeeded, but the interpreter running the provider CLI has no pidfd
// bindings and signals after re-verifying the identity instead. The gate must still
// advertise agent.stop here, because the operation is reachable.
var identityRecheckPlatform = platformCapabilities{ProcAvailable: true}

// unsupportedPlatform is a host that cannot stop a provider process, because the
// process table is unreadable and the target identity cannot be verified at all.
var unsupportedPlatform = platformCapabilities{}

func fixedProvider(r commandRunner) *provider {
	return &provider{runner: r, now: func() time.Time { return time.UnixMilli(1700000000123) }, platform: supportedPlatform}
}
func answer(document string) []runnerAnswer { return []runnerAnswer{{stdout: document}} }

// llmStatsKey is the argv key of the control-channel statistics read one live
// workspace row produces during discovery.
//
// It is built here rather than typed into each fixture so a selector change
// updates every fixture with the read, and a fixture that answers it can only
// answer the exact address the production builder emits.
func llmStatsKey(sessionID string, pid int, isTask bool) string {
	args := []string{"runtime", "control", llmStatsAction, "-s", sessionID, "-p", strconv.Itoa(pid)}
	if isTask {
		args = append(args, "--is-task")
	}
	return strings.Join(append(args, "-a", "{}", "--json"), "\x00")
}

// llmStatsAvailableDocument is one provider answer reporting a measured rate and
// a measured p95 duration for the addressed row.
const llmStatsAvailableDocument = `{"ok":true,"exit_code":0,"action":"control","delivery_state":"control_acknowledged","response":{"request_id":"r","status":"ok","result":{"state":"available","requests_per_minute":3,"request_duration_p95_sec":18.2}}}`

// withLLMStats registers the statistics answer for one live row, so a fixture
// that exercises some other property does not fail on the extra read discovery
// now makes for the row it seeded.
func withLLMStats(answers map[string][]runnerAnswer, sessionID string, pid int, isTask bool) map[string][]runnerAnswer {
	answers[llmStatsKey(sessionID, pid, isTask)] = answer(llmStatsAvailableDocument)
	return answers
}
func queryRequest(name string, target *target, payload string) request {
	value := validRequest(functionQuery)
	value.Query = &namedContract{Name: name, Version: "v1"}
	value.Target = target
	value.Payload = json.RawMessage(payload)
	return value
}
func sessionTarget(t *testing.T) *target {
	t.Helper()
	key, err := providerSessionKey(workspaceItem{SessionID: "s-1", ProviderRowKey: "row", PID: 42})
	if err != nil {
		t.Fatal(err)
	}
	return &target{ResourceKind: resourceSession, ProviderResourceKey: key}
}

func TestDiscoverEmitsStableProviderObservationWithoutClusterID(t *testing.T) {
	doc := `{"items":[{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"input","session_name":"demo","project_workspace":"/work"}],"total":1}`
	r := &scriptedRunner{t: t, answers: withLLMStats(map[string][]runnerAnswer{"workspace\x00list\x00--json\x00--local\x00--include-runtime": answer(doc)}, "s-1", 42, false)}
	p := fixedProvider(r)
	response := p.dispatch(context.Background(), validRequest(functionDiscover))
	if !response.OK || response.Discovery == nil || len(response.Discovery.Observations) != 1 {
		t.Fatalf("response=%+v", response)
	}
	got := response.Discovery.Observations[0]
	if got.ProviderGeneration != "7" || got.State != "waiting_input" || got.ResourceKind != resourceSession {
		t.Fatalf("observation=%+v", got)
	}
	if strings.Contains(string(got.Attributes), "cluster_") {
		t.Fatalf("cluster field leaked: %s", got.Attributes)
	}
	var attrs sessionAttributes
	if err := json.Unmarshal(got.Attributes, &attrs); err != nil || attrs.ProviderSessionID != "s-1" || attrs.ProviderPID != 42 {
		t.Fatalf("attributes=%+v err=%v", attrs, err)
	}
	key2, err := providerSessionKey(workspaceItem{SessionID: "s-1", ProviderRowKey: "row", PID: 9001})
	if err != nil || key2 != got.ProviderResourceKey {
		t.Fatalf("stable key=%q err=%v", key2, err)
	}
}

// TestDiscoverEmitsBothDirectoryCandidates proves the provider forwards the two
// directories the Cluster needs to resolve an operator command.
//
// project_workspace is the stable location and pwd is the directory the session was
// started from. Emitting only the first one removed the fallback the Cluster used to
// have, so a session whose project lives on another host became unrunnable. The
// assertion names both fields, because a provider that emitted only one would still
// satisfy a "the attributes are present" check.
func TestDiscoverEmitsBothDirectoryCandidates(t *testing.T) {
	doc := `{"items":[{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"project_workspace":"/work/project","pwd":"/work/project/sub"}],"total":1}`
	r := &scriptedRunner{t: t, answers: withLLMStats(map[string][]runnerAnswer{"workspace\x00list\x00--json\x00--local\x00--include-runtime": answer(doc)}, "s-1", 42, false)}
	response := fixedProvider(r).dispatch(context.Background(), validRequest(functionDiscover))
	if !response.OK || response.Discovery == nil || len(response.Discovery.Observations) != 1 {
		t.Fatalf("response=%+v", response)
	}
	var attrs sessionAttributes
	if err := json.Unmarshal(response.Discovery.Observations[0].Attributes, &attrs); err != nil {
		t.Fatalf("decode attributes: %v", err)
	}
	if attrs.ProviderProjectWorkspace != "/work/project" {
		t.Fatalf("project workspace = %q", attrs.ProviderProjectWorkspace)
	}
	if attrs.ProviderPwd != "/work/project/sub" {
		t.Fatalf("pwd = %q", attrs.ProviderPwd)
	}
}

// TestProjectCatalogRejectsAnUnsafeProjectPath proves the Provider applies the same
// folder rule the Cluster applies.
//
// The Cluster refuses a folder with leading or trailing whitespace and a folder
// containing a control character. Checking only for emptiness let both through, so
// the Provider reported a project the Cluster would never accept. Each rejected
// shape is asserted separately, because a single "it failed" check cannot tell which
// rule fired.
func TestProjectCatalogRejectsAnUnsafeProjectPath(t *testing.T) {
	cases := map[string]string{
		"leading whitespace":  `[{"name":"demo","path":" /work/demo"}]`,
		"trailing whitespace": `[{"name":"demo","path":"/work/demo "}]`,
		"control character":   `[{"name":"demo","path":"/work/de\u0007mo"}]`,
	}
	for name, document := range cases {
		t.Run(name, func(t *testing.T) {
			r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{"project\x00list\x00--json": answer(document)}}
			response := fixedProvider(r).dispatch(context.Background(), queryRequest(queryProjectCatalog, nil, `{}`))
			if response.OK || response.Error == nil {
				t.Fatalf("an unsafe project path was accepted: %+v", response)
			}
		})
	}
}

// TestProjectCatalogAcceptsAnOrdinaryProjectPath proves the rule is not a blanket
// refusal.
//
// Without this half, a validator that rejected every path would pass the rejection
// test while making every project unlaunchable.
func TestProjectCatalogAcceptsAnOrdinaryProjectPath(t *testing.T) {
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{"project\x00list\x00--json": answer(`[{"name":"demo","path":"/work/demo"}]`)}}
	response := fixedProvider(r).dispatch(context.Background(), queryRequest(queryProjectCatalog, nil, `{}`))
	if !response.OK || response.QueryResult == nil {
		t.Fatalf("response=%+v", response)
	}
	if !strings.Contains(string(response.QueryResult), "/work/demo") {
		t.Fatalf("query result = %s", response.QueryResult)
	}
}

// TestProjectCatalogKeysAreStableByPath proves display-name changes do not
// remint identity while different paths remain distinct.
func TestProjectCatalogKeysAreStableByPath(t *testing.T) {
	read := func(document string) projectCatalogResult {
		t.Helper()
		r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{"project\x00list\x00--json": answer(document)}}
		response := fixedProvider(r).dispatch(context.Background(), queryRequest(queryProjectCatalog, nil, `{}`))
		if !response.OK {
			t.Fatalf("response=%+v", response)
		}
		var result projectCatalogResult
		if err := json.Unmarshal(response.QueryResult, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := read(`[{"name":"old","path":"/work/demo"},{"name":"other","path":"/work/other"}]`)
	renamed := read(`[{"name":"new","path":"/work/demo"}]`)
	if first.Projects[0].ProviderResourceKey != renamed.Projects[0].ProviderResourceKey {
		t.Fatalf("same path keys differ: %q %q", first.Projects[0].ProviderResourceKey, renamed.Projects[0].ProviderResourceKey)
	}
	if first.Projects[0].ProviderResourceKey == first.Projects[1].ProviderResourceKey {
		t.Fatalf("different paths share key %q", first.Projects[0].ProviderResourceKey)
	}
}

func TestInspectMatchesExactProviderRow(t *testing.T) {
	target := sessionTarget(t)
	doc := `{"items":[{"session_id":"s-1","filename":"other","pid":42,"process_generation":8},{"session_id":"s-1","filename":"row","pid":99,"process_generation":9}],"total":2}`
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{"workspace\x00list\x00--json": answer(doc)}}
	p := fixedProvider(r)
	request := validRequest(functionInspect)
	request.Target = target
	response := p.dispatch(context.Background(), request)
	if !response.OK || response.Inspection == nil || !response.Inspection.Found || !response.Inspection.Live {
		t.Fatalf("response=%+v", response)
	}
	if response.Inspection.Observation.ProviderGeneration != "9" {
		t.Fatalf("inspection=%+v", response.Inspection)
	}
}

func TestTypedQueriesReturnProviderFactsWithoutClusterIDs(t *testing.T) {
	session := sessionTarget(t)
	tests := []struct {
		name, query, payload string
		target               *target
		answers              map[string][]runnerAnswer
		forbidden            string
	}{
		{name: "launch", query: queryLaunchOptions, payload: `{}`, answers: map[string][]runnerAnswer{}, forbidden: "launch_profile_id"},
		{name: "project", query: queryProjectCatalog, payload: `{}`, answers: map[string][]runnerAnswer{"project\x00list\x00--json": answer(`[{"name":"demo","path":"/work/demo"}]`)}, forbidden: "project_id"},
		{name: "history", query: queryHistoryMessages, payload: `{"limit":10}`, answers: map[string][]runnerAnswer{"project\x00list_sessions\x00--json": answer(`[{"session_id":"s-old","status":"Idle","task":"work"}]`)}, forbidden: "resource_id"},
		{name: "models", query: queryModelCatalog, payload: `{}`, target: session, answers: map[string][]runnerAnswer{"workspace\x00list\x00--json\x00--local": answer(`{"items":[{"session_id":"s-1","filename":"row","pid":77}]}`), "models\x00list\x00--json": answer(`[{"name":"fast","protocol":"openai-compatible"}]`), "session\x00info\x00s-1\x00--json": answer(`{"model_name":"fast"}`)}, forbidden: "model_profile_id"},
		{name: "messages", query: querySessionMessages, payload: `{"max_chars":0,"max_tokens":0}`, target: &target{ResourceKind: resourceSession, ProviderResourceKey: "s-1"}, answers: map[string][]runnerAnswer{"session\x00info\x00s-1\x00--json": answer(`{}`), "session\x00history\x00s-1\x00--json": answer(`{"ok":true,"session_id":"s-1","message_count":1,"messages":[{"role":"user","content":"hello world","create_time":"2026-01-01T00:00:00Z"}]}`)}, forbidden: "cluster_session_id"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := &scriptedRunner{t: t, answers: test.answers}
			p := fixedProvider(r)
			response := p.dispatch(context.Background(), queryRequest(test.query, test.target, test.payload))
			if !response.OK || len(response.QueryResult) == 0 {
				t.Fatalf("response=%+v", response)
			}
			if strings.Contains(string(response.QueryResult), test.forbidden) {
				t.Fatalf("forbidden field in %s", response.QueryResult)
			}
			if strings.Contains(string(response.QueryResult), `"provider_resource_key":""`) {
				t.Fatalf("empty provider key in %s", response.QueryResult)
			}
		})
	}
}

// TestHistoryRowConvertsProviderCreateTime proves the history row reads the
// provider's own creation timestamp field.
//
// The provider emits `create_time` on every `project list_sessions --json` row.
// An earlier version of this Provider read a duplicate field named
// `create_time_raw`, which the provider has since removed. Because
// providerTimeMS returns 0 for an absent field and the result field carries
// `omitempty`, a stale field name silently zeroed `created_at_ms` with no error
// and no log line. This test pins the field name, so a future rename fails here
// instead of disappearing from the JSON output.
func TestHistoryRowConvertsProviderCreateTime(t *testing.T) {
	document := `[{"session_id":"s-old","status":"Idle","task":"work","create_time":"2026-11-15T09:12:23","modified_time_raw":"2026-11-15T09:18:37","no":1}]`
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{"project\x00list_sessions\x00--json": answer(document)}}
	response := fixedProvider(r).dispatch(context.Background(), queryRequest(queryHistoryMessages, nil, `{"limit":10}`))
	if !response.OK || len(response.QueryResult) == 0 {
		t.Fatalf("response=%+v", response)
	}
	var result historyResult
	if err := json.Unmarshal(response.QueryResult, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 1 {
		t.Fatalf("rows=%+v", result.Rows)
	}
	expected := time.Date(2026, 11, 15, 9, 12, 23, 0, time.Local).UnixMilli()
	if result.Rows[0].CreatedAtMS != expected {
		t.Fatalf("created_at_ms=%d, want %d", result.Rows[0].CreatedAtMS, expected)
	}
	if result.Rows[0].ModifiedAtMS == 0 {
		t.Fatalf("modified_at_ms was not converted: %+v", result.Rows[0])
	}
}

func TestReadOutputPreservesAndAppliesBounds(t *testing.T) {
	session := sessionTarget(t)
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		"workspace\x00list\x00--json\x00--local":                         answer(`{"items":[{"session_id":"s-1","filename":"row","pid":77}]}`),
		"runtime\x00logs\x00-s\x00s-1\x00-p\x0077\x00-n\x0020\x00--json": answer(`{"ok":true,"response":{"lines":["abcdef"],"truncated":false,"scan_limited":false}}`),
	}}
	p := fixedProvider(r)
	request := validRequest(functionReadOutput)
	request.Target = session
	request.Payload = json.RawMessage(`{"max_bytes":4,"max_lines":0}`)
	response := p.dispatch(context.Background(), request)
	if !response.OK || response.Output == nil {
		t.Fatalf("response=%+v", response)
	}
	if response.Output.Content != "abcd" || !response.Output.Truncated || response.Output.Complete {
		t.Fatalf("output=%+v", response.Output)
	}
}

func TestReadFunctionsFailClosedOnInvalidPayloadAndProviderFailure(t *testing.T) {
	p := fixedProvider(&scriptedRunner{t: t, answers: map[string][]runnerAnswer{}})
	response := p.dispatch(context.Background(), queryRequest(queryLaunchOptions, nil, `{"cluster_id":"bad"}`))
	if response.OK || response.Error == nil || response.Error.Code != "invalid_request" {
		t.Fatalf("response=%+v", response)
	}
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{"workspace\x00list\x00--json\x00--local\x00--include-runtime": {{stderr: "broken", err: errors.New("exit 1")}}}}
	response = fixedProvider(r).dispatch(context.Background(), validRequest(functionDiscover))
	if response.OK || response.Error == nil || !strings.Contains(response.Error.Message, "broken") {
		t.Fatalf("response=%+v", response)
	}
}

func TestProviderSessionKeyIsStableAcrossPIDChangesAndDistinctForSiblingRows(t *testing.T) {
	first, err := providerSessionKey(workspaceItem{SessionID: "shared", ProviderRowKey: "manager.stdout", PID: 10})
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := providerSessionKey(workspaceItem{SessionID: "shared", ProviderRowKey: "manager.stdout", PID: 999})
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := providerSessionKey(workspaceItem{SessionID: "shared", ProviderRowKey: "task.stdout", PID: 10, IsTask: true})
	if err != nil {
		t.Fatal(err)
	}
	if first != restarted {
		t.Fatalf("key changed across PID restart: %q != %q", first, restarted)
	}
	if first == sibling {
		t.Fatalf("sibling rows share key %q", first)
	}
	if len(first) > maxProviderKeyLength {
		t.Fatalf("key length=%d", len(first))
	}
}

// A row without a filename is no longer a rejection: it is skipped and the cycle
// is marked incomplete, which TestDiscoverSkipsAnUnmappableRow asserts. A
// duplicate provider key stays a hard error, because two rows claiming one
// identity cannot be represented at all.
func TestReadContractsRejectDuplicateProviderKeys(t *testing.T) {
	tests := []struct {
		name, function, document string
		request                  request
		call                     string
	}{
		{name: "discover duplicate row", function: functionDiscover, document: `{"items":[{"session_id":"s","filename":"row"},{"session_id":"s","filename":"row"}]}`, request: validRequest(functionDiscover), call: "workspace\x00list\x00--json\x00--local\x00--include-runtime"},
		{name: "history missing session", function: functionQuery, document: `[{"status":"Idle"}]`, request: queryRequest(queryHistoryMessages, nil, `{"limit":0}`), call: "project\x00list_sessions\x00--json"},
		{name: "history duplicate session", function: functionQuery, document: `[{"session_id":"s"},{"session_id":"s"}]`, request: queryRequest(queryHistoryMessages, nil, `{"limit":0}`), call: "project\x00list_sessions\x00--json"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{test.call: answer(test.document)}}
			got := fixedProvider(r).dispatch(context.Background(), test.request)
			if got.OK || got.Error == nil {
				t.Fatalf("response=%+v", got)
			}
		})
	}
}

func TestBusinessCLIJSONRejectsExtraDocument(t *testing.T) {
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{"workspace\x00list\x00--json\x00--local\x00--include-runtime": answer(`{"items":[]} {}`)}}
	got := fixedProvider(r).dispatch(context.Background(), validRequest(functionDiscover))
	if got.OK || got.Error == nil || !strings.Contains(got.Error.Message, "extra JSON document") {
		t.Fatalf("response=%+v", got)
	}
}

func TestTypedQueriesRejectWrongVersionKindAndUnknownField(t *testing.T) {
	wrongVersion := queryRequest(queryLaunchOptions, nil, `{}`)
	wrongVersion.Query.Version = "v2"
	wrongKind := queryRequest(queryModelCatalog, &target{ResourceKind: resourceModelProfile, ProviderResourceKey: "x"}, `{}`)
	unknown := queryRequest(queryHistoryMessages, nil, `{"limit":0,"extra":true}`)
	for name, request := range map[string]request{"version": wrongVersion, "kind": wrongKind, "unknown": unknown} {
		t.Run(name, func(t *testing.T) {
			got := fixedProvider(&scriptedRunner{t: t, answers: map[string][]runnerAnswer{}}).dispatch(context.Background(), request)
			if got.OK || got.Error == nil || got.Error.Code != "invalid_request" {
				t.Fatalf("response=%+v", got)
			}
		})
	}
}

func TestRuntimeLogArgsPreserveExactProviderSelectors(t *testing.T) {
	got := runtimeLogArgs(providerSessionTarget{SessionID: "s", PID: 4, IsTask: true}, 7, false)
	want := []string{"runtime", "logs", "-s", "s", "-p", "4", "--is-task", "-n", "7", "--json"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args=%v", got)
	}
}

// TestReadOutputRejectsOutOfContractBounds proves the Provider fails closed even
// when a caller bypasses the Endpoint clamps.
func TestReadOutputRejectsOutOfContractBounds(t *testing.T) {
	for name, payload := range map[string]string{
		"bytes": `{"max_bytes":1048577,"max_lines":20}`,
		"lines": `{"max_bytes":4096,"max_lines":10001}`,
	} {
		t.Run(name, func(t *testing.T) {
			request := validRequest(functionReadOutput)
			request.Target = sessionTarget(t)
			request.Payload = json.RawMessage(payload)
			got := fixedProvider(&scriptedRunner{t: t, answers: map[string][]runnerAnswer{}}).dispatch(context.Background(), request)
			if got.OK || got.Error == nil || got.Error.Code != "invalid_request" {
				t.Fatalf("response=%+v", got)
			}
		})
	}
}

// TestReadResultsEncodeEmptyCollectionsAsArrays pins the typed query and
// discovery contracts: an empty successful result is [] rather than null.
func TestReadResultsEncodeEmptyCollectionsAsArrays(t *testing.T) {
	tests := []struct {
		name     string
		request  request
		answers  map[string][]runnerAnswer
		required string
	}{
		{name: "discovery", request: validRequest(functionDiscover), answers: map[string][]runnerAnswer{"workspace\x00list\x00--json\x00--local\x00--include-runtime": answer(`{"items":[],"total":0}`)}, required: `"observations":[]`},
		{name: "project", request: queryRequest(queryProjectCatalog, nil, `{}`), answers: map[string][]runnerAnswer{"project\x00list\x00--json": answer(`[]`)}, required: `"projects":[]`},
		{name: "history", request: queryRequest(queryHistoryMessages, nil, `{"limit":0}`), answers: map[string][]runnerAnswer{"project\x00list_sessions\x00--json": answer(`[]`)}, required: `"rows":[]`},
		{name: "model registry", request: queryRequest(queryModelRegistry, nil, `{}`), answers: map[string][]runnerAnswer{"models\x00list\x00--json": answer(`[]`), "models\x00current\x00--json": answer(`{"source":"inherited","model_id":null}`)}, required: `"entries":[]`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := fixedProvider(&scriptedRunner{t: t, answers: test.answers}).dispatch(context.Background(), test.request)
			if !got.OK {
				t.Fatalf("response=%+v", got)
			}
			document, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(document), test.required) {
				t.Fatalf("document=%s, missing %s", document, test.required)
			}
		})
	}
}

// TestMessageHelpersPreserveProviderPresentationSemantics proves the standalone
// Provider keeps the old adapter's stored-body counts and step-record rendering.
//
// The body is asserted as the text it holds, not as a JSON string. The provider
// stores `raw_text` as a JSON string, so marshalling it would print a quoted body
// with every real newline escaped as \n, which collapses a multi-line answer onto
// one line. That was the reported defect, so this assertion states the readable
// form and would fail if the quoting came back.
func TestMessageHelpersPreserveProviderPresentationSemantics(t *testing.T) {
	stored := `{"raw_text":"hello","step_name":"task"}`
	if got := unwrapContent(stored); got != "topsailai.task\nhello" {
		t.Fatalf("unwrapped=%q", got)
	}
	if got := tokenCount("hello world"); got <= 0 {
		t.Fatalf("token count=%d", got)
	}
}

// TestUnwrapContentKeepsStepBodyLineStructure proves a multi-line step body keeps
// its real line breaks.
//
// The fixture carries three real newlines, because a single-line fixture cannot
// express the failure mode: a quoted dump of one line is still one line, so the
// assertion would pass while the defect was present. The escaped form is also
// rejected explicitly, so a body that is quoted again fails with a message naming
// the cause instead of only reporting a mismatch.
func TestUnwrapContentKeepsStepBodyLineStructure(t *testing.T) {
	stored := `{"raw_text":"first line\nsecond line\n\nfourth line","step_name":"final_answer"}`
	got := unwrapContent(stored)
	want := "topsailai.final_answer\nfirst line\nsecond line\n\nfourth line"
	if got != want {
		t.Fatalf("unwrapped=%q, want %q", got, want)
	}
	if strings.Contains(got, `\n`) {
		t.Fatalf("unwrapped body still carries an escaped newline: %q", got)
	}
	if strings.HasPrefix(got, "topsailai.final_answer\n\"") {
		t.Fatalf("unwrapped body is still a quoted JSON string: %q", got)
	}
}

// TestUnwrapContentKeepsNonStringStepBody proves a step body that is not a string
// keeps a faithful representation.
//
// Only a string has a plain-text form to prefer, so a structured body must keep
// the JSON form rather than being flattened by fmt.Sprint, which would print a map
// in Go syntax and lose the field names a reader needs.
func TestUnwrapContentKeepsNonStringStepBody(t *testing.T) {
	stored := `{"raw_text":{"kind":"note","count":2},"step_name":"observation"}`
	got := unwrapContent(stored)
	want := `topsailai.observation` + "\n" + `{"count":2,"kind":"note"}`
	if got != want {
		t.Fatalf("unwrapped=%q, want %q", got, want)
	}
}

// TestUnwrapContentKeepsExtraStepFields proves a record with fields beyond the step
// name and body still shows them.
//
// The extra fields are dumped as JSON, so this also proves the string body change
// did not disturb the remaining record.
func TestUnwrapContentKeepsExtraStepFields(t *testing.T) {
	stored := `{"raw_text":"body text","step_name":"task","tool":"read_file"}`
	got := unwrapContent(stored)
	want := "topsailai.task\nbody text\n" + `{"tool":"read_file"}`
	if got != want {
		t.Fatalf("unwrapped=%q, want %q", got, want)
	}
}

// TestProviderDocumentsContainNoClusterIdentityField checks all prohibited
// Cluster identity spellings rather than one query-specific example.
func TestProviderDocumentsContainNoClusterIdentityField(t *testing.T) {
	forbidden := []string{"launch_profile_id", "resource_id", "model_profile_id", "cluster_session_id", "command_id"}
	document := `{"items":[{"session_id":"s-1","filename":"row","pid":42,"process_generation":7}],"total":1}`
	got := fixedProvider(&scriptedRunner{t: t, answers: withLLMStats(map[string][]runnerAnswer{"workspace\x00list\x00--json\x00--local\x00--include-runtime": answer(document)}, "s-1", 42, false)}).dispatch(context.Background(), validRequest(functionDiscover))
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range forbidden {
		if strings.Contains(string(encoded), `"`+field+`"`) {
			t.Fatalf("forbidden field %q in %s", field, encoded)
		}
	}
}

// TestReadPayloadsRejectNull pins the Unit 1Q rule that null is never an
// alternative spelling for a typed request object.
func TestReadPayloadsRejectNull(t *testing.T) {
	tests := []request{
		queryRequest(queryLaunchOptions, nil, `null`),
		queryRequest(queryHistoryMessages, nil, `null`),
		queryRequest(queryModelCatalog, sessionTarget(t), `null`),
		queryRequest(querySessionMessages, &target{ResourceKind: resourceSession, ProviderResourceKey: "s-1"}, `null`),
	}
	output := validRequest(functionReadOutput)
	output.Target = sessionTarget(t)
	output.Payload = json.RawMessage(`null`)
	tests = append(tests, output)
	for _, request := range tests {
		t.Run(request.Function+request.QueryName(), func(t *testing.T) {
			got := fixedProvider(&scriptedRunner{t: t, answers: map[string][]runnerAnswer{}}).dispatch(context.Background(), request)
			if got.OK || got.Error == nil || got.Error.Code != "invalid_request" {
				t.Fatalf("response=%+v", got)
			}
		})
	}
}

func (r request) QueryName() string {
	if r.Query == nil {
		return ""
	}
	return r.Query.Name
}

// TestSessionMetricsReadsRuntimeDocument proves the counts come from the runtime
// record the provider already collects, not from a per-row control call.
//
// The scripted runner fails on any unexpected argv, so this test also pins the
// spelling: an implementation that still asked for `agent.tokens` would not match
// the recorded key and would fail here instead of at runtime. The session selector
// is part of the pinned argv because collection runs after that filter, and a
// missing selector would make one row's read probe every row.
func TestSessionMetricsReadsRuntimeDocument(t *testing.T) {
	document := `{"items":[{"session_id":"s-1","filename":"s-1.42.session.stdout","is_task":false,` +
		`"runtime":{"state":"ok","error_code":"","pid":42,"data":{"ok":true,` +
		`"agent2llm":{"messages":68},"user2agent":{"messages":2}}}}],"total":1}`
	key := "workspace\x00list\x00--json\x00--local\x00-s\x00s-1\x00--include-runtime"
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{key: answer(document)}}
	response := fixedProvider(r).dispatch(context.Background(), queryRequest(
		querySessionMetrics, &target{ResourceKind: resourceSession, ProviderResourceKey: "s-1"}, `{}`))
	if !response.OK || len(response.QueryResult) == 0 {
		t.Fatalf("response=%+v", response)
	}
	var result metricsResult
	if err := json.Unmarshal(response.QueryResult, &result); err != nil {
		t.Fatal(err)
	}
	// The human listed user2agent first, so inbound is the operator side and
	// outbound is the model side. The provider's own text output prints
	// Agent2LLM first, which must not decide the Cluster's order.
	if result.Messages.Inbound != 2 || result.Messages.Outbound != 68 {
		t.Fatalf("messages=%+v, want inbound=2 outbound=68", result.Messages)
	}
	if result.ProviderSessionID != "s-1" {
		t.Fatalf("provider_session_id=%q", result.ProviderSessionID)
	}
}

// TestSessionMetricsMapsUnknownSessionToNotFound proves a session the provider
// does not list is reported as a missing session rather than as a provider fault.
//
// The provider answers an unknown selector with an empty document rather than an
// error, so absence from the document is the only evidence available. It must map
// onto the registry's own code so a caller sees one answer for one condition.
func TestSessionMetricsMapsUnknownSessionToNotFound(t *testing.T) {
	key := "workspace\x00list\x00--json\x00--local\x00-s\x00s-1\x00--include-runtime"
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		key: answer(`{"items":[],"total":0}`)}}
	response := fixedProvider(r).dispatch(context.Background(), queryRequest(
		querySessionMetrics, &target{ResourceKind: resourceSession, ProviderResourceKey: "s-1"}, `{}`))
	if response.OK || response.Error == nil {
		t.Fatalf("response=%+v", response)
	}
	if response.Error.Code != providerSessionNotFoundCode {
		t.Fatalf("code=%q, want %q", response.Error.Code, providerSessionNotFoundCode)
	}
}

// TestSessionMetricsRejectsUnmeasuredRuntime proves a row whose process did not
// answer is a provider failure, never a zero count.
//
// A rejected or unavailable runtime record carries no data, and reporting it as
// zero would claim the session holds no messages. That is a different statement
// from "nobody measured this session", and only the second one is true here.
func TestSessionMetricsRejectsUnmeasuredRuntime(t *testing.T) {
	cases := map[string]string{
		"rejected":    `{"state":"rejected","error_code":"control_rejected","pid":42,"data":null}`,
		"unavailable": `{"state":"unavailable","error_code":"endpoint_missing","pid":42,"data":null}`,
		"absent":      `null`,
		"no agent":    `{"state":"ok","error_code":"","pid":42,"data":{"ok":false}}`,
	}
	for name, runtime := range cases {
		t.Run(name, func(t *testing.T) {
			document := `{"items":[{"session_id":"s-1","filename":"s-1.42.session.stdout",` +
				`"is_task":false,"runtime":` + runtime + `}],"total":1}`
			key := "workspace\x00list\x00--json\x00--local\x00-s\x00s-1\x00--include-runtime"
			r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{key: answer(document)}}
			response := fixedProvider(r).dispatch(context.Background(), queryRequest(
				querySessionMetrics, &target{ResourceKind: resourceSession, ProviderResourceKey: "s-1"}, `{}`))
			if response.OK || response.Error == nil {
				t.Fatalf("response=%+v, want a provider failure", response)
			}
			if response.Error.Code == providerSessionNotFoundCode {
				t.Fatalf("an unmeasured session must not be reported as missing")
			}
		})
	}
}

// TestSessionMetricsRejectsNonOKStateWithData proves a non-ok state is refused
// even when the record still carries a payload.
//
// The provider reports an instruction that answered with its own failure as
// `state=unavailable` while keeping the raw payload for diagnosis
// (workspace_runtime.py:126-127). That payload has `ok=false`, so a reader that
// checked only the payload would report "no active agent" for a session whose
// process answered perfectly well. The state is the authority, and this test
// pins the message so the two failures cannot collapse into one.
func TestSessionMetricsRejectsNonOKStateWithData(t *testing.T) {
	document := `{"items":[{"session_id":"s-1","filename":"s-1.42.session.stdout",` +
		`"is_task":false,"runtime":{"state":"unavailable","error_code":"no_data","pid":42,` +
		`"data":{"ok":false,"error":"no_data"}}}],"total":1}`
	key := "workspace\x00list\x00--json\x00--local\x00-s\x00s-1\x00--include-runtime"
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{key: answer(document)}}
	response := fixedProvider(r).dispatch(context.Background(), queryRequest(
		querySessionMetrics, &target{ResourceKind: resourceSession, ProviderResourceKey: "s-1"}, `{}`))
	if response.OK || response.Error == nil {
		t.Fatalf("response=%+v, want a provider failure", response)
	}
	// The intent of this test is that the state is the authority, so a non-ok state
	// must not be reported as the agent failure. It previously pinned the exact
	// generic sentence, which locked in the defect that sentence carried: it was true
	// of every non-ok state and therefore named none of them. The assertion now
	// checks the intent instead of the wording, and additionally requires the
	// provider's own reason, so a future change cannot quietly drop it again.
	if strings.Contains(response.Error.Message, "no active agent") {
		t.Fatalf("message=%q reports the agent failure for a row whose process answered", response.Error.Message)
	}
	if !strings.Contains(response.Error.Message, "no_data") {
		t.Fatalf("message=%q does not name the provider's reason, so the two failures can collapse into one",
			response.Error.Message)
	}
}

// TestSessionMetricsPrefersSessionRowOverTaskRow proves a task row never shadows
// the session row that actually owns the control channel.
//
// A session and its task children share one session identifier, but a task row is
// a child process log whose runtime record is reported as unsupported. Selecting
// it would report "no runtime data" for a session that answered perfectly well.
func TestSessionMetricsPrefersSessionRowOverTaskRow(t *testing.T) {
	document := `{"items":[` +
		`{"session_id":"s-1","filename":"s-1.42.task.stdout","is_task":true,` +
		`"runtime":{"state":"unavailable","error_code":"unsupported_row","pid":42,"data":null}},` +
		`{"session_id":"s-1","filename":"s-1.42.session.stdout","is_task":false,` +
		`"runtime":{"state":"ok","error_code":"","pid":42,"data":{"ok":true,` +
		`"agent2llm":{"messages":7},"user2agent":{"messages":3}}}}],"total":2}`
	key := "workspace\x00list\x00--json\x00--local\x00-s\x00s-1\x00--include-runtime"
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{key: answer(document)}}
	response := fixedProvider(r).dispatch(context.Background(), queryRequest(
		querySessionMetrics, &target{ResourceKind: resourceSession, ProviderResourceKey: "s-1"}, `{}`))
	if !response.OK || len(response.QueryResult) == 0 {
		t.Fatalf("response=%+v", response)
	}
	var result metricsResult
	if err := json.Unmarshal(response.QueryResult, &result); err != nil {
		t.Fatal(err)
	}
	if result.Messages.Inbound != 3 || result.Messages.Outbound != 7 {
		t.Fatalf("messages=%+v, want inbound=3 outbound=7", result.Messages)
	}
}

// TestSessionMetricsBatchReadsEverySessionInOneCall proves a set read costs one
// provider call regardless of how many sessions are asked about.
//
// The scripted runner fails on any unexpected argv and records every call, so the
// call count is the assertion. A per-session implementation would issue one call
// per session and fail here, which is the whole point of the batch: the provider's
// cost is a fixed task-directory scan, so paying it once per set instead of once
// per session is the only real saving.
//
// The argv is pinned without `-s` on purpose. The selector filters returned rows
// but does not avoid the scan (measured 652 ms for one row against 681 ms for all
// rows), so passing it would add argv length without saving work.
func TestSessionMetricsBatchReadsEverySessionInOneCall(t *testing.T) {
	document := `{"items":[` +
		`{"session_id":"s-1","filename":"s-1.42.session.stdout","is_task":false,` +
		`"runtime":{"state":"ok","error_code":"","pid":42,"data":{"ok":true,` +
		`"agent2llm":{"messages":68},"user2agent":{"messages":2}}}},` +
		`{"session_id":"s-2","filename":"s-2.43.session.stdout","is_task":false,` +
		`"runtime":{"state":"ok","error_code":"","pid":43,"data":{"ok":true,` +
		`"agent2llm":{"messages":7},"user2agent":{"messages":3}}}}],"total":2}`
	key := "workspace\x00list\x00--json\x00--local\x00--include-runtime"
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{key: answer(document)}}
	response := fixedProvider(r).dispatch(context.Background(), queryRequest(
		querySessionMetricsBatch, nil, `{"provider_session_ids":["s-1","s-2"]}`))
	if !response.OK || len(response.QueryResult) == 0 {
		t.Fatalf("response=%+v", response)
	}
	if len(r.calls) != 1 {
		t.Fatalf("provider calls=%d, want exactly 1 for a set read", len(r.calls))
	}
	var result metricsBatchResult
	if err := json.Unmarshal(response.QueryResult, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Results) != 2 {
		t.Fatalf("results=%d, want 2", len(result.Results))
	}
	// The human listed user2agent first, so inbound is the operator side and
	// outbound is the model side, exactly as the single-session read maps them.
	bySession := map[string]messageCountsFact{}
	for _, member := range result.Results {
		bySession[member.ProviderSessionID] = member.Messages
	}
	if got := bySession["s-1"]; got.Inbound != 2 || got.Outbound != 68 {
		t.Fatalf("s-1 messages=%+v, want inbound=2 outbound=68", got)
	}
	if got := bySession["s-2"]; got.Inbound != 3 || got.Outbound != 7 {
		t.Fatalf("s-2 messages=%+v, want inbound=3 outbound=7", got)
	}
	if result.ObservedAtMS != 1700000000123 {
		t.Fatalf("observed_at_ms=%d", result.ObservedAtMS)
	}
}

// TestSessionMetricsBatchOmitsUnmeasuredSessions proves an unmeasurable member is
// absent from the result rather than present with a zero count.
//
// A zero is a measured zero. A session whose process never answered has not been
// measured, so filling it with zeros would state a fact the provider never
// observed. Absence is the contract's way of saying "not answered", and this test
// pins that the two outcomes stay distinguishable while the measurable neighbours
// are still reported.
func TestSessionMetricsBatchOmitsUnmeasuredSessions(t *testing.T) {
	document := `{"items":[` +
		`{"session_id":"s-1","filename":"s-1.42.session.stdout","is_task":false,` +
		`"runtime":{"state":"ok","error_code":"","pid":42,"data":{"ok":true,` +
		`"agent2llm":{"messages":68},"user2agent":{"messages":2}}}},` +
		`{"session_id":"s-2","filename":"s-2.43.session.stdout","is_task":false,` +
		`"runtime":{"state":"rejected","error_code":"control_rejected","pid":43,"data":null}}],"total":2}`
	key := "workspace\x00list\x00--json\x00--local\x00--include-runtime"
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{key: answer(document)}}
	response := fixedProvider(r).dispatch(context.Background(), queryRequest(
		querySessionMetricsBatch, nil, `{"provider_session_ids":["s-1","s-2","s-3"]}`))
	if !response.OK || len(response.QueryResult) == 0 {
		t.Fatalf("response=%+v", response)
	}
	var result metricsBatchResult
	if err := json.Unmarshal(response.QueryResult, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Results) != 1 {
		t.Fatalf("results=%+v, want only the measurable session", result.Results)
	}
	if result.Results[0].ProviderSessionID != "s-1" {
		t.Fatalf("reported session=%q, want s-1", result.Results[0].ProviderSessionID)
	}
}

// TestSessionMetricsBatchRejectsTarget proves the set read refuses a target.
//
// A target names one resource and this request names many, so accepting both
// would leave the provider deciding which one wins. The refusal keeps one
// addressing form per request, exactly as launch.options refuses a target.
func TestSessionMetricsBatchRejectsTarget(t *testing.T) {
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{}}
	response := fixedProvider(r).dispatch(context.Background(), queryRequest(
		querySessionMetricsBatch, &target{ResourceKind: resourceSession, ProviderResourceKey: "s-1"},
		`{"provider_session_ids":["s-1"]}`))
	if response.OK || response.Error == nil {
		t.Fatalf("response=%+v, want a refusal", response)
	}
	if response.Error.Code != "invalid_request" {
		t.Fatalf("code=%q, want invalid_request", response.Error.Code)
	}
	if len(r.calls) != 0 {
		t.Fatalf("provider calls=%d, want none before the payload is accepted", len(r.calls))
	}
}

// TestSessionMetricsBatchRejectsEmptyAndOversizedSets proves the set is bounded
// before any provider process starts.
//
// The set is caller-supplied, so without a bound one request could ask about every
// session the provider has ever recorded and force an unbounded document. Both
// refusals must happen before the provider is invoked, which the call count proves.
func TestSessionMetricsBatchRejectsEmptyAndOversizedSets(t *testing.T) {
	oversized := make([]string, maxMetricsBatchSessions+1)
	for index := range oversized {
		oversized[index] = "s-" + strconv.Itoa(index)
	}
	oversizedPayload, err := json.Marshal(map[string][]string{"provider_session_ids": oversized})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"empty":     `{"provider_session_ids":[]}`,
		"oversized": string(oversizedPayload),
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{}}
			response := fixedProvider(r).dispatch(context.Background(), queryRequest(
				querySessionMetricsBatch, nil, payload))
			if response.OK || response.Error == nil {
				t.Fatalf("response=%+v, want a refusal", response)
			}
			if response.Error.Code != "invalid_request" {
				t.Fatalf("code=%q, want invalid_request", response.Error.Code)
			}
			if len(r.calls) != 0 {
				t.Fatalf("provider calls=%d, want none for a refused set", len(r.calls))
			}
		})
	}
}

// TestSessionMetricsBatchDeduplicatesRepeatedSessions proves a repeated identifier
// is reported once.
//
// The Cluster contract rejects duplicates in a result, so a provider that echoed a
// repeated request member would produce a document the Cluster refuses. Collapsing
// the repeat keeps the result valid without silently dropping a distinct session.
func TestSessionMetricsBatchDeduplicatesRepeatedSessions(t *testing.T) {
	document := `{"items":[{"session_id":"s-1","filename":"s-1.42.session.stdout","is_task":false,` +
		`"runtime":{"state":"ok","error_code":"","pid":42,"data":{"ok":true,` +
		`"agent2llm":{"messages":68},"user2agent":{"messages":2}}}}],"total":1}`
	key := "workspace\x00list\x00--json\x00--local\x00--include-runtime"
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{key: answer(document)}}
	response := fixedProvider(r).dispatch(context.Background(), queryRequest(
		querySessionMetricsBatch, nil, `{"provider_session_ids":["s-1","s-1"]}`))
	if !response.OK || len(response.QueryResult) == 0 {
		t.Fatalf("response=%+v", response)
	}
	var result metricsBatchResult
	if err := json.Unmarshal(response.QueryResult, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Results) != 1 {
		t.Fatalf("results=%+v, want one member for a repeated identifier", result.Results)
	}
}

// TestSessionDetailForwardsProviderDocumentsVerbatim proves both detail seams
// carry the provider's own documents unchanged.
//
// The Cluster deliberately does not model either document: they are provider
// detail and they change when the provider changes. Forwarding them keeps the
// surface honest, so this test compares whole strings rather than selected
// fields. A Cluster type built from the provider's fields would pass a
// field-level check while silently dropping every field it did not model, which
// is why the runtime fixture carries `model` and `tokens`, two fields
// workspaceRuntime does not declare.
func TestSessionDetailForwardsProviderDocumentsVerbatim(t *testing.T) {
	record := `{"session_id":"s-1","session_name":"demo","task":"work","status":"Idle","` +
		`project_workspace":"/work/demo","create_time":"2026-11-15T09:12:23","total_tokens":1234}`
	envelope := `{"state":"ok","error_code":"","pid":42,"model":"claude-sonnet",` +
		`"data":{"ok":true,"agent2llm":{"messages":7},"user2agent":{"messages":3},` +
		`"tokens":{"input":1200}}}`
	inventory := `{"items":[{"session_id":"s-1","filename":"s-1.session.stdout","is_task":false,` +
		`"pid":42,"runtime":` + envelope + `}],"total":1}`
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		"session\x00info\x00s-1\x00--json":                                         answer(record),
		"workspace\x00list\x00--json\x00--local\x00-s\x00s-1\x00--include-runtime": answer(inventory),
	}}
	response := fixedProvider(r).dispatch(context.Background(), queryRequest(
		querySessionDetail, &target{ResourceKind: resourceSession, ProviderResourceKey: "s-1"}, `{}`))
	if !response.OK || len(response.QueryResult) == 0 {
		t.Fatalf("response=%+v", response)
	}
	var result detailResult
	if err := json.Unmarshal(response.QueryResult, &result); err != nil {
		t.Fatal(err)
	}
	if result.ProviderMetadata != record {
		t.Fatalf("provider_metadata=%q, want the provider record verbatim", result.ProviderMetadata)
	}
	if result.ProviderRuntime != envelope {
		t.Fatalf("provider_runtime=%q, want the provider envelope verbatim", result.ProviderRuntime)
	}
}

// TestSessionDetailReportsNoRuntimeForAnUnobservableRow proves a session this
// host cannot see is described without a runtime record.
//
// The metadata read omits --local so a session recorded on another host is still
// described, while the runtime read is host-scoped. A row absent from the local
// read therefore has no runtime envelope here. That is an unobservable row, not a
// provider failure, so the seam stays empty and the surface reports it as not
// reported instead of inventing an empty observation.
func TestSessionDetailReportsNoRuntimeForAnUnobservableRow(t *testing.T) {
	record := `{"session_id":"s-1","session_name":"demo","status":"Idle"}`
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		"session\x00info\x00s-1\x00--json":                                         answer(record),
		"workspace\x00list\x00--json\x00--local\x00-s\x00s-1\x00--include-runtime": answer(`{"items":[],"total":0}`),
	}}
	response := fixedProvider(r).dispatch(context.Background(), queryRequest(
		querySessionDetail, &target{ResourceKind: resourceSession, ProviderResourceKey: "s-1"}, `{}`))
	if !response.OK || len(response.QueryResult) == 0 {
		t.Fatalf("response=%+v", response)
	}
	var result detailResult
	if err := json.Unmarshal(response.QueryResult, &result); err != nil {
		t.Fatal(err)
	}
	if result.ProviderMetadata != record {
		t.Fatalf("provider_metadata=%q, want the provider record verbatim", result.ProviderMetadata)
	}
	if result.ProviderRuntime != "" {
		t.Fatalf("provider_runtime=%q, want empty for a row this host cannot observe", result.ProviderRuntime)
	}
}

// TestSessionDetailReportsMissingSessionFromStdout proves the not-found document
// is read before the exit status.
//
// The provider prints `{"error_code":"session_not_found"}` on stdout and exits
// non-zero. Reading the exit status first would report a missing session as a
// provider failure, which sends the operator to the wrong problem: the session
// does not exist, and nothing about the provider is broken.
func TestSessionDetailReportsMissingSessionFromStdout(t *testing.T) {
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		"session\x00info\x00s-1\x00--json": {{stdout: `{"error_code":"session_not_found"}`, err: errors.New("exit status 1")}}}}
	response := fixedProvider(r).dispatch(context.Background(), queryRequest(
		querySessionDetail, &target{ResourceKind: resourceSession, ProviderResourceKey: "s-1"}, `{}`))
	if response.OK || response.Error == nil {
		t.Fatalf("response=%+v", response)
	}
	if response.Error.Code != providerSessionNotFoundCode {
		t.Fatalf("code=%q, want %q", response.Error.Code, providerSessionNotFoundCode)
	}
}

// TestSessionReadsRejectAnUnscopedTarget proves both new reads refuse a target
// that does not name a session.
//
// A session with no live process is absent from the inventory, so it has no
// Cluster resource ID and both reads address it by the provider's own identifier.
// An empty identifier must fail before any provider process starts, because a
// provider call with no session would either fail slowly or, worse, answer about
// whatever session the provider happens to consider current.
func TestSessionReadsRejectAnUnscopedTarget(t *testing.T) {
	for _, query := range []string{querySessionMetrics, querySessionDetail} {
		t.Run(query, func(t *testing.T) {
			r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{}}
			response := fixedProvider(r).dispatch(context.Background(), queryRequest(
				query, &target{ResourceKind: resourceSession, ProviderResourceKey: "  "}, `{}`))
			if response.OK || response.Error == nil {
				t.Fatalf("response=%+v", response)
			}
			if response.Error.Code != "invalid_request" {
				t.Fatalf("code=%q, want invalid_request", response.Error.Code)
			}
			if len(r.calls) != 0 {
				t.Fatalf("provider was invoked with an unscoped target: %v", r.calls)
			}
		})
	}
}

// TestSplitRuntimeMemberPreservesEveryOtherMember proves the split keeps each
// member's bytes and the provider's own key order.
//
// The metadata seam is the provider's document minus one member, so a field this
// provider does not model must still reach the operator unchanged. Rebuilding the
// object from a decoded map would reorder keys and re-encode numbers, which is a
// content change the Cluster is not allowed to make.
func TestSplitRuntimeMemberPreservesEveryOtherMember(t *testing.T) {
	document := `{"session_id":"s-1","pid":77,"total_tokens":1234,` +
		`"runtime":{"state":"ok","pid":77},` +
		`"metafile":{"pid":77,"status":"running"},"ratio":0.5}`
	metadata, runtime, err := splitRuntimeMember([]byte(document))
	if err != nil {
		t.Fatal(err)
	}
	wantMetadata := `{"session_id":"s-1","pid":77,"total_tokens":1234,` +
		`"metafile":{"pid":77,"status":"running"},"ratio":0.5}`
	if string(metadata) != wantMetadata {
		t.Fatalf("metadata=%s, want every other member in the provider's order", metadata)
	}
	if string(runtime) != `{"state":"ok","pid":77}` {
		t.Fatalf("runtime=%s, want the runtime member verbatim", runtime)
	}
}

// TestSplitRuntimeMemberReportsNoRuntimeMemberAsEmpty proves a document without a
// runtime member is the provider reporting no observation, not a lost field.
//
// Returning the whole document as metadata with an empty runtime seam keeps the
// distinction the surface needs: an absent observation is reported as not
// reported, while a document that lost a member would be indistinguishable from a
// provider that never published one.
func TestSplitRuntimeMemberReportsNoRuntimeMemberAsEmpty(t *testing.T) {
	document := `{"session_id":"s-1","pid":77,"status":"running"}`
	metadata, runtime, err := splitRuntimeMember([]byte(document))
	if err != nil {
		t.Fatal(err)
	}
	if string(metadata) != document {
		t.Fatalf("metadata=%s, want the whole document", metadata)
	}
	if len(runtime) != 0 {
		t.Fatalf("runtime=%s, want empty when the provider published no runtime member", runtime)
	}
}

// TestSplitRuntimeMemberRejectsANonObjectDocument proves the split fails closed on
// a document it cannot separate.
//
// A JSON array or scalar has no members to divide, so accepting it would put the
// whole document in one seam and leave the other empty while claiming the split
// succeeded. The operator would then read a partial answer as a complete one.
func TestSplitRuntimeMemberRejectsANonObjectDocument(t *testing.T) {
	for _, document := range []string{`[{"runtime":{}}]`, `"text"`, `42`} {
		t.Run(document, func(t *testing.T) {
			if _, _, err := splitRuntimeMember([]byte(document)); err == nil {
				t.Fatalf("splitRuntimeMember(%s) accepted a document with no members", document)
			}
		})
	}
}

// TestDetailFromRuntimeInfoReportsMissingSessionFromStdout proves the single-call
// path also reads the not-found document before the exit status.
//
// `runtime info` prints its own not-found document on stdout and exits non-zero,
// exactly as `session info` does. Classifying the exit status first would report a
// missing session as a provider failure on the path that now serves every exact
// target, which is the path an operator reaches most often.
func TestDetailFromRuntimeInfoReportsMissingSessionFromStdout(t *testing.T) {
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		"runtime\x00info\x00-s\x00s-1\x00-p\x0077": {{stdout: `{"error_code":"session_not_found"}`, err: errors.New("exit status 1")}}}}
	target := &target{ResourceKind: resourceSession, ProviderResourceKey: "s-1"}
	slot, err := encodeProviderTarget(providerSessionTarget{SessionID: "s-1", ProviderRowKey: "row", PID: 77})
	if err != nil {
		t.Fatal(err)
	}
	target.ProviderTarget = slot
	response := fixedProvider(r).dispatch(context.Background(), queryRequest(querySessionDetail, target, `{}`))
	if response.OK || response.Error == nil {
		t.Fatalf("response=%+v", response)
	}
	if response.Error.Code != providerSessionNotFoundCode {
		t.Fatalf("code=%q, want %q", response.Error.Code, providerSessionNotFoundCode)
	}
	if len(r.calls) != 1 {
		t.Fatalf("calls=%v, want one runtime info call", r.calls)
	}
}
