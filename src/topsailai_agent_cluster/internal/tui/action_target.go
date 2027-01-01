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
//
// Err reports a failed inventory read, which is a transport or Server failure.
// Refusal reports a local refusal that is not a read failure: the token resolved
// to rows, but none of them carries the qualifier the operator asked for.
type ActionTargetResolution struct {
	Err               error
	Refusal           error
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
//
// qualifier narrows the rows a provider session ID matched, because one provider
// session can own several independently addressable rows and the qualifier is
// what distinguishes them. An empty qualifier keeps the previous behaviour. A
// qualifier that leaves exactly one row selects it; one that leaves several rows
// is still ambiguous; one that leaves none is refused with the rows that exist,
// so the operator sees which qualifiers are available. A qualifier that
// contradicts an already exact row is refused rather than ignored, because
// silently dropping it would address a row the operator did not ask for.
func ResolveActionTarget(ctx context.Context, api CommandAPI, endpointID, token, qualifier string) ActionTargetResolution {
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
		if session.ClusterSessionID != token {
			continue
		}
		if qualifier != "" && session.ProviderSessionQualifier != qualifier {
			fallback.Refusal = ActionTargetQualifierError(token, endpointID, qualifier, []ActionTargetCandidate{candidateFromSession(session)})
			return fallback
		}
		return actionTargetFromSession(session)
	}
	var matches []protocol.Session
	for _, session := range report.Sessions {
		if session.ProviderSessionID != "" && session.ProviderSessionID == token {
			matches = append(matches, session)
		}
	}
	if len(matches) == 0 {
		return fallback
	}
	candidates := candidatesFromSessions(matches)
	if qualifier != "" {
		narrowed := make([]protocol.Session, 0, len(matches))
		for _, match := range matches {
			if match.ProviderSessionQualifier == qualifier {
				narrowed = append(narrowed, match)
			}
		}
		if len(narrowed) == 0 {
			fallback.Refusal = ActionTargetQualifierError(token, endpointID, qualifier, candidates)
			return fallback
		}
		matches = narrowed
		candidates = candidatesFromSessions(matches)
	}
	if len(matches) == 1 {
		return actionTargetFromSession(matches[0])
	}
	resolution := fallback
	resolution.Ambiguous = true
	resolution.Candidates = candidates
	return resolution
}

// candidatesFromSessions projects matched inventory rows into the candidate list
// an ambiguity or qualifier refusal reports.
func candidatesFromSessions(sessions []protocol.Session) []ActionTargetCandidate {
	candidates := make([]ActionTargetCandidate, 0, len(sessions))
	for _, session := range sessions {
		candidates = append(candidates, candidateFromSession(session))
	}
	return candidates
}

// candidateFromSession projects one inventory row into a candidate entry.
func candidateFromSession(session protocol.Session) ActionTargetCandidate {
	return ActionTargetCandidate{
		ResourceID:  session.ClusterSessionID,
		Qualifier:   session.ProviderSessionQualifier,
		State:       session.State,
		DisplayName: session.ProviderDisplayName,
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
// operator can pass the cluster resource ID that selects one, or narrow the rows
// with the qualifier the candidate list prints.
func ActionTargetAmbiguityError(token, endpointID string, candidates []ActionTargetCandidate) error {
	return fmt.Errorf("provider session %q matches %d sessions on endpoint %q: %s; pass the cluster resource ID or --qualifier <value> to select one", token, len(candidates), endpointID, FormatActionTargetCandidates(candidates))
}

// ActionTargetQualifierError builds the refusal for a qualifier that selects no
// row. It names the qualifier the operator asked for and the rows that exist, so
// the operator can see which qualifiers are available instead of guessing.
func ActionTargetQualifierError(token, endpointID, qualifier string, candidates []ActionTargetCandidate) error {
	return fmt.Errorf("target %q on endpoint %q has no row with qualifier %q: %s; pass the cluster resource ID or a qualifier one of these rows carries", token, endpointID, qualifier, FormatActionTargetCandidates(candidates))
}
