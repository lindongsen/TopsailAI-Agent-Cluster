package tui

import (
	"strings"
	"testing"
	"time"

	"topsailai_agent_cluster/internal/protocol"
)

// TestModelColumnFollowsLLM pins the column position and header.
//
// The model name is a runtime fact about the session, so it sits beside the
// other runtime facts: directly after LLM and before the descriptive
// PROJECT_WORKSPACE. The header is the short field name because the column is
// narrow.
func TestModelColumnFollowsLLM(t *testing.T) {
	index := -1
	for position, column := range allColumns {
		if column.key == columnModel {
			index = position
		}
	}
	if index < 0 {
		t.Fatal("model column is missing from allColumns")
	}
	if allColumns[index-1].key != columnLLM {
		t.Fatalf("model column follows %q, want %q", allColumns[index-1].key, columnLLM)
	}
	if allColumns[index].header != "MODEL" {
		t.Fatalf("model header=%q want=MODEL", allColumns[index].header)
	}
	if allColumns[index].cap != modelColumnCap {
		t.Fatalf("model cap=%d want=%d", allColumns[index].cap, modelColumnCap)
	}
}

// TestModelColumnRendersInTable proves the column reaches the rendered table and
// that an unreported row renders a dash rather than an empty cell, which would
// read as a clipped value instead of a provider that reported nothing.
func TestModelColumnRendersInTable(t *testing.T) {
	var out, errors strings.Builder
	rows := []SessionRow{
		{EndpointID: "endpoint-1", EndpointLabel: "host-1", ClusterSessionID: "res_1", ProviderSessionID: "provider-session-1", State: "running", CollectionStatus: protocol.CollectionSucceeded},
		{EndpointID: "endpoint-1", EndpointLabel: "host-1", ClusterSessionID: "res_2", ProviderSessionID: "provider-session-2", State: "running", CollectionStatus: protocol.CollectionSucceeded, ModelName: "DeepSeek-V4"},
	}
	if err := RenderTable(&out, &errors, rows, nil, TableOptions{Location: time.UTC}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	headerCells := strings.Split(lines[1], " │ ")
	modelIndex := -1
	for position, cell := range headerCells {
		if strings.TrimSpace(cell) == "MODEL" {
			modelIndex = position
		}
	}
	if modelIndex < 0 {
		t.Fatalf("rendered header has no MODEL column: %q", lines[1])
	}
	absent := strings.Split(lines[3], " │ ")
	if got := strings.TrimSpace(absent[modelIndex]); got != "-" {
		t.Fatalf("unreported model cell=%q want=-", got)
	}
	present := strings.Split(lines[4], " │ ")
	if got := strings.TrimSpace(present[modelIndex]); got != "DeepSeek-V4" {
		t.Fatalf("reported model cell=%q want=DeepSeek-V4", got)
	}
}

// TestSessionModelCellRendersDashAndName pins the cell projection: an absent name
// is a dash and a reported name is printed unchanged, because which source won is
// the provider's decision and the cluster only prints what arrived.
func TestSessionModelCellRendersDashAndName(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  SessionRow
		want string
	}{
		{name: "no name is a dash", row: SessionRow{}, want: "-"},
		{name: "reported name is printed", row: SessionRow{ModelName: "gpt-5"}, want: "gpt-5"},
		{name: "a dash name is not confused with absence", row: SessionRow{ModelName: "model-with-dash"}, want: "model-with-dash"},
	} {
		if got := sessionModelCell(tc.row); got != tc.want {
			t.Fatalf("%s: cell=%q want=%q", tc.name, got, tc.want)
		}
	}
}

// TestModelNameIsCarriedFromTheInventory proves the list row takes the model name
// from the session the Server reported, so the column is a projection of the
// persisted inventory rather than of a live read.
func TestModelNameIsCarriedFromTheInventory(t *testing.T) {
	report := protocol.InventoryReport{
		SchemaVersion: "v1", SourceGeneration: "g", SnapshotRevision: 1, ObservedAtMS: 1,
		ReportComplete: true, CollectionStatus: protocol.CollectionSucceeded,
		Sessions: []protocol.Session{
			{ClusterSessionID: "res_1", State: "running", ModelName: "DeepSeek-V4"},
			{ClusterSessionID: "res_2", State: "running"},
		},
	}
	rows := ListRows([]protocol.Endpoint{{EndpointID: "endpoint-1", Hostname: "host-1"}}, map[string]protocol.InventoryReport{"endpoint-1": report}, "")
	if len(rows) != 2 {
		t.Fatalf("rows=%d want=2", len(rows))
	}
	if rows[0].ModelName != "DeepSeek-V4" {
		t.Fatalf("row 0 model=%q want=DeepSeek-V4", rows[0].ModelName)
	}
	if rows[1].ModelName != "" {
		t.Fatalf("row 1 model=%q want empty", rows[1].ModelName)
	}
}

// TestModelColumnIsOptInForTheBriefSet proves the brief layout omits the MODEL
// column by default and returns it only when ShowModel is set. The brief set is a
// set rather than a list of removals: a column added later is absent by default,
// so the opt-in has to be asserted rather than assumed.
func TestModelColumnIsOptInForTheBriefSet(t *testing.T) {
	if briefColumnKeys[columnModel] {
		t.Fatal("briefColumnKeys includes the model column, so it is not opt-in")
	}
	columns := layoutColumns(TableOptions{Brief: true})
	for _, column := range columns {
		if column.key == columnModel {
			t.Fatalf("brief layout kept the model column by default: %v", columnKeysOf(columns))
		}
	}
	columns = layoutColumns(TableOptions{Brief: true, ShowModel: true})
	found := false
	for _, column := range columns {
		if column.key == columnModel {
			found = true
		}
	}
	if !found {
		t.Fatalf("brief layout dropped the model column even with ShowModel: %v", columnKeysOf(columns))
	}
}

// TestEndpointColumnIsOptInForTheBriefSet proves the ENDPOINT column follows the
// same opt-in rule as MODEL, so the two descriptive columns cannot drift apart.
func TestEndpointColumnIsOptInForTheBriefSet(t *testing.T) {
	if briefColumnKeys[columnEndpoint] {
		t.Fatal("briefColumnKeys includes the endpoint column, so it is not opt-in")
	}
	columns := layoutColumns(TableOptions{Brief: true})
	for _, column := range columns {
		if column.key == columnEndpoint {
			t.Fatalf("brief layout kept the endpoint column by default: %v", columnKeysOf(columns))
		}
	}
	columns = layoutColumns(TableOptions{Brief: true, ShowEndpoint: true})
	found := false
	for _, column := range columns {
		if column.key == columnEndpoint {
			found = true
		}
	}
	if !found {
		t.Fatalf("brief layout dropped the endpoint column even with ShowEndpoint: %v", columnKeysOf(columns))
	}
}

// columnKeysOf returns the column keys of a layout, so a failure names the whole
// layout instead of only reporting that one column was absent.
func columnKeysOf(columns []tableColumn) []string {
	keys := make([]string, 0, len(columns))
	for _, column := range columns {
		keys = append(keys, column.key)
	}
	return keys
}
