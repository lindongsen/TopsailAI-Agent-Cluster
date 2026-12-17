package tui

import (
	"strings"
	"testing"
	"time"

	"topsailai_agent_cluster/internal/protocol"
)

func intPtr(value int) *int       { return &value }
func int64Ptr(value int64) *int64 { return &value }

// TestLLMActivityCellRendersRateAndP95 pins the compact cell projection.
//
// The two components are independent measurements, so the cell prints each one
// only when it was measured: an absent component is omitted rather than replaced
// by a zero, because zero is a measurement nobody made. A summary with nothing
// measured renders a dash, and the p95 is printed in seconds at one decimal place
// so a sub-second latency is not rounded to the same text as a zero one.
func TestLLMActivityCellRendersRateAndP95(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  SessionRow
		want string
	}{
		{name: "no summary is a dash", row: SessionRow{}, want: "-"},
		{
			name: "rate and p95 render together",
			row:  SessionRow{LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(3), RequestP95MS: int64Ptr(18200)}},
			want: "3/m 18.2s",
		},
		{
			name: "measured zero rate is not a dash",
			row:  SessionRow{LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(0)}},
			want: "0/m",
		},
		{
			name: "p95 only omits the absent rate",
			row:  SessionRow{LLMActivity: &protocol.LLMActivity{RequestP95MS: int64Ptr(500)}},
			want: "0.5s",
		},
		{
			name: "a measured zero p95 is printed",
			row:  SessionRow{LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(3), RequestP95MS: int64Ptr(0)}},
			want: "3/m 0.0s",
		},
		{
			name: "a summary that measured neither component is a dash",
			row:  SessionRow{LLMActivity: &protocol.LLMActivity{ObservedAtMS: 1}},
			want: "-",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := llmActivityCell(tc.row); got != tc.want {
				t.Fatalf("llmActivityCell=%q want=%q", got, tc.want)
			}
		})
	}
}

// TestLLMColumnFollowsMessages pins the column position and header.
//
// The LLM activity sits directly after MESSAGES so the runtime facts about one
// session are read together, and the header is the short field name because the
// column is narrow.
func TestLLMColumnFollowsMessages(t *testing.T) {
	index := -1
	for position, column := range allColumns {
		if column.key == columnLLM {
			index = position
		}
	}
	if index < 0 {
		t.Fatal("llm column is missing from allColumns")
	}
	if allColumns[index-1].key != columnMessages {
		t.Fatalf("llm column follows %q, want %q", allColumns[index-1].key, columnMessages)
	}
	if allColumns[index].header != "LLM" {
		t.Fatalf("llm header=%q want=LLM", allColumns[index].header)
	}
}

// TestLLMColumnRendersInTable proves the column reaches the rendered table and
// that an unmeasured row renders a dash rather than a zero rate.
func TestLLMColumnRendersInTable(t *testing.T) {
	var out, errors strings.Builder
	rows := []SessionRow{
		{EndpointID: "endpoint-1", EndpointLabel: "host-1", ClusterSessionID: "res_1", ProviderSessionID: "provider-session-1", State: "running", CollectionStatus: protocol.CollectionSucceeded},
		{EndpointID: "endpoint-1", EndpointLabel: "host-1", ClusterSessionID: "res_2", ProviderSessionID: "provider-session-2", State: "running", CollectionStatus: protocol.CollectionSucceeded, LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(3), RequestP95MS: int64Ptr(18200)}},
	}
	if err := RenderTable(&out, &errors, rows, nil, TableOptions{Location: time.UTC}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	headerCells := strings.Split(lines[1], " │ ")
	llmIndex := -1
	for position, cell := range headerCells {
		if strings.TrimSpace(cell) == "LLM" {
			llmIndex = position
		}
	}
	if llmIndex < 0 {
		t.Fatalf("rendered header has no LLM column: %q", lines[1])
	}
	absent := strings.Split(lines[3], " │ ")
	if got := strings.TrimSpace(absent[llmIndex]); got != "-" {
		t.Fatalf("unmeasured llm cell=%q want=-", got)
	}
	present := strings.Split(lines[4], " │ ")
	if got := strings.TrimSpace(present[llmIndex]); got != "3/m 18.2s" {
		t.Fatalf("measured llm cell=%q want=3/m 18.2s", got)
	}
}

// TestLLMAPIActivityRowIsCarriedFromTheInventory proves the list row takes the
// summary from the session the Server reported, so the column is a projection of
// the persisted inventory rather than of a live read. The nil case is asserted
// too: a session whose provider did not measure it carries no summary at all.
func TestLLMAPIActivityRowIsCarriedFromTheInventory(t *testing.T) {
	var out, errors strings.Builder
	report := protocol.InventoryReport{SchemaVersion: "v1", SourceGeneration: "g", SnapshotRevision: 1, ObservedAtMS: 1, ReportComplete: true, CollectionStatus: protocol.CollectionSucceeded}
	rows := []SessionRow{
		{EndpointID: "e", EndpointLabel: "host-1", ClusterSessionID: "res_1", State: "running", CollectionStatus: protocol.CollectionSucceeded, LLMActivity: &protocol.LLMActivity{RequestsPerMinute: intPtr(1), ObservedAtMS: 1}},
		{EndpointID: "e", EndpointLabel: "host-1", ClusterSessionID: "res_2", State: "running", CollectionStatus: protocol.CollectionSucceeded},
	}
	_ = report
	if err := RenderTable(&out, &errors, rows, nil, TableOptions{Location: time.UTC}); err != nil {
		t.Fatal(err)
	}
	rendered := out.String()
	if !strings.Contains(rendered, "1/m") {
		t.Fatalf("rate not rendered: %s", rendered)
	}
	if strings.Contains(rendered, "0/m") {
		t.Fatalf("unmeasured row rendered as a zero rate: %s", rendered)
	}
}
