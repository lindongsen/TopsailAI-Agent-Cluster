// Package tui provides the provider-neutral operator terminal client.
package tui

import (
	"fmt"
	"sort"
	"strings"

	"topsailai_agent_cluster/internal/protocol"
)

// SessionRow is the stable list representation rendered by the TUI.
type SessionRow struct {
	No                       int    `json:"-"`
	EndpointID               string `json:"endpoint_id"`
	AdapterID                string `json:"adapter_id"`
	EndpointLabel            string `json:"-"`
	AdapterLabel             string `json:"-"`
	ClusterSessionID         string `json:"cluster_session_id"`
	ProviderSessionID        string `json:"provider_session_id,omitempty"`
	ProviderDisplayName      string `json:"provider_display_name,omitempty"`
	ProviderSessionQualifier string `json:"provider_session_qualifier,omitempty"`
	ProviderProjectWorkspace string `json:"provider_project_workspace,omitempty"`
	ProviderGeneration       string `json:"provider_generation"`
	// ProviderTarget is opaque Provider-owned addressing evidence retained for
	// row-backed actions. It is not a rendered table or JSON-list column.
	ProviderTarget string `json:"-"`
	State          string `json:"state"`
	Stale          bool   `json:"stale"`
	Unknown        bool   `json:"unknown"`
	// Unverified marks a session the provider listed but whose liveness it could
	// not verify, so no generation was reported. Such a session is reported as
	// unknown rather than dropped, and only resume may address it. The flag is
	// derived from state_reason so the row, the info detail and the refusal
	// message can name the subset; the status summary line deliberately does not,
	// because it reports the reported state only.
	Unverified       bool   `json:"unverified,omitempty"`
	LastSuccessAtMS  *int64 `json:"last_success_at_ms,omitempty"`
	CollectionStatus string `json:"collection_status"`
	// Drive is the bounded controller summary reported by the provider. A nil
	// value means the provider reported no driver observation, which is not a
	// confirmed absence of a controller.
	Drive *protocol.DriveSummary `json:"drive,omitempty"`
	// Messages carries the message counts the provider reported for this session
	// in the inventory. A nil value means the provider did not measure them, which
	// is not a count of zero: a session with no live process has no counts to
	// report. It is populated from the persisted inventory only, so rendering a
	// table never reads a provider.
	Messages *protocol.MessageCounts `json:"messages,omitempty"`
	// LLMActivity carries the LLM request activity reported in the inventory. A
	// nil value means the provider did not measure it, which is not a rate of
	// zero. It is populated from the persisted inventory only, so rendering a
	// table never reads a provider.
	LLMActivity *protocol.LLMActivity `json:"llm_activity,omitempty"`
	// ModelName carries the bounded model name the provider resolved for this
	// session, preferring the runtime observation over the metafile record. An
	// empty value means the provider reported no model name, which is not a
	// model called "-"; it renders as a dash. It is populated from the persisted
	// inventory only, so rendering a table never reads a provider.
	ModelName string `json:"model_name,omitempty"`
	// CurrentTurnMS carries the current turn runtime the provider reported for
	// this session, in milliseconds. A nil value means no turn was open or the
	// provider could not measure it, which is not a turn that just started: it
	// renders as a dash. It is populated from the persisted inventory only, so
	// rendering a table never reads a provider.
	CurrentTurnMS *int64 `json:"current_turn_ms,omitempty"`
}

// stateNoSessions is the placeholder state of a row that stands for an Endpoint
// with no sessions to show. It is not a session state: no session exists, so the
// row carries no session identity and cannot be addressed. It is a named value
// rather than a literal because the row is produced here and coloured in
// table.go, and two spellings of one value would let the colour silently fall
// back to the default the moment the text changed.
const stateNoSessions = "no sessions"

