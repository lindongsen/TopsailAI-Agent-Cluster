package tui

import (
	"context"
	"fmt"
	"io"
	"strings"
)

// interactiveLaunchProfile renders the launch profiles one Endpoint offers to
// launches, together with the identifier and revision that start requires.
//
// It is the whole interactive form of "profile". The command takes at most one
// argument, and that argument is an endpoint: unlike "model", no other meaning
// competes for the token, because a launch profile is never addressed by row number
// and no session is involved. A launch profile belongs to one machine, so workspace
// scope prompts for an endpoint and endpoint scope reads the current one.
func interactiveLaunchProfile(parent context.Context, api InteractiveAPI, state *interactiveState, rest string, lines <-chan lineReadResult, out, trustedOut, diagnostics io.Writer, options InteractiveOptions) error {
	if err := rejectInteractiveOption("profile", rest); err != nil {
		return err
	}
	fields := strings.Fields(rest)
	if len(fields) > 1 {
		return fmt.Errorf("usage: profile [endpoint]")
	}
	target := ""
	if len(fields) == 1 {
		target = fields[0]
	}
	querier, ok := api.(LaunchProfileQuerier)
	if !ok {
		return fmt.Errorf("profile is unavailable: this client cannot query the endpoint launch catalog")
	}
	// The endpoint prompt waits for a human, so it runs on the parent context: a
	// command budget would expire while the operator is still reading the list and
	// would abort the REPL instead of the prompt. The bounded budget starts after
	// the endpoint is known, because only the provider read is command work.
	endpointID, err := liveReadEndpointID(parent, api, state, "profile", target, lines, out, trustedOut, options.Color)
	if err != nil {
		return err
	}
	// An empty identifier means the operator cancelled the endpoint prompt, so
	// there is nothing to read and no diagnostic to print.
	if endpointID == "" {
		return nil
	}
	ctx, cancel := commandContext(parent)
	defer cancel()
	catalog, err := querier.GetLaunchOptions(ctx, endpointID, "")
	if err != nil {
		return err
	}
	if catalog.ErrorCode != "" {
		return LaunchProfileError(endpointID, catalog.ErrorCode)
	}
	view := NewLaunchProfileView(endpointID, catalog)
	if len(view.Rows) == 0 {
		// An empty catalog is a real answer, so it is stated plainly instead of
		// rendering an empty table that looks like a rendering fault.
		_, err := fmt.Fprintf(out, "endpoint %q offers no launch profile; configure a launch adapter on the endpoint before starting an agent\n", endpointID)
		return err
	}
	tableOptions := TableOptionsFor(out)
	tableOptions.Color = options.Color
	if err := RenderLaunchProfiles(out, view, tableOptions); err != nil {
		return err
	}
	// The identifier is repeated as a diagnostic rather than left in the table,
	// because the table is bounded and truncated by terminal width while the value
	// is what the operator must copy into start. A truncated identifier would look
	// like a complete one, so the exact pair is stated once per profile.
	for _, row := range view.Rows {
		if _, err := fmt.Fprintf(diagnostics, "start --profile %s --profile-revision %s\n", row.LaunchProfileID, row.Revision); err != nil {
			return err
		}
	}
	return nil
}
