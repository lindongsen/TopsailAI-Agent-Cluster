package tui

import (
	"context"
	"fmt"
	"strings"

	"topsailai_agent_cluster/internal/protocol"
)

// ActionTargetCandidate describes one inventory row that matched an operator's
// target token. It exists so an ambiguous provider session ID can be refused
// with the rows the operator needs to pick the right cluster resource ID.
type ActionTargetCandidate struct {
	ResourceID  string
	Qualifier   string
	State       string
	DisplayName string
}

// ActionTargetResolution is the outcome of resolving one operator-supplied
// target token against one endpoint's committed inventory.
//
// Found distinguishes an exact inventory row from the fallback that preserves
// the caller's token. Ambiguous marks a provider session ID that matched several
// rows; Candidates then lists them, because one provider session can own several
// independently addressable rows and silently choosing one would address a
// different session than the token names.
type ActionTargetResolution struct {
	Err               error
	Found             bool
	Ambiguous         bool
	Candidates        []ActionTargetCandidate
	ResourceID        string
	ProviderSessionID string
	ProviderPID       int64
	ProviderTarget    string
	Generation        string
	Label             string
}

// ResolveActionTarget resolves one target token in two namespaces, mirroring
// resolveDriveSession: the cluster resource ID namespace is searched first and
// the provider session ID namespace second, so the routing identity always wins
// a collision. A provider session ID that matches exactly one row resolves to
// that row's cluster resource ID; several matches are reported as ambiguous with
// the candidate rows rather than guessed; no match returns the token unchanged.
func ResolveActionTarget(ctx context.Context, api CommandAPI, endpointID, token string) ActionTargetResolution {
	fallback := ActionTargetResolution{ResourceID: token, Label: sessionIdentityLabel("", "", token)}
	if api == nil || endpointID == "" || token == "" {
		return fallback
	}
	report, err := api.GetInventory(ctx, endpointID)
	if err != nil {
		fallback.Err = err
		return fallback
	}
	for _, session := range report.Sessions {
		if session.ClusterSessionID == token {
			return actionTargetFromSession(session)
		}
	}
	var matches []protocol.Session
	for _, session := range report.Sessions {
		if session.ProviderSessionID != "" && session.ProviderSessionID == token {
			matches = append(matches, session)
		}
	}
	switch len(matches) {
	case 0:
		return fallback
	case 1:
		return actionTargetFromSession(matches[0])
	default:
		resolution := fallback
		resolution.Ambiguous = true
		for _, match := range matches {
			resolution.Candidates = append(resolution.Candidates, ActionTargetCandidate{
				ResourceID:  match.ClusterSessionID,
				Qualifier:   match.ProviderSessionQualifier,
				State:       match.State,
				DisplayName: match.ProviderDisplayName,
			})
		}
		return resolution
	}
}

// actionTargetFromSession projects one matched inventory row into a resolution.
func actionTargetFromSession(session protocol.Session) ActionTargetResolution {
	return ActionTargetResolution{
		Found:             true,
		ResourceID:        session.ClusterSessionID,
		ProviderSessionID: session.ProviderSessionID,
		ProviderPID:       session.ProviderPID,
		ProviderTarget:    session.ProviderTarget,
		Generation:        session.ProviderGeneration,
		Label:             sessionIdentityLabel(session.ProviderDisplayName, session.ProviderSessionID, session.ClusterSessionID),
	}
}

// FormatActionTargetCandidates renders the matched rows of an ambiguous target
// token as a comma-separated list, so the operator can pick the cluster resource
// ID that names the intended row. The qualifier and state are included because
// they are what distinguishes sibling rows that share one provider session ID.
func FormatActionTargetCandidates(candidates []ActionTargetCandidate) string {
	parts := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		label := candidate.ResourceID
		if candidate.Qualifier != "" {
			label += " [" + candidate.Qualifier + "]"
		}
		if candidate.State != "" {
			label += " (" + candidate.State + ")"
		}
		parts = append(parts, label)
	}
	return strings.Join(parts, ", ")
}

// ActionTargetAmbiguityError builds the refusal for a provider session ID that
// matched several rows. It names the count and the candidate rows so the
// operator can pass the cluster resource ID that selects one.
func ActionTargetAmbiguityError(token, endpointID string, candidates []ActionTargetCandidate) error {
	return fmt.Errorf("provider session %q matches %d sessions on endpoint %q: %s; pass the cluster resource ID to select one", token, len(candidates), endpointID, FormatActionTargetCandidates(candidates))
}