// ListRows converts endpoint reports into a deterministic session list.
func ListRows(endpoints []protocol.Endpoint, reports map[string]protocol.InventoryReport, filter string) []SessionRow {
	rows := make([]SessionRow, 0)
	for _, endpoint := range endpoints {
		if filter != "" && endpoint.EndpointID != filter {
			continue
		}
		// Retained inventory from a disconnected Endpoint is historical, not current.
		endpointStale := endpoint.ConnectionState != "" && endpoint.ConnectionState != "online"
		report, ok := reports[endpoint.EndpointID]
		if !ok {
			rows = append(rows, SessionRow{EndpointID: endpoint.EndpointID, EndpointLabel: endpointLabel(endpoint), State: stateNoSessions, Stale: endpointStale, CollectionStatus: "unknown"})
			continue
		}
		freshness := make(map[string]protocol.AdapterSummary, len(report.Adapters))
		for _, adapter := range report.Adapters {
			freshness[adapter.AdapterID] = adapter
		}
		if len(report.Sessions) == 0 {
			lastSuccess := endpointLastSuccess(report)
			rows = append(rows, SessionRow{EndpointID: endpoint.EndpointID, EndpointLabel: endpointLabel(endpoint), State: stateNoSessions, Stale: endpointStale, CollectionStatus: report.CollectionStatus, LastSuccessAtMS: lastSuccess})
		}
		for _, session := range report.Sessions {
			adapter := freshness[session.AdapterID]
			rows = append(rows, SessionRow{
				EndpointID:               endpoint.EndpointID,
				EndpointLabel:            endpointLabel(endpoint),
				AdapterID:                session.AdapterID,
				AdapterLabel:             adapterLabel(adapter),
				ClusterSessionID:         session.ClusterSessionID,
				ProviderSessionID:        session.ProviderSessionID,
				ProviderDisplayName:      session.ProviderDisplayName,
				ProviderSessionQualifier: session.ProviderSessionQualifier,
				ProviderProjectWorkspace: session.ProviderProjectWorkspace,
				ProviderGeneration:       session.ProviderGeneration,
				ProviderTarget:           session.ProviderTarget,
				State:                    session.State,
				Stale:                    adapter.Stale || endpointStale,
				Unknown:                  !adapter.DataKnown,
				Unverified:               session.StateReason == protocol.StateReasonLivenessUnverified,
				LastSuccessAtMS:          adapter.LastSuccessAtMS,
				CollectionStatus:         adapter.CollectionStatus,
				Drive:                    session.Drive,
				Messages:                 session.Messages,
				LLMActivity:              session.LLMActivity,
				ModelName:                session.ModelName,
				CurrentTurnMS:            session.CurrentTurnMS,
			})
		}
	}
	return rows
}

// Detail is the stable show representation for one endpoint or session.
type Detail struct {
	Endpoint       protocol.Endpoint             `json:"endpoint"`
	Session        *protocol.Session             `json:"session,omitempty"`
	Inventory      protocol.InventoryReport      `json:"inventory"`
	Capabilities   protocol.CapabilityDescriptor `json:"capabilities"`
	CommandHistory []map[string]any              `json:"command_history"`
	Unavailable    []string                      `json:"unavailable,omitempty"`
}

