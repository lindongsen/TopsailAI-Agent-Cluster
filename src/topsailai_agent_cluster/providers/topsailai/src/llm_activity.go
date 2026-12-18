package main

import (
	"encoding/json"
	"math"
)

// llmActivityFact is the Provider-neutral activity summary carried in session attributes.
// Every pointer preserves the distinction between an unavailable measurement and measured zero.
type llmActivityFact struct {
	RequestsPerMinute  *int   `json:"requests_per_minute,omitempty"`
	RequestP95MS       *int64 `json:"request_p95_ms,omitempty"`
	RequestFailures5M  *int   `json:"request_failures_5m,omitempty"`
	ToolCallFailures5M *int   `json:"tool_call_failures_5m,omitempty"`
	ContentMistakes5M  *int   `json:"content_mistakes_5m,omitempty"`
	ObservedAtMS       int64  `json:"observed_at_ms"`
}

const (
	llmStatsMaxCount      = 10000000
	llmStatsMaxDurationMS = 3600000
	statsStateAvailable   = "available"
)

type workspaceLLMRequestStat struct {
	State                 string   `json:"state"`
	RequestsPerMinute     *int     `json:"requests_per_minute"`
	RequestDurationP95Sec *float64 `json:"request_duration_p95_sec"`
	RequestFailures5M     *int     `json:"request_failures_5m"`
	ContentMistakes5M     *int     `json:"content_mistakes_5m"`
}

type workspaceToolStat struct {
	State              string `json:"state"`
	ToolCallFailures5M *int   `json:"tool_call_failures_5m"`
}

// llmActivity maps the statistic blocks already present in one workspace-list row.
// A malformed or unavailable block is ignored independently, so one row cannot fail
// discovery and one bad block cannot hide valid measurements from the other block.
func (p *provider) llmActivity(item workspaceItem) *llmActivityFact {
	fact := llmActivityFact{ObservedAtMS: p.now().UnixMilli()}
	measured := false
	if stat, ok := decodeLLMRequestStat(item.LLMRequestStat); ok {
		if value, valid := boundedCount(stat.RequestsPerMinute); valid {
			fact.RequestsPerMinute = value
			measured = true
		}
		if value, valid := durationMilliseconds(stat.RequestDurationP95Sec); valid {
			fact.RequestP95MS = value
			measured = true
		}
		if value, valid := boundedCount(stat.RequestFailures5M); valid {
			fact.RequestFailures5M = value
			measured = true
		}
		if value, valid := boundedCount(stat.ContentMistakes5M); valid {
			fact.ContentMistakes5M = value
			measured = true
		}
	}
	if stat, ok := decodeToolStat(item.ToolStat); ok {
		if value, valid := boundedCount(stat.ToolCallFailures5M); valid {
			fact.ToolCallFailures5M = value
			measured = true
		}
	}
	if !measured {
		return nil
	}
	return &fact
}

// decodeLLMRequestStat accepts only a measured block and isolates malformed JSON to this row.
func decodeLLMRequestStat(document json.RawMessage) (workspaceLLMRequestStat, bool) {
	var stat workspaceLLMRequestStat
	if len(document) == 0 || string(document) == "null" || json.Unmarshal(document, &stat) != nil {
		return stat, false
	}
	return stat, stat.State == statsStateAvailable
}

// decodeToolStat accepts only a measured block and isolates malformed JSON to this row.
func decodeToolStat(document json.RawMessage) (workspaceToolStat, bool) {
	var stat workspaceToolStat
	if len(document) == 0 || string(document) == "null" || json.Unmarshal(document, &stat) != nil {
		return stat, false
	}
	return stat, stat.State == statsStateAvailable
}

// boundedCount copies one valid optional count so the output never aliases input storage.
func boundedCount(value *int) (*int, bool) {
	if value == nil || *value < 0 || *value > llmStatsMaxCount {
		return nil, false
	}
	copied := *value
	return &copied, true
}

// durationMilliseconds converts one valid optional seconds measurement to milliseconds.
func durationMilliseconds(value *float64) (*int64, bool) {
	if value == nil || math.IsNaN(*value) || math.IsInf(*value, 0) || *value < 0 {
		return nil, false
	}
	milliseconds := int64(math.Round(*value * 1000))
	if milliseconds > llmStatsMaxDurationMS {
		return nil, false
	}
	return &milliseconds, true
}
