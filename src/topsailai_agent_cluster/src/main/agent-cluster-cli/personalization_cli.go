package main

import (
	"context"
	"fmt"
	"io"

	"topsailai_agent_cluster/internal/tui"
)

// personalization renders the personalization markdown one Endpoint injects.
//
// It is the standalone form of the interactive personalization read. The two surfaces
// share the view builder, the renderer and the error mapping, so a column, a colour or
// a refusal message cannot drift between them.
//
// The endpoint is mandatory because personalization belongs to one machine: a
// fleet-wide merge would have to invent an answer for "what does this machine add to
// an agent's prompt" across machines that may each configure a different list.
func personalization(ctx context.Context, api tui.CommandAPI, output, diagnostics io.Writer, target string, jsonMode bool, color tui.ColorPolicy) error {
	querier, ok := api.(tui.PersonalizationQuerier)
	if !ok {
		return fmt.Errorf("personalization is unavailable: this client cannot query the endpoint personalization")
	}
	endpoint, err := tui.ResolveEndpointTarget(ctx, api, target)
	if err != nil {
		return err
	}
	document, err := querier.GetPersonalization(ctx, endpoint.EndpointID)
	if err != nil {
		return err
	}
	if document.ErrorCode != "" {
		return tui.PersonalizationError(endpoint.EndpointID, document.ErrorCode)
	}
	view := tui.NewPersonalizationView(endpoint.EndpointID, document)
	if jsonMode {
		return tui.RenderJSON(output, view)
	}
	if len(view.Rows) == 0 {
		// An empty list is a real answer, so it is stated plainly instead of
		// rendering an empty table that looks like a rendering fault.
		_, err := fmt.Fprintf(output, "endpoint %q injects no personalization; configure personalization files on the endpoint before starting an agent\n", endpoint.EndpointID)
		return err
	}
	options := tui.TableOptionsFor(output)
	options.Color = color
	return tui.RenderPersonalization(output, view, options)
}
