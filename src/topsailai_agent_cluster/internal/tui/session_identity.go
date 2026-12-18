package tui

import (
	"context"

	"topsailai_agent_cluster/internal/protocol"
)

// sessionIdentityLabel renders the canonical operator-facing expression of one
// resolved session: ({provider_session_name}) ({provider_session_id}).
//
// The reported name is provider text, so it is sanitized before it reaches a
// trusted styled line. The opaque cluster resource ID is deliberately not
// printed: it is a routing identity, and `info` and `--json` still expose it, so
// prose does not have to carry it.
//
// A value that was not reported is omitted rather than printed empty, so a
// session with no name never renders "() (provider-id)", and a session with
// neither value falls back to the resource ID alone instead of naming nothing.
func sessionIdentityLabel(name, providerSessionID, resourceID string) string {
	cleanName := sanitizeInlineText(name)
	cleanProvider := sanitizeInlineText(providerSessionID)
	switch {
	case cleanName != "" && cleanProvider != "":
		return "(" + cleanName + ") (" + cleanProvider + ")"
	case cleanProvider != "":
		return "(" + cleanProvider + ")"
	case cleanName != "":
		return "(" + cleanName + ")"
	}
	return sanitizeInlineText(resourceID)
}

// providerIdentityFromInventory returns the complete read identity for one
// session from one inventory read.
//
// It delegates to SessionReadIdentity so the inventory lookup exists once. A
// second copy would let the two callers disagree about which row they read, and
// the disagreement would appear as a message naming one session while the read
// addressed another.
//
// The whole identity is returned rather than only the provider target and label,
// because a caller that accepted a provider session ID must address the row by the
// cluster resource ID that lookup resolved. Returning the parts separately would
// leave the caller holding the operator's token as if it were the routing identity.
func providerIdentityFromInventory(ctx context.Context, api CommandAPI, endpointID, resourceID string) SessionReadIdentityResult {
	return SessionReadIdentity(ctx, api, endpointID, resourceID)
}

// SessionReadIdentityResult is every fact one committed inventory row supplies
// to session-addressed reads and commands. ProviderTarget is opaque to the CLI.
//
// Found distinguishes an exact inventory row from the fallback that preserves the
// caller's token. ResourceID alone cannot make that distinction, because the
// fallback intentionally repeats the token unchanged. A standalone mutation uses
// Found to refuse an omitted generation locally instead of submitting a target the
// inventory never reported.
//
// ResourceID is the cluster resource ID of the row that was matched, which is the
// input unchanged when the input already was one. It is carried here because a
// caller that accepted a provider session ID must address the row by its cluster
// identity: the Endpoint resolves a target through the durable mapping, and only an
// opaque cluster ID can satisfy that lookup.
type SessionReadIdentityResult struct {
	Err               error
	Found             bool
	ResourceID        string
	ProviderSessionID string
	ProviderPID       int64
	ProviderTarget    string
	Generation        string
	Label             string
}

// SessionReadIdentity reads one session row once and returns its complete read identity.
//
// The cluster resource ID is matched first and the provider session ID second, so
// every caller accepts the identifier the operator can see without changing the
// precedence of the opaque form. The provider session ID is the identifier `list`
// renders, so a read that accepted only the opaque ID rejected the value the table
// had just shown; `model` documents both forms, and that mismatch surfaced there as
// a provider failure rather than as a rejected identifier.
//
// A token that matches no row, or that matches several rows, is returned unchanged
// rather than guessed. The Endpoint owns the judgment that a target does not exist,
// so a client-side miss must not become a client-side refusal, and silently picking
// one of several rows would address a session the token does not name.
func SessionReadIdentity(ctx context.Context, api CommandAPI, endpointID, resourceID string) SessionReadIdentityResult {
	fallback := SessionReadIdentityResult{ResourceID: resourceID, Label: sessionIdentityLabel("", "", resourceID)}
	if api == nil || endpointID == "" || resourceID == "" {
		return fallback
	}
	report, err := api.GetInventory(ctx, endpointID)
	if err != nil {
		fallback.Err = err
		return fallback
	}
	for _, session := range report.Sessions {
		if session.ClusterSessionID == resourceID {
			return SessionReadIdentityResult{
				Found:             true,
				ResourceID:        session.ClusterSessionID,
				ProviderSessionID: session.ProviderSessionID,
				ProviderPID:       session.ProviderPID,
				ProviderTarget:    session.ProviderTarget,
				Generation:        session.ProviderGeneration,
				Label:             sessionIdentityLabel(session.ProviderDisplayName, session.ProviderSessionID, resourceID),
			}
		}
	}
	var matched *protocol.Session
	for index := range report.Sessions {
		session := &report.Sessions[index]
		if session.ProviderSessionID == "" || session.ProviderSessionID != resourceID {
			continue
		}
		if matched != nil {
			return fallback
		}
		matched = session
	}
	if matched == nil {
		return fallback
	}
	return SessionReadIdentityResult{
		Found:             true,
		ResourceID:        matched.ClusterSessionID,
		ProviderSessionID: matched.ProviderSessionID,
		ProviderPID:       matched.ProviderPID,
		ProviderTarget:    matched.ProviderTarget,
		Generation:        matched.ProviderGeneration,
		Label:             sessionIdentityLabel(matched.ProviderDisplayName, matched.ProviderSessionID, matched.ClusterSessionID),
	}
}

// SessionIdentityLabelFromInventory renders the canonical expression of one
// session by looking it up in the committed inventory.
//
// It exists for the messages that carry only the opaque cluster resource ID, such
// as a model-catalog failure. The lookup happens only when such a message is
// about to be rendered, so a successful read gains no extra request.
func SessionIdentityLabelFromInventory(ctx context.Context, api CommandAPI, endpointID, resourceID string) string {
	return SessionReadIdentity(ctx, api, endpointID, resourceID).Label
}
