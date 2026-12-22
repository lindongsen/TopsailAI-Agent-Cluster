package tui

import (
	"strings"
	"testing"
	"time"

	"topsailai_agent_cluster/internal/protocol"
)

// TestLLMSummaryLineAggregatesRateAndWorstP95 proves the summary line printed
// below the table sums the request rates and reports the highest p95 instead of
// an average: a p95 is a per-process quantile, so an average would describe a
// latency no session measured.
//
// A row that measured neither component contributes nothing, and a component no
// row measured is omitted rather than rendered as zero.
func TestLLMSummaryLineAggregatesRateAndWorstP95(t *testing.T) {
	rows := []SessionRow{
		{EndpointID: "e", State: "running", CollectionStatus: protocol.CollectionSucceeded,
			LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(3), RequestP95MS: int64Ptr(18200), ObservedAtMS: 1}},
		{EndpointID: "e", State: "running", CollectionStatus: protocol.CollectionSucceeded,
			LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(10), RequestP95MS: int64Ptr(37000), ObservedAtMS: 1}},
		{EndpointID: "e", State: "running", CollectionStatus: protocol.CollectionSucceeded},
	}
	if got := summarizeLLM(rows); got.rateSum != 13 || got.p95MaxMS != 37000 {
		t.Fatalf("summarizeLLM=%+v want rateSum=13 p95MaxMS=37000", got)
	}
	if got, want := llmSummaryText(summarizeLLM(rows)), "LLM(rpm=13,p95max=37.0s)"; got != want {
		t.Fatalf("llmSummaryText=%q want=%q", got, want)
	}

	for _, tc := range []struct {
		name string
		rows []SessionRow
		want string
	}{
		{name: "no measurement omits the line", rows: []SessionRow{{EndpointID: "e", State: "running"}}, want: ""},
		{name: "rate only omits the p95", rows: []SessionRow{{EndpointID: "e", LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(4), ObservedAtMS: 1}}}, want: "LLM(rpm=4)"},
		{name: "p95 only omits the rate", rows: []SessionRow{{EndpointID: "e", LLMActivity: &protocol.LLMActivity{RequestP95MS: int64Ptr(500), ObservedAtMS: 1}}}, want: "LLM(p95max=0.5s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := llmSummaryText(summarizeLLM(tc.rows)); got != tc.want {
				t.Fatalf("llmSummaryText=%q want=%q", got, tc.want)
			}
		})
	}
}

// TestLLMSummaryLineRendersBelowTheTable proves the summary reaches the rendered
// output as the line after the status summary, never in the table header, and
// that it stays absent when no row measured it. The header row therefore carries
// the plain column name "LLM" only.
func TestLLMSummaryLineRendersBelowTheTable(t *testing.T) {
	rows := []SessionRow{
		{EndpointID: "e", EndpointLabel: "host-1", ProviderSessionID: "s1", State: "running",
			CollectionStatus: protocol.CollectionSucceeded,
			LLMActivity:      &protocol.LLMActivity{RequestsPerMinute: intPtr(3), RequestP95MS: int64Ptr(18200), ObservedAtMS: 1}},
		{EndpointID: "e", EndpointLabel: "host-1", ProviderSessionID: "s2", State: "running",
			CollectionStatus: protocol.CollectionSucceeded,
			LLMActivity:      &protocol.LLMActivity{RequestsPerMinute: intPtr(10), RequestP95MS: int64Ptr(37000), ObservedAtMS: 1}},
	}
	var out, errors strings.Builder
	if err := RenderTable(&out, &errors, rows, nil, TableOptions{Location: time.UTC}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if got := lines[len(lines)-1]; got != "LLM(rpm=13,p95max=37.0s)" {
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

	plain := []SessionRow{{EndpointID: "e", State: "running", CollectionStatus: protocol.CollectionSucceeded}}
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
	rows := []SessionRow{{EndpointID: "e", State: "running", CollectionStatus: protocol.CollectionSucceeded,
		LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(1), ObservedAtMS: 1}}}
	var colored, plain, diagnostics strings.Builder
	if err := RenderTable(&colored, &diagnostics, rows, nil, TableOptions{Color: ColorPolicy{Enabled: true}, Full: true}); err != nil {
		t.Fatal(err)
	}
	if err := RenderTable(&plain, &diagnostics, rows, nil, TableOptions{Full: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(colored.String(), ansiDim+"LLM(rpm=1)"+ansiReset) {
		t.Fatalf("summary is not dim-coloured: %q", colored.String())
	}
	if !strings.Contains(plain.String(), "LLM(rpm=1)") || strings.Contains(plain.String(), "\x1b[") {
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
	rows := []SessionRow{{EndpointID: "e", EndpointLabel: "host-1", ProviderSessionID: "s1", State: "running",
		CollectionStatus: protocol.CollectionSucceeded,
		LLMActivity:      &protocol.LLMActivity{RequestsPerMinute: intPtr(2), ObservedAtMS: 1}}}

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
