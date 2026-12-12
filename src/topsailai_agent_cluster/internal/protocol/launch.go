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

// Initial-task bounds.
//
// The task travels to the Provider as one argv value, "--task=<text>"
// (providers/topsailai/src/mutation_argv.go), so the real ceiling is the kernel's
// MAX_ARG_STRLEN, not any Cluster budget. Measured on this host: a bare argv
// string of 131066 bytes is accepted and 131072 is E2BIG, which leaves 131064
// usable bytes after the "--task=" prefix.
//
// The default is 64 KiB because a task is a document an operator writes, and the
// previous 8192 was an arbitrary choice with no constraint behind it: it used six
// percent of the argv ceiling and forced operators to split ordinary task
// descriptions. The ceiling is 96 KiB rather than the argv maximum because the
// remaining 32 KiB is headroom for the prefix and for any future wrapper, and a
// bound above the argv maximum would be unsatisfiable: the operator would raise
// it, the setting would appear to work, and every launch would fail at exec.
const (
	// DefaultMaxInitialTaskBytes is the bound used when a process configures none.
	DefaultMaxInitialTaskBytes = 64 << 10
	// MaxInitialTaskCeilingBytes is the largest bound any process may configure.
	MaxInitialTaskCeilingBytes = 96 << 10
	// MaxInitialTaskBytes is the default bound, kept as the name every existing
	// caller already uses so the contract keeps one spelling.
	MaxInitialTaskBytes = DefaultMaxInitialTaskBytes
)
