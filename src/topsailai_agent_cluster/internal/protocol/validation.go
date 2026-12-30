package protocol

import "fmt"

// Validate checks the structural invariants of an inventory report.
func (r InventoryReport) Validate() error {
	if r.SchemaVersion == "" || r.SourceGeneration == "" || r.SnapshotRevision < 1 || r.ObservedAtMS < 1 {
		return fmt.Errorf("inventory identity and revision are required")
	}
	if r.CollectionStatus != CollectionSucceeded && r.CollectionStatus != CollectionPartial && r.CollectionStatus != CollectionFailed && r.CollectionStatus != CollectionUnknown {
		return fmt.Errorf("invalid collection status %q", r.CollectionStatus)
	}
	if !r.ReportComplete && r.CollectionStatus == CollectionSucceeded {
		return fmt.Errorf("successful inventory must be complete")
	}
	seen := make(map[string]struct{}, len(r.Adapters))
	for _, adapter := range r.Adapters {
		if adapter.AdapterID == "" || adapter.ProviderType == "" {
			return fmt.Errorf("adapter identity is required")
		}
		if _, exists := seen[adapter.AdapterID]; exists {
			return fmt.Errorf("duplicate adapter %q", adapter.AdapterID)
		}
		seen[adapter.AdapterID] = struct{}{}
	}
	for _, session := range r.Sessions {
		if session.ClusterSessionID == "" || session.AdapterID == "" {
			return fmt.Errorf("session identity and adapter are required")
		}
		if _, exists := seen[session.AdapterID]; !exists {
			return fmt.Errorf("session references unknown adapter %q", session.AdapterID)
		}
		// A reported LLM summary that is present must be a measurement inside the
		// accepted bounds. An out-of-range rate or duration is refused here rather
		// than rendered, because a table showing an impossible number is worse than
		// a table showing that the value was not measured.
		if session.LLMActivity != nil && !session.LLMActivity.Valid() {
			return fmt.Errorf("session %q has an invalid llm activity summary", session.ClusterSessionID)
		}
		// A reported model name must stay inside the one bound the model registry
		// also applies, so a session column and a catalog entry cannot disagree
		// about how long a model name may be. An oversized value is refused rather
		// than truncated, because a cut name would be presented as a real model.
		if len(session.ModelName) > MaxSessionModelNameBytes {
			return fmt.Errorf("session %q model name exceeds %d bytes", session.ClusterSessionID, MaxSessionModelNameBytes)
		}
		// A reported turn runtime must be a measurement inside the accepted
		// bounds. A negative or impossible duration is refused here rather than
		// rendered, because a table showing an impossible number is worse than a
		// table showing that the value was not measured.
		if session.CurrentTurnMS != nil && (*session.CurrentTurnMS < 0 || *session.CurrentTurnMS > MaxSessionTurnRuntimeMS) {
			return fmt.Errorf("session %q turn runtime %d ms is outside 0..%d", session.ClusterSessionID, *session.CurrentTurnMS, MaxSessionTurnRuntimeMS)
		}
	}
	return nil
}
