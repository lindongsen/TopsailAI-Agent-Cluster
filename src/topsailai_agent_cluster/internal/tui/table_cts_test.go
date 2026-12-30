package tui

import (
	"testing"

	"topsailai_agent_cluster/internal/protocol"
)

// TestSessionCTSCellRendersDashAndDuration pins the cell projection: an absent
// turn runtime is a dash and a measured one is printed in whole seconds.
//
// The two are different facts. A dash means no turn is open or the provider
// could not measure it; a measured zero means a turn just started. Printing a
// dash as 0s would state a turn that is not running, and printing 0s as a dash
// would hide one that is.
func TestSessionCTSCellRendersDashAndDuration(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  SessionRow
		want string
	}{
		{name: "no turn is a dash", row: SessionRow{}, want: "-"},
		{name: "a measured zero is not a dash", row: SessionRow{CurrentTurnMS: int64Ptr(0)}, want: "0s"},
		{name: "whole seconds print unchanged", row: SessionRow{CurrentTurnMS: int64Ptr(42000)}, want: "42s"},
		{name: "the display rounds to whole seconds", row: SessionRow{CurrentTurnMS: int64Ptr(42568)}, want: "43s"},
		{name: "a sub-second turn rounds to zero", row: SessionRow{CurrentTurnMS: int64Ptr(500)}, want: "0s"},
		{name: "a long turn still fits the column", row: SessionRow{CurrentTurnMS: int64Ptr(30 * 24 * 60 * 60 * 1000)}, want: "2592000s"},
	} {
		if got := sessionCTSCell(tc.row); got != tc.want {
			t.Fatalf("%s: cell=%q want=%q", tc.name, got, tc.want)
		}
	}
}

// TestCurrentTurnMSIsCarriedFromTheInventory proves the list row takes the turn
// runtime from the session the Server reported, so the column is a projection of
// the persisted inventory rather than of a live read. An absent value stays
// absent instead of becoming zero.
func TestCurrentTurnMSIsCarriedFromTheInventory(t *testing.T) {
	report := protocol.InventoryReport{
		SchemaVersion: "v1", SourceGeneration: "g", SnapshotRevision: 1, ObservedAtMS: 1,
		ReportComplete: true, CollectionStatus: protocol.CollectionSucceeded,
		Sessions: []protocol.Session{
			{ClusterSessionID: "res_1", State: "running", CurrentTurnMS: int64Ptr(42500)},
			{ClusterSessionID: "res_2", State: "running"},
		},
	}
	rows := ListRows([]protocol.Endpoint{{EndpointID: "endpoint-1", Hostname: "host-1"}}, map[string]protocol.InventoryReport{"endpoint-1": report}, "")
	if len(rows) != 2 {
		t.Fatalf("rows=%d want=2", len(rows))
	}
	if rows[0].CurrentTurnMS == nil {
		t.Fatal("row 0 turn runtime absent, want 42500")
	}
	if *rows[0].CurrentTurnMS != 42500 {
		t.Fatalf("row 0 turn runtime=%d want=42500", *rows[0].CurrentTurnMS)
	}
	if rows[1].CurrentTurnMS != nil {
		t.Fatalf("row 1 turn runtime=%d want absent", *rows[1].CurrentTurnMS)
	}
}

// TestCTSColumnSitsAfterModel pins the column position, because the table is
// scanned left to right and a runtime fact belongs beside the other runtime
// facts rather than at the end of the row.
func TestCTSColumnSitsAfterModel(t *testing.T) {
	modelIndex, ctsIndex := -1, -1
	for index, column := range allColumns {
		if column.key == columnModel {
			modelIndex = index
		}
		if column.key == columnCTS {
			ctsIndex = index
		}
	}
	if modelIndex < 0 || ctsIndex < 0 {
		t.Fatalf("columns missing: model=%d cts=%d", modelIndex, ctsIndex)
	}
	if ctsIndex != modelIndex+1 {
		t.Fatalf("CTS is at %d, want %d directly after MODEL", ctsIndex, modelIndex+1)
	}
}

// TestCTSColumnIsInTheBriefSet proves the turn runtime is part of the brief
// column set, because it is a runtime fact an operator scans while choosing a
// session and it is carried by persisted inventory, so printing it costs no
// provider read. The brief set is a set rather than a list of removals, so this
// assertion is what keeps the column from dropping out of a brief table.
func TestCTSColumnIsInTheBriefSet(t *testing.T) {
	if !briefColumnKeys[columnCTS] {
		t.Fatal("briefColumnKeys omits the CTS column, so a brief table hides the turn runtime")
	}
	found := false
	for _, column := range layoutColumns(TableOptions{Brief: true}) {
		if column.key == columnCTS {
			found = true
		}
	}
	if !found {
		t.Fatalf("brief layout dropped the CTS column: %v", columnKeysOf(layoutColumns(TableOptions{Brief: true})))
	}
	found = false
	for _, column := range layoutColumns(TableOptions{}) {
		if column.key == columnCTS {
			found = true
		}
	}
	if !found {
		t.Fatalf("full layout dropped the CTS column: %v", columnKeysOf(layoutColumns(TableOptions{})))
	}
}
