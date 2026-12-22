package tui

import (
	"strings"
	"testing"
	"time"

	"topsailai_agent_cluster/internal/protocol"
)

// runningLLMRow builds one running session row with a measured LLM activity.
func runningLLMRow(id string, rpm int, p95MS int64) SessionRow {
	return SessionRow{EndpointID: "e", EndpointLabel: "host-1", ProviderSessionID: id,
		State: protocol.SessionStateRunning, CollectionStatus: protocol.CollectionSucceeded,
		LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(rpm), RequestP95MS: int64Ptr(p95MS), ObservedAtMS: 1}}
}

// TestLLMSummaryLineAggregatesRunningRateAndP95 proves the summary line printed
// below the table sums the running request rates and reports the running p95
// values' arithmetic mean with their maximum and minimum, so the spread of the
// individual sessions stays visible. Only the display rounds to whole seconds.
//
// A row that measured neither component contributes nothing, a row that is not
// running contributes nothing at all, and a component no running row measured is
// omitted rather than rendered as zero.
func TestLLMSummaryLineAggregatesRunningRateAndP95(t *testing.T) {
	rows := []SessionRow{
		runningLLMRow("s1", 3, 18200),
		runningLLMRow("s2", 10, 37000),
		{EndpointID: "e", State: protocol.SessionStateRunning, CollectionStatus: protocol.CollectionSucceeded},
	}
	if got := summarizeLLM(rows); got.rateSum != 13 || got.rateRows != 2 || got.p95Rows != 2 ||
		got.p95MaxMS != 37000 || got.p95MinMS != 18200 {
		t.Fatalf("summarizeLLM=%+v want rateSum=13 rateRows=2 p95Rows=2 max=37000 min=18200", got)
	}
	if got, want := llmSummaryText(summarizeLLM(rows)), "LLM(rpm=13,p95avg=28s,p95max=37s,p95min=18s)"; got != want {
		t.Fatalf("llmSummaryText=%q want=%q", got, want)
	}

	for _, tc := range []struct {
		name string
		rows []SessionRow
		want string
	}{
		{name: "no measurement omits the line", rows: []SessionRow{{EndpointID: "e", State: protocol.SessionStateRunning}}, want: ""},
		{name: "rate only omits the p95", rows: []SessionRow{{EndpointID: "e", State: protocol.SessionStateRunning, LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(4), ObservedAtMS: 1}}}, want: "LLM(rpm=4)"},
		{name: "p95 only omits the rate", rows: []SessionRow{{EndpointID: "e", State: protocol.SessionStateRunning, LLMActivity: &protocol.LLMActivity{RequestP95MS: int64Ptr(500), ObservedAtMS: 1}}}, want: "LLM(p95avg=0s,p95max=0s,p95min=0s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := llmSummaryText(summarizeLLM(tc.rows)); got != tc.want {
				t.Fatalf("llmSummaryText=%q want=%q", got, tc.want)
			}
		})
	}
}

// TestLLMSummaryLineCountsOnlyRunningSessions proves a session that is not
// running never contributes: its last measured rate and p95 would describe a
// process that is no longer issuing model requests. The waiting_input and
// unknown rows below carry values that would change the summary if counted.
func TestLLMSummaryLineCountsOnlyRunningSessions(t *testing.T) {
	rows := []SessionRow{
		runningLLMRow("s1", 3, 18200),
		runningLLMRow("s2", 10, 37000),
		{EndpointID: "e", ProviderSessionID: "s3", State: protocol.SessionStateWaitingInput, CollectionStatus: protocol.CollectionSucceeded,
			LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(50), RequestP95MS: int64Ptr(90000), ObservedAtMS: 1}},
		{EndpointID: "e", ProviderSessionID: "s4", State: protocol.SessionStateUnknown, CollectionStatus: protocol.CollectionSucceeded,
			LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(7), RequestP95MS: int64Ptr(1000), ObservedAtMS: 1}},
		{EndpointID: "e", ProviderSessionID: "s5", State: protocol.SessionStateRunning, CollectionStatus: protocol.CollectionSucceeded,
			LLMActivity: nil},
	}
	if got, want := llmSummaryText(summarizeLLM(rows)), "LLM(rpm=13,p95avg=28s,p95max=37s,p95min=18s)"; got != want {
		t.Fatalf("llmSummaryText=%q want=%q", got, want)
	}
	onlyStopped := []SessionRow{{EndpointID: "e", State: protocol.SessionStateIdle, CollectionStatus: protocol.CollectionSucceeded,
		LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(9), RequestP95MS: int64Ptr(9000), ObservedAtMS: 1}}}
	if got := llmSummaryText(summarizeLLM(onlyStopped)); got != "" {
		t.Fatalf("no running row still printed a summary: %q", got)
	}
	if got := llmSummaryText(summarizeLLM([]SessionRow{{EndpointID: "e", State: "running", Unverified: true, CollectionStatus: protocol.CollectionSucceeded,
		LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(9), RequestP95MS: int64Ptr(9000), ObservedAtMS: 1}}})); got != "" {
		t.Fatalf("unverified row still printed a summary: %q", got)
	}
}

