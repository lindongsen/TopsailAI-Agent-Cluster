package tui

import (
	"context"
	"fmt"
	"io"

	"topsailai_agent_cluster/internal/protocol"
)

// LaunchProfileQuerier reads the launch-profile catalog one Endpoint offers.
//
// It is a separate optional interface rather than a CommandAPI method, for the same
// reason ModelRegistryQuerier is one: a catalog read is a live provider query that
// only a client holding the launch seam can serve, and adding it to CommandAPI would
// force every existing test double to implement a method it never calls.
//
// It is deliberately not folded into LaunchQuerier. LaunchQuerier is the wizard's
// seam and also carries the project catalog, so a client that can start an agent but
// cannot list profiles is a real configuration; one interface would make that client
// either claim a capability it lacks or lose the one it has.
type LaunchProfileQuerier interface {
	GetLaunchOptions(context.Context, string, string) (protocol.LaunchOptions, error)
}

// LaunchProfileViewRow is one rendered launch-profile row.
//
// There is no row-number field, because no command selects a launch profile by row.
// A launch profile is addressed by LaunchProfileID, which is the only addressing key
// the Cluster recognises, and printing an ordinal would advertise a selector that
// nothing accepts. The identifier is therefore always rendered: reporting it is the
// entire purpose of the command, because start requires it and no other surface
// reported it.
type LaunchProfileViewRow struct {
	AdapterID       string `json:"adapter_id"`
	LaunchProfileID string `json:"launch_profile_id"`
	DisplayName     string `json:"display_name,omitempty"`
	Revision        string `json:"revision"`
}

// LaunchProfileView is one rendered launch-profile catalog for one Endpoint.
//
// The revision is carried per row rather than once, because start requires a profile
// and a revision as one pair: a caller that reads a profile from one row and a
// revision from elsewhere could combine two values that were never offered together.
type LaunchProfileView struct {
	EndpointID string                 `json:"endpoint_id"`
	Rows       []LaunchProfileViewRow `json:"rows"`
}

// NewLaunchProfileView binds one adapter answer to the Endpoint it was read for.
//
// The view is a pure function of its inputs: it performs no provider call and no
// mapping, so a rendering defect cannot be mistaken for a provider defect.
func NewLaunchProfileView(endpointID string, options protocol.LaunchOptions) LaunchProfileView {
	view := LaunchProfileView{
		EndpointID: endpointID,
		Rows:       make([]LaunchProfileViewRow, 0, len(options.Handlers)),
	}
	for _, handler := range options.Handlers {
		view.Rows = append(view.Rows, LaunchProfileViewRow{
			AdapterID:       handler.AdapterID,
			LaunchProfileID: handler.LaunchProfileID,
			DisplayName:     handler.DisplayName,
			Revision:        handler.Revision,
		})
	}
	return view
}

// launchProfileColumns is the column layout of one launch-profile render.
//
// It reuses the session catalog's column keys and caps, so the two tables line up and
// an operator who has read one already knows the other. The identifier column is kept
// on both surfaces, unlike the session catalog, because the identifier is the answer
// rather than an internal detail: a caller reads this table to obtain the value that
// start requires.
var launchProfileColumns = []tableColumn{
	{key: columnName, header: "PROFILE", cap: 48, wide: true},
	{key: "adapter", header: "ADAPTER", cap: 24},
	{key: "revision", header: "REVISION", cap: 32},
	{key: columnID, header: "LAUNCH_PROFILE_ID", cap: 36},
}

// launchProfileCells builds the value of every column for one row.
//
// A missing display name falls back to the profile identifier, because an empty cell
// would make two different profiles look identical.
func launchProfileCells(row LaunchProfileViewRow) map[string]string {
	name := row.DisplayName
	if name == "" {
		name = row.LaunchProfileID
	}
	return map[string]string{
		columnName: name,
		"adapter":  row.AdapterID,
		"revision": row.Revision,
		columnID:   row.LaunchProfileID,
	}
}

// RenderLaunchProfiles writes the launch-profile table.
//
// The table is rendered with the same column machinery the session catalog uses, so
// the two surfaces cannot drift in width, colour or alignment.
func RenderLaunchProfiles(out io.Writer, view LaunchProfileView, options TableOptions) error {
	headers := columnHeaders(launchProfileColumns)
	cells := make([][]string, len(view.Rows))
	states := make([][]string, len(view.Rows))
	rowStyles := make([]string, len(view.Rows))
	for i, row := range view.Rows {
		cells[i] = projectCells(launchProfileCells(row), launchProfileColumns)
		states[i] = make([]string, len(launchProfileColumns))
		for j := range launchProfileColumns {
			states[i][j] = "ok"
		}
		rowStyles[i] = stateStyle("ok")
	}
	widths := measureColumns(cells, launchProfileColumns, options.Full)
	return writeTable(out, headers, cells, states, rowStyles, widths, launchProfileColumns, options)
}

// LaunchProfileError maps a standard catalog error code to an operator message.
//
// It is exported for the same reason ModelRegistryError is: the standalone surface
// must report an endpoint with no start-capable adapter as a different outcome from a
// generic failure, and a second mapping would let the two surfaces disagree about
// which one the operator sees.
//
// The codes are the ones a catalog read actually produces. A catalog query sends an
// empty adapter identifier, so the endpoint never answers unknown_launch_handler:
// that code is reserved for a query that names one adapter and finds it unconfigured.
// An endpoint with no start-capable adapter therefore answers with an empty handler
// list and an empty code, which the caller reports as a configuration fact rather
// than as an empty table.
func LaunchProfileError(endpointID, code string) error {
	switch code {
	case "":
		return nil
	case protocol.LaunchUnsupported:
		return fmt.Errorf("the launch catalog is unavailable for endpoint %q: no configured adapter can start an agent; configure a launch adapter on the endpoint before starting one", endpointID)
	case protocol.PolicyDenied:
		return fmt.Errorf("endpoint %q refused the launch catalog read: the endpoint access policy does not permit this caller to query launches", endpointID)
	case protocol.CredentialRejected:
		return fmt.Errorf("endpoint %q rejected the caller credential while reading the launch catalog; re-register the endpoint token", endpointID)
	case protocol.LaunchProviderError:
		return fmt.Errorf("endpoint %q failed to read its launch catalog from the provider; the provider is unhealthy rather than the catalog being empty", endpointID)
	default:
		return fmt.Errorf("launch profiles for endpoint %q failed: %s", endpointID, code)
	}
}
