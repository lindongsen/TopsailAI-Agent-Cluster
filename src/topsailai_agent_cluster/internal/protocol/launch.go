package protocol

// Project is one provider-managed directory registered on an Endpoint.
//
// ProjectID is the required opaque Cluster identity minted by the Endpoint.
// Name and Path are provider observations and are never used as Cluster authority.
type Project struct {
	ProjectID string `json:"project_id"`
	Name      string `json:"name"`
	Path      string `json:"path"`
}

// LaunchQuery selects one optional launch-profile Adapter; empty selects the catalog.
type LaunchQuery struct {
	AdapterID string `json:"adapter_id,omitempty"`
}

// LaunchHandler identifies a configured, start-capable adapter and its revision.
type LaunchHandler struct {
	AdapterID       string `json:"adapter_id"`
	LaunchProfileID string `json:"launch_profile_id"`
	DisplayName     string `json:"display_name"`
	Revision        string `json:"revision"`
}

// LaunchOptions carries bounded launch-profile handler results with explicit failures.
type LaunchOptions struct {
	Handlers  []LaunchHandler `json:"handlers"`
	ErrorCode string          `json:"error_code,omitempty"`
}

// Standard launch-catalog error codes. They are provider-neutral: an adapter maps
// its own vocabulary onto these values and keeps provider detail local.
//
// A catalog query sends an empty adapter identifier, so the endpoint never answers
// unknown_launch_handler here: that code is reserved for a query that names one
// adapter and finds it unconfigured. An endpoint with no start-capable adapter
// answers with an empty handler list and an empty code instead, which the caller
// reports as a configuration fact rather than as an empty catalog.
const (
	// LaunchUnsupported means no configured adapter can start an agent, so the
	// catalog cannot be answered at all. It is reported instead of an empty
	// catalog, because an empty catalog would read as "this machine offers no
	// launch profile", which is a different claim.
	LaunchUnsupported = "unsupported"
	// LaunchProviderError means the adapter's provider call failed while reading
	// the catalog, so the machine's state is unknown rather than empty.
	LaunchProviderError = "provider_error"
	// LaunchUnknownHandler means a query named one adapter that is not configured.
	// A catalog read never produces it, because it names no adapter.
	LaunchUnknownHandler = "unknown_launch_handler"
)
const MaxProjects = 1000
const MaxProjectBytes = 256 << 10
const MaxInitialTaskBytes = 8192