// TestLLMSummaryLineRendersBelowTheTable proves the summary reaches the rendered
// output as the line after the status summary, never in the table header, and
// that it stays absent when no running row measured it. The header row therefore
// carries the plain column name "LLM" only.
func TestLLMSummaryLineRendersBelowTheTable(t *testing.T) {
	rows := []SessionRow{
		runningLLMRow("s1", 3, 18200),
		runningLLMRow("s2", 10, 37000),
	}
	var out, errors strings.Builder
	if err := RenderTable(&out, &errors, rows, nil, TableOptions{Location: time.UTC}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if got := lines[len(lines)-1]; got != "LLM(rpm=13,p95avg=28s,p95max=37s,p95min=18s)" {
		t.Fatalf("last line=%q want the LLM summary", got)
	}
	headerLine := ""
	for _, line := range lines {
		if strings.Contains(line, "LLM") && strings.Contains(line, "SESSION_NAME") {
			headerLine = line
		}
	}
	if headerLine == "" {
		t.Fatalf("no header line found in output: %s", out.String())
	}
	if strings.Contains(headerLine, "rpm=") {
		t.Fatalf("summary leaked into the header: %q", headerLine)
	}

	plain := []SessionRow{{EndpointID: "e", State: protocol.SessionStateRunning, CollectionStatus: protocol.CollectionSucceeded}}
	out.Reset()
	if err := RenderTable(&out, &errors, plain, nil, TableOptions{Location: time.UTC}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "LLM(rpm=") {
		t.Fatalf("no measurement still printed a summary: %s", out.String())
	}
	if strings.Contains(out.String(), "\x1b[") {
		t.Fatalf("plain output contains ANSI: %q", out.String())
	}
}

// TestLLMSummaryLineColorsOnlyWhenEnabled proves the summary follows the colour
// policy: dim on colour-capable output and plain text otherwise.
func TestLLMSummaryLineColorsOnlyWhenEnabled(t *testing.T) {
	rows := []SessionRow{runningLLMRow("s1", 1, 1000)}
	var colored, plain, diagnostics strings.Builder
	if err := RenderTable(&colored, &diagnostics, rows, nil, TableOptions{Color: ColorPolicy{Enabled: true}, Full: true}); err != nil {
		t.Fatal(err)
	}
	if err := RenderTable(&plain, &diagnostics, rows, nil, TableOptions{Full: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(colored.String(), ansiDim+"LLM(rpm=1,p95avg=1s,p95max=1s,p95min=1s)"+ansiReset) {
		t.Fatalf("summary is not dim-coloured: %q", colored.String())
	}
	if !strings.Contains(plain.String(), "LLM(rpm=1,p95avg=1s,p95max=1s,p95min=1s)") || strings.Contains(plain.String(), "\x1b[") {
		t.Fatalf("plain summary is wrong: %q", plain.String())
	}
}

// TestLLMSummaryLineIsEmittedByRenderTable is the control test for the emitter
// wiring: it asserts the line comes from the RenderTable call rather than from a
// local helper that a caller could forget. Removing the writeLLMSummary call
// from RenderTable makes this test fail, which is the intended signal.
//
// The brief layout prints LLM as well, so the summary appears there too, and a
// layout that drops the LLM column (checked through layoutPrintsColumn) must
// drop the summary with it instead of describing a column the table does not
// show.
func TestLLMSummaryLineIsEmittedByRenderTable(t *testing.T) {
	rows := []SessionRow{runningLLMRow("s1", 2, 0)}
	rows[0].LLMActivity.RequestP95MS = nil

	for _, options := range []TableOptions{
		{Location: time.UTC},
		{Location: time.UTC, Brief: true},
	} {
		var out, errors strings.Builder
		if err := RenderTable(&out, &errors, rows, nil, options); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "LLM(rpm=2)") {
			t.Fatalf("RenderTable brief=%v did not emit the summary: %s", options.Brief, out.String())
		}
	}

	if !layoutPrintsColumn(TableOptions{Location: time.UTC, Brief: true}, columnLLM) {
		t.Fatal("brief layout no longer prints the LLM column, so the summary assumption changed")
	}
}
