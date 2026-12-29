package protocol

import (
	"strings"
	"testing"
)

func validInventory() InventoryReport {
	return InventoryReport{SchemaVersion: "v1", SourceGeneration: "g1", SnapshotRevision: 1, ObservedAtMS: 1, ReportComplete: true, CollectionStatus: CollectionSucceeded, Adapters: []AdapterSummary{{AdapterID: "a1", ProviderType: "test", DataKnown: true}}, Sessions: []Session{{ClusterSessionID: "s1", AdapterID: "a1"}}}
}

// TestLLMActivityAcceptsMeasuredComponentsAndRejectsAnEmptyOne proves each
// component is an independent measurement and that the bounds are enforced.
//
// A rate and a p95 can be present in any combination, because one tracker can
// have issued requests while completing no sample, and a p95 of zero is a real
// measurement. Only a summary that measured neither component is not an
// observation, and it must be refused rather than rendered.
func TestLLMActivityAcceptsMeasuredComponentsAndRejectsAnEmptyOne(t *testing.T) {
	rate := func(value int) *int { return &value }
	p95 := func(value int64) *int64 { return &value }
	valid := []LLMActivity{
		{RequestsPerMinute: rate(0), ObservedAtMS: 1},
		{RequestsPerMinute: rate(3), RequestP95MS: p95(18200), ObservedAtMS: 1},
		{RequestP95MS: p95(0), ObservedAtMS: 1},
		{RequestsPerMinute: rate(MaxRequestsPerMinute), RequestP95MS: p95(MaxRequestP95MS), ObservedAtMS: 1},
		{RequestFailures5M: rate(0), ToolCallFailures5M: rate(3), ContentMistakes5M: rate(MaxLLMFailureCount), ObservedAtMS: 1},
	}
	for _, activity := range valid {
		if !activity.Valid() {
			t.Errorf("valid summary refused: %+v", activity)
		}
	}
	invalid := []LLMActivity{
		{ObservedAtMS: 1},
		{RequestsPerMinute: rate(3)},
		{RequestsPerMinute: rate(-1), ObservedAtMS: 1},
		{RequestsPerMinute: rate(MaxRequestsPerMinute + 1), ObservedAtMS: 1},
		{RequestP95MS: p95(-1), ObservedAtMS: 1},
		{RequestP95MS: p95(MaxRequestP95MS + 1), ObservedAtMS: 1},
		{RequestFailures5M: rate(-1), ObservedAtMS: 1},
		{ToolCallFailures5M: rate(MaxLLMFailureCount + 1), ObservedAtMS: 1},
		{ContentMistakes5M: rate(-1), ObservedAtMS: 1},
	}
	for _, activity := range invalid {
		if activity.Valid() {
			t.Errorf("invalid summary accepted: %+v", activity)
		}
	}
}

// TestInventoryValidationRejectsAnInvalidLLMActivitySummary proves the inventory
// validator refuses a summary that could not have been a measurement, and that an
// absent summary stays valid. An absent summary is the provider saying it did not
// measure this session, which is a normal answer rather than a defect.
func TestInventoryValidationRejectsAnInvalidLLMActivitySummary(t *testing.T) {
	report := validInventory()
	if err := report.Validate(); err != nil {
		t.Fatalf("absent summary rejected: %v", err)
	}
	report.Sessions[0].LLMActivity = &LLMActivity{ObservedAtMS: 1}
	if err := report.Validate(); err == nil {
		t.Fatal("an empty summary was accepted")
	}
	rate := 3
	report.Sessions[0].LLMActivity = &LLMActivity{RequestsPerMinute: &rate, ObservedAtMS: 1}
	if err := report.Validate(); err != nil {
		t.Fatalf("valid summary rejected: %v", err)
	}
}

func TestInventoryValidation(t *testing.T) {
	if err := validInventory().Validate(); err != nil {
		t.Fatalf("valid inventory rejected: %v", err)
	}
	cases := []InventoryReport{
		func() InventoryReport { r := validInventory(); r.Adapters[0].AdapterID = ""; return r }(),
		func() InventoryReport { r := validInventory(); r.Sessions[0].AdapterID = "missing"; return r }(),
		func() InventoryReport {
			r := validInventory()
			r.Adapters = append(r.Adapters, r.Adapters[0])
			return r
		}(),
		func() InventoryReport { r := validInventory(); r.ReportComplete = false; return r }(),
	}
	for _, report := range cases {
		if err := report.Validate(); err == nil {
			t.Errorf("invalid inventory accepted: %+v", report)
		}
	}
}

// TestInventoryValidationBoundsTheSessionModelName proves a reported model name
// stays inside the one bound the model registry also applies, and that an
// absent name remains a valid observation. An oversized value is refused rather
// than truncated, because a cut name would be presented as a real model.
func TestInventoryValidationBoundsTheSessionModelName(t *testing.T) {
	report := validInventory()
	if err := report.Validate(); err != nil {
		t.Fatalf("absent model name rejected: %v", err)
	}
	report.Sessions[0].ModelName = strings.Repeat("m", MaxSessionModelNameBytes)
	if err := report.Validate(); err != nil {
		t.Fatalf("model name at the bound rejected: %v", err)
	}
	report.Sessions[0].ModelName = strings.Repeat("m", MaxSessionModelNameBytes+1)
	if err := report.Validate(); err == nil {
		t.Fatal("an oversized model name was accepted")
	}
}

// TestInventoryValidationBoundsTheSessionTurnRuntime proves a reported turn
// runtime stays inside the accepted bounds, and that an absent value remains a
// valid observation. A negative or impossible duration is refused rather than
// rendered, because a table showing an impossible number is worse than one
// showing that the value was not measured.
func TestInventoryValidationBoundsTheSessionTurnRuntime(t *testing.T) {
	report := validInventory()
	if err := report.Validate(); err != nil {
		t.Fatalf("absent turn runtime rejected: %v", err)
	}
	zero := int64(0)
	report.Sessions[0].CurrentTurnMS = &zero
	if err := report.Validate(); err != nil {
		t.Fatalf("a measured zero turn runtime rejected: %v", err)
	}
	bound := int64(MaxSessionTurnRuntimeMS)
	report.Sessions[0].CurrentTurnMS = &bound
	if err := report.Validate(); err != nil {
		t.Fatalf("turn runtime at the bound rejected: %v", err)
	}
	negative := int64(-1)
	report.Sessions[0].CurrentTurnMS = &negative
	if err := report.Validate(); err == nil {
		t.Fatal("a negative turn runtime was accepted")
	}
	oversized := int64(MaxSessionTurnRuntimeMS + 1)
	report.Sessions[0].CurrentTurnMS = &oversized
	if err := report.Validate(); err == nil {
		t.Fatal("an oversized turn runtime was accepted")
	}
}
