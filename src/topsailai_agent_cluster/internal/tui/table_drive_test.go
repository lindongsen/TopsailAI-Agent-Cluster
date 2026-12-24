package tui

import (
	"strings"
	"testing"
	"time"

	"topsailai_agent_cluster/internal/protocol"
)

// TestSessionTableDriveMarkerRequiresVerifiedRunning pins the complete marker
// predicate. The session lifecycle state is deliberately not part of the rule:
// a waiting-input session can still have a live drive controller.
func TestSessionTableDriveMarkerRequiresVerifiedRunning(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  SessionRow
		want bool
	}{
		{
			name: "running session with verified running drive",
			row:  SessionRow{State: "running", Drive: &protocol.DriveSummary{State: protocol.DriveStateRunning, Verified: true}},
			want: true,
		},
		{
			name: "waiting session with verified running drive",
			row:  SessionRow{State: "waiting_input", Drive: &protocol.DriveSummary{State: protocol.DriveStateRunning, Verified: true}},
			want: true,
		},
		{
			name: "unverified running drive",
			row:  SessionRow{State: "running", Drive: &protocol.DriveSummary{State: protocol.DriveStateRunning}},
		},
		{
			name: "stale drive",
			row:  SessionRow{State: "running", Drive: &protocol.DriveSummary{State: protocol.DriveStateStale, Verified: true}},
		},
		{
			name: "exited drive",
			row:  SessionRow{State: "running", Drive: &protocol.DriveSummary{State: protocol.DriveStateExited, Verified: true}},
		},
		{
			name: "failed drive",
			row:  SessionRow{State: "running", Drive: &protocol.DriveSummary{State: protocol.DriveStateFailed, Verified: true}},
		},
		{
			name: "reported none",
			row:  SessionRow{State: "running", Drive: &protocol.DriveSummary{State: protocol.DriveStateNone, Verified: true}},
		},
		{
			name: "reported unknown",
			row:  SessionRow{State: "running", Drive: &protocol.DriveSummary{State: protocol.DriveStateUnknown, Verified: true}},
		},
		{
			name: "empty drive state",
			row:  SessionRow{State: "running", Drive: &protocol.DriveSummary{Verified: true}},
		},
		{
			name: "absent drive observation",
			row:  SessionRow{State: "running"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.row.ProviderDisplayName = "Daily work"
			got := strings.HasPrefix(sessionTableDisplayName(tc.row), driveNameMarker)
			if got != tc.want {
				t.Fatalf("marker present=%t want=%t name=%q", got, tc.want, sessionTableDisplayName(tc.row))
			}
		})
	}
}

// TestSessionTableDriveMarkerComposesWithQualifier keeps the established Provider
// qualifier spelling and puts the Cluster marker outside it.
func TestSessionTableDriveMarkerComposesWithQualifier(t *testing.T) {
	row := SessionRow{
		ProviderDisplayName:      "Daily work",
		ProviderSessionQualifier: "task",
		Drive:                    &protocol.DriveSummary{State: protocol.DriveStateRunning, Verified: true},
	}
	if got, want := sessionTableDisplayName(row), "[drive] [task]Daily work"; got != want {
		t.Fatalf("display name=%q want=%q", got, want)
	}
}

// TestSessionTableReplacesDriveColumnWithNameMarker proves the complete visible
// change: the header is gone and only a verified running controller marks its
// session-name cell.
func TestSessionTableReplacesDriveColumnWithNameMarker(t *testing.T) {
	rows := []SessionRow{
		{EndpointID: "endpoint-1", EndpointLabel: "host-1", ProviderSessionID: "provider-1", ProviderDisplayName: "plain", State: "running", CollectionStatus: protocol.CollectionSucceeded},
		{EndpointID: "endpoint-1", EndpointLabel: "host-1", ProviderSessionID: "provider-2", ProviderDisplayName: "driven", State: "waiting_input", CollectionStatus: protocol.CollectionSucceeded, Drive: &protocol.DriveSummary{State: protocol.DriveStateRunning, Verified: true}},
	}
	var out, errors strings.Builder
	if err := RenderTable(&out, &errors, rows, nil, TableOptions{Location: time.UTC}); err != nil {
		t.Fatal(err)
	}
	rendered := out.String()
	if strings.Contains(rendered, "DRIVER") {
		t.Fatalf("rendered table kept DRIVER: %q", rendered)
	}
	if !strings.Contains(rendered, driveNameMarker+"driven") {
		t.Fatalf("rendered table omitted drive marker: %q", rendered)
	}
	if strings.Contains(rendered, driveNameMarker+"plain") {
		t.Fatalf("plain row gained drive marker: %q", rendered)
	}
}

// TestDriveMarkerStylesOnlyTheMarker keeps the old emphasis signal without
// recolouring the Provider's session name or the rest of the row.
func TestDriveMarkerStylesOnlyTheMarker(t *testing.T) {
	row := SessionRow{
		EndpointID:          "endpoint-1",
		EndpointLabel:       "host-1",
		ProviderDisplayName: "Daily work",
		State:               "waiting_input",
		CollectionStatus:    protocol.CollectionSucceeded,
		Drive:               &protocol.DriveSummary{State: protocol.DriveStateRunning, Verified: true},
	}
	var out, errors strings.Builder
	if err := RenderTable(&out, &errors, []SessionRow{row}, nil, TableOptions{Location: time.UTC, Color: ColorPolicy{Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	rendered := out.String()
	if !strings.Contains(rendered, ansiBoldGreen+"[drive]"+ansiReset) {
		t.Fatalf("drive marker is not emphasised: %q", rendered)
	}
	if !strings.Contains(rendered, ansiYellow+" Daily work") {
		t.Fatalf("session name lost the session row colour: %q", rendered)
	}
}

// TestDriveMarkerAndNameSurviveNarrowLayout proves that the existing wide-name
// rule keeps the added prefix and the complete session name in a narrow terminal.
func TestDriveMarkerAndNameSurviveNarrowLayout(t *testing.T) {
	name := "PS11-" + strings.Repeat("segment-", 40) + "tail"
	row := SessionRow{
		EndpointID:          "endpoint-1",
		ProviderDisplayName: name,
		State:               "running",
		CollectionStatus:    protocol.CollectionSucceeded,
		Drive:               &protocol.DriveSummary{State: protocol.DriveStateRunning, Verified: true},
	}
	var out, errors strings.Builder
	if err := RenderTable(&out, &errors, []SessionRow{row}, nil, TableOptions{Width: narrowProbeWidth(), Location: time.UTC}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), driveNameMarker+name) {
		t.Fatalf("narrow table lost marker or name: %q", out.String())
	}
}