// FindSession locates a session by ID and returns its endpoint report.
// The cluster resource ID is matched first across every endpoint, then the
// provider session ID, so the identifier an operator reads in the list is
// usable as input without changing the precedence of the existing form.
func FindSession(id string, endpoints []protocol.Endpoint, reports map[string]protocol.InventoryReport) (protocol.Endpoint, protocol.InventoryReport, *protocol.Session, error) {
	for _, endpoint := range endpoints {
		report, ok := reports[endpoint.EndpointID]
		if !ok {
			continue
		}
		if endpoint.EndpointID == id {
			return endpoint, report, nil, nil
		}
		for index := range report.Sessions {
			if report.Sessions[index].ClusterSessionID == id {
				return endpoint, report, &report.Sessions[index], nil
			}
		}
	}
	var matchedEndpoint protocol.Endpoint
	var matchedReport protocol.InventoryReport
	var matchedSession *protocol.Session
	for _, endpoint := range endpoints {
		report, ok := reports[endpoint.EndpointID]
		if !ok {
			continue
		}
		for index := range report.Sessions {
			if report.Sessions[index].ProviderSessionID == "" || report.Sessions[index].ProviderSessionID != id {
				continue
			}
			if matchedSession != nil {
				return protocol.Endpoint{}, protocol.InventoryReport{}, nil, fmt.Errorf("multiple sessions match provider session ID %q; use the cluster session ID or a row number", id)
			}
			matchedEndpoint = endpoint
			matchedReport = report
			matchedSession = &report.Sessions[index]
		}
	}
	if matchedSession != nil {
		return matchedEndpoint, matchedReport, matchedSession, nil
	}
	// A hostname is matched last, so every existing form keeps its precedence.
	// The list renders the hostname in the ENDPOINT column, so an operator who
	// copies that cell must be able to use it here; without this the identifier
	// the table shows is not the identifier this lookup accepts, and the failure
	// reads as "the endpoint does not exist" while the row is on screen.
	//
	// An ambiguous hostname is refused rather than resolved to the first match,
	// because two machines can share a hostname and picking one would address a
	// machine the operator did not name. The wording matches the history resolver
	// so both surfaces describe the same condition the same way.
	hostMatches := make([]protocol.Endpoint, 0, 2)
	for _, endpoint := range endpoints {
		if endpoint.Hostname != "" && endpoint.Hostname == id {
			hostMatches = append(hostMatches, endpoint)
		}
	}
	switch len(hostMatches) {
	case 1:
		report, ok := reports[hostMatches[0].EndpointID]
		if !ok {
			return protocol.Endpoint{}, protocol.InventoryReport{}, nil, fmt.Errorf("endpoint %q has no committed inventory", hostMatches[0].EndpointID)
		}
		return hostMatches[0], report, nil, nil
	case 0:
	default:
		sort.Slice(hostMatches, func(i, j int) bool { return hostMatches[i].EndpointID < hostMatches[j].EndpointID })
		ids := make([]string, len(hostMatches))
		for i, endpoint := range hostMatches {
			ids[i] = endpoint.EndpointID
		}
		return protocol.Endpoint{}, protocol.InventoryReport{}, nil, fmt.Errorf("hostname %q matches several endpoints (%s); pass the endpoint ID instead", id, strings.Join(ids, ", "))
	}
	return protocol.Endpoint{}, protocol.InventoryReport{}, nil, fmt.Errorf("endpoint or session %q was not found", id)
}

// StatusLabel maps durable evidence to conservative operator wording.
func StatusLabel(status protocol.CommandStatus, receipt protocol.ExecutionReceipt) string {
	if status == protocol.StatusUnconfirmed {
		return "delivery unconfirmed, effect unknown"
	}
	if receipt.DeliveryBoundary == protocol.DeliverySignalSent && !receipt.ExitConfirmed {
		return "stop request sent"
	}
	switch status {
	case protocol.StatusAdmitted:
		return "server received"
	case protocol.StatusDispatched:
		return "request delivered"
	case protocol.StatusEndpointAdmitted:
		return "endpoint received"
	case protocol.StatusExecuting:
		if receipt.EffectCertainty == protocol.EffectUnknown {
			return "effect unknown"
		}
		return "executing"
	case protocol.StatusFinished:
		return "confirmed result"
	case protocol.StatusRejected, protocol.StatusFailed:
		return "failed"
	default:
		return string(status)
	}
}

func endpointLastSuccess(report protocol.InventoryReport) *int64 {
	var latest *int64
	for _, adapter := range report.Adapters {
		if adapter.LastSuccessAtMS != nil && (latest == nil || *adapter.LastSuccessAtMS > *latest) {
			v := *adapter.LastSuccessAtMS
			latest = &v
		}
	}
	return latest
}

func endpointLabel(endpoint protocol.Endpoint) string {
	if endpoint.Hostname != "" {
		return endpoint.Hostname
	}
	if endpoint.DisplayName != "" {
		return endpoint.DisplayName
	}
	return endpoint.EndpointID
}

func adapterLabel(adapter protocol.AdapterSummary) string {
	if adapter.ProviderType != "" {
		return adapter.ProviderType
	}
	return adapter.AdapterID
}
