package main

import (
	"context"
	"fmt"
	"io"

	"topsailai_agent_cluster/internal/tui"
)

// launchProfiles renders the launch-profile catalog one Endpoint offers to launches.
//
// It exists because start requires --profile and --profile-revision while no other
// surface reported their values, so a scripted caller had to reimplement the client's
// signing path or read an endpoint cache table. The catalog is a live provider read
// the client can already perform, so the gap was a missing surface rather than a
// missing capability.
//
// The endpoint is mandatory because a catalog belongs to one machine: a fleet-wide
// merge would have to invent an answer for "which profile would a launch use" across
// machines that may each configure a different adapter.
func launchProfiles(ctx context.Context, api tui.CommandAPI, output io.Writer, target string, jsonMode bool, color tui.ColorPolicy) error {
	querier, ok := api.(tui.LaunchProfileQuerier)
	if !ok {
		return fmt.Errorf("launch profiles are unavailable: this client cannot query the endpoint launch catalog")
	}
	endpoint, err := tui.ResolveEndpointTarget(ctx, api, target)
	if err != nil {
		return err
	}
	options, err := querier.GetLaunchOptions(ctx, endpoint.EndpointID, "")
	if err != nil {
		return err
	}
	if options.ErrorCode != "" {
		return tui.LaunchProfileError(endpoint.EndpointID, options.ErrorCode)
	}
	view := tui.NewLaunchProfileView(endpoint.EndpointID, options)
	if jsonMode {
		return tui.RenderJSON(output, view)
	}
	if len(view.Rows) == 0 {
		// An empty catalog is a real answer, so it is stated plainly instead of
		// rendering an empty table that looks like a rendering fault.
		_, err := fmt.Fprintf(output, "endpoint %q offers no launch profile; configure a launch adapter on the endpoint before starting an agent\n", endpoint.EndpointID)
		return err
	}
	tableOptions := tui.TableOptionsFor(output)
	tableOptions.Color = color
	return tui.RenderLaunchProfiles(output, view, tableOptions)
}
