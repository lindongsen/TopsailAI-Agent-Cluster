// Package config loads process-bound Agent Cluster configuration.
package config

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"topsailai_agent_cluster/internal/protocol"
	"topsailai_agent_cluster/internal/security"
)

// AdapterConfig describes one Endpoint-local provider adapter.
type AdapterConfig struct {
	AdapterID    string                         `json:"adapter_id"`
	ProviderType string                         `json:"provider_type"`
	Command      string                         `json:"command"`
	Args         []string                       `json:"args"`
	TimeoutMS    int64                          `json:"timeout_ms"`
	Capabilities *protocol.CapabilityDescriptor `json:"capabilities,omitempty"`
}

// Config contains configuration shared by the command entry points.
type Config struct {
	Role                 string
	LogOutput            string
	LogPath              string
	LogMaxSize           int
	LogBackups           int
	LogMaxAge            int
	APIListenAddress     string
	ChannelListenAddress string
	DatabasePath         string
	AuthToken            string
	// EndpointExpiry is the Server-owned retention window for offline Endpoint records.
	EndpointExpiry time.Duration
	// CommandRetention is the Server-owned retention window for terminal command
	// records. A command row is the duplicate-detection evidence for its ID and
	// the Endpoint identity that retained command evidence protects, so purging
	// it is what lets an expired Endpoint metadata row be removed.
	CommandRetention time.Duration
	// EndpointDegradedRetention is the Server-owned window a degraded Endpoint is
	// retained before deletion. It is separate from EndpointExpiry because the two
	// answer different questions: EndpointExpiry decides when a disconnected
	// machine stops being usable, and this decides when the record of that machine
	// stops existing. Collapsing them into one window would delete the record at
	// the moment it became degraded, leaving no trace that the machine existed.
	EndpointDegradedRetention time.Duration
	// WriteLivenessBudget bounds how long the Server may keep running while the
	// database refuses every write. A zero value disables the watchdog, which is
	// the right choice only when the operator prefers a blocked Server to a
	// restarted one; a positive value ends the process instead of letting it serve
	// reads while silently discarding every state change.
	WriteLivenessBudget time.Duration
	// WriteLivenessInterval is how often the watchdog probes the database. It is
	// separate from the budget so a short probe interval can detect recovery
	// quickly without shortening the tolerance for a transient lock.
	WriteLivenessInterval time.Duration
	CommandAllowlistFile  string
	// CommandDir is the Endpoint-local working directory for a command.exec
	// request that carries no session target, which is the endpoint-scope form of
	// the operator `!` command. It exists because a session-scoped command takes
	// its directory from provider evidence, and endpoint scope has no session to
	// ask. An empty value disables the endpoint-scope form entirely: the Endpoint
	// refuses the request instead of falling back to its own process working
	// directory, because that directory is a location the operator never selected
	// and running there would be a silent wrong-place execution rather than a
	// visible failure. A configured value must be an absolute path to an existing
	// directory, and it is validated at startup so a mistake fails once instead of
	// on every command.
	CommandDir string
	// ProjectRoot is the Endpoint-local directory that bounds every folder a
	// remote project.add may register. An empty value disables project.add
	// entirely: the Endpoint refuses the request with project_root_unconfigured
	// instead of falling back to any default directory, because a default would
	// silently grant a remote caller the authority to register paths inside a
	// location no operator chose. A configured value must be an absolute path to
	// an existing directory, and it is validated at startup so a mistake fails
	// once instead of on every registration.
	//
	// The confinement decision is made on the resolved path, so a folder that
	// escapes through "..", an absolute path or a symlink is refused. The same
	// root is revalidated by the Provider immediately before it writes its
	// registry, so the Endpoint check and the registration cannot disagree.
	ProjectRoot string
	// PersonalizationFiles is the ordered list of Endpoint-local personalization
	// markdown files injected into every agent this Endpoint starts. An empty
	// value disables the feature entirely: the Endpoint injects nothing and the
	// Provider sends no prompt override, which is the fail-closed default and the
	// normal state of a node whose operator has written no personalization.
	//
	// The value is a list rather than one path because an endpoint may carry more
	// than one markdown file, and the list is comma-separated in the environment
	// exactly as the TopsailAI core prompt seam expects. Every entry must be an
	// absolute path to an existing regular file, and it is validated at startup so
	// a mistake fails once instead of on every launch.
	//
	// The order is the order the files are injected in, so it is preserved rather
	// than sorted: a list that is reordered silently changes which file the agent
	// reads first.
	PersonalizationFiles []string
	// EndpointAccessPolicyDir is the Endpoint-local directory holding one access
	// policy file per caller token. An empty value, or a directory that holds no
	// policy file, permits every caller, which keeps existing deployments
	// working. A directory that holds at least one policy file restricts every
	// caller to the tokens it lists.
	EndpointAccessPolicyDir string
	// ReplaceRequestFile is the Endpoint-local request document that activates one
	// Provider CLI version for one adapter. An empty value disables activation
	// entirely, which is the fail-closed default: an Endpoint that names no request
	// file cannot be asked to swap the program it runs.
	ReplaceRequestFile string
	ChannelAddress     string
	// ChannelAddresses is the ordered list of Server addresses the Endpoint
	// tries in turn. It exists because an Endpoint may be managed by one of
	// several independent Servers: when the first is unreachable the Endpoint
	// moves to the next instead of staying offline forever.
	//
	// Order is the contract. The first reachable address wins, so an operator
	// expresses preference by position rather than by a separate priority field.
	ChannelAddresses      []string
	ChannelDirection      string
	EndpointChannelListen string
	EndpointDialAddresses map[string]string
	// HeartbeatAckTimeout bounds how long one Endpoint heartbeat waits for the
	// Server's acknowledgement. A heartbeat that is not acknowledged is counted
	// as a failure, because sending alone only proves the local socket accepts
	// bytes, which stays true for a Server that has stopped reading.
	HeartbeatAckTimeout time.Duration
	// UnhealthyWindow is how long consecutive unacknowledged heartbeats must
	// accumulate before the Endpoint declares the Server unhealthy and closes the
	// connection. Closing makes the read fail, which lets the existing reconnect
	// path walk the configured address list from the first entry.
	UnhealthyWindow time.Duration
	// ChannelWriteTimeout bounds one Endpoint channel write. It exists because a
	// write to an unreachable peer otherwise blocks until the kernel gives up on
	// the path, which can take minutes; during that block no heartbeat is sent,
	// so the Server's liveness window expires the peer while the Endpoint is
	// still inside one write call. The bound must stay below UnhealthyWindow,
	// because a longer bound would let the Server expire the peer before the
	// write fails.
	ChannelWriteTimeout time.Duration
	// ChannelSlowWriteThreshold is the duration above which a completed channel
	// write is logged with its measured duration. It makes a slow-but-successful
	// write visible, so the next occurrence is explainable from the log alone
	// instead of from a send-queue inspection. Zero disables the report.
	ChannelSlowWriteThreshold time.Duration
	// ChannelHandshakeTimeout bounds one complete handshake attempt, covering
	// every step from the transport upgrade to the attach confirmation. It is
	// separate from ChannelWriteTimeout because a handshake decides whether a
	// candidate may become a peer at all: a stalled candidate is discarded rather
	// than retired, and nothing is installed yet, so the silent-peer sweep cannot
	// see it. A non-positive value falls back to the built-in default.
	ChannelHandshakeTimeout time.Duration
	// ChannelFailbackEnabled makes the Endpoint return to the first configured
	// Server address after that Server answers again. It is on by default
	// because an Endpoint that failed over to a secondary Server otherwise stays
	// there for the life of the process: the reconnect path only walks the
	// address list after the working link fails, so a recovered primary Server
	// never pulls the Endpoint back on its own. An operator who prefers the
	// Endpoint to stay on the Server it reached sets this to false.
	ChannelFailbackEnabled bool
	// ChannelFailbackInterval is how often the Endpoint probes the first
	// configured address while it is attached to another one. It is separate
	// from the enabled switch so the probe cadence can be tuned without
	// disabling the behaviour.
	ChannelFailbackInterval time.Duration
	// TLSSharedCertificate means every Endpoint presents the same Server
	// certificate, so the certificate no longer proves which Endpoint is
	// connecting. It is opt-in because that binding is a real security property.
	TLSSharedCertificate  bool
	ServerName            string
	EndpointID            string
	InstanceID            string
	TLSCAFile             string
	TLSCertificateFile    string
	TLSKeyFile            string
	TLSRevokedSerialsFile string
	// AuthMode selects how the Server authenticates an operator request. The
	// default is HMAC, so a signed deployment is the default rather than an
	// opt-in. Bearer stays available because an existing deployment must be able
	// to upgrade without a flag day, but it has to be selected explicitly: a
	// silent fallback would let an attacker downgrade a signed deployment by
	// omitting the signature.
	AuthMode string
	// SignatureWindow bounds how far a signed request timestamp may differ from
	// the verifier's clock. It is configurable because a fleet may contain a host
	// whose clock drifts, and a window that is too short turns that drift into an
	// authentication failure that looks like a wrong credential.
	SignatureWindow time.Duration
	// DetailMaxBytes bounds one provider detail document. It is Endpoint
	// configuration rather than a contract constant because a provider's session
	// record is provider detail: one provider's records may be far larger than
	// another's, and the operator who installed that provider is the one who knows
	// the right bound. A zero value means the protocol default applies.
	DetailMaxBytes int
	// TaskMaxBytes bounds one initial task on agent.start. It is Endpoint
	// configuration rather than a contract constant because how large a task a
	// deployment accepts is an operator decision: a fleet that dispatches task
	// documents needs a larger bound than one that dispatches one-line
	// instructions. A zero value means the protocol default applies.
	//
	// The Endpoint is the only authority for this bound. The CLI deliberately
	// prechecks at the contract ceiling instead of carrying its own setting, so
	// raising this value always takes effect rather than being refused earlier by
	// a client that was configured separately. Two independent switches for one
	// contract would drift, and the operator would read the stricter one as "the
	// setting did not work".
	TaskMaxBytes int
	// FollowTimeout bounds one streaming follow. It is Endpoint configuration
	// rather than a contract constant because how long an operator may watch a
	// tail is a deployment decision: a fleet that watches long-running agents
	// needs a longer bound than one that only tails short tasks. A zero value
	// falls back to the Adapter's own call timeout, so an Endpoint that
	// configures nothing keeps the previous behaviour instead of an unbounded
	// stream.
	FollowTimeout time.Duration
	Adapters      []AdapterConfig
}

// Channel direction values. The direction names which side dials, so a
// deployment can match whichever network path is actually reachable.
const (
	// DirectionEndpointInitiated means the Endpoint dials the Server.
	DirectionEndpointInitiated = "endpoint-initiated"
	// DirectionServerInitiated means the Server dials the Endpoint.
	DirectionServerInitiated = "server-initiated"
	// DirectionBidirectional means both sides dial at the same time. It covers a
	// deployment where neither side can be assumed reachable from the other, and
	// the two connections converge on the link installed last.
	DirectionBidirectional = "bidirectional"
)

// Defaults returns safe defaults for a command role.
func Defaults(role string) Config {
	databasePath := ".tmp/server.sqlite"
	if role == "agent-cluster-endpoint" {
		databasePath = ".tmp/endpoint.sqlite"
	}
	// A follow is a live tail, so its bound must be long enough to watch real work
	// and short enough that a forgotten tail cannot hold one of the eight follow
	// slots forever. Thirty minutes is the default. Leaving it at zero would fall
	// back to the one-shot call timeout, which is exactly the defect this field
	// exists to remove: every follow died at two minutes in the deployed
	// configuration while the operator was still watching.
	followTimeout := 30 * time.Minute
	// The default credential is a key_id.secret pair because the default
	// authentication mode is HMAC, which cannot use a bare secret. A default
	// token without a key_id would make the default mode unusable, so a Server
	// started with no configuration would exit at startup instead of serving.
	// Failback is on by default because the alternative is the state the
	// operator complained about: an Endpoint that failed over to a secondary
	// Server stays there after the primary recovers, and only a restart of the
	// secondary moves it back. The probe interval is long enough that a healthy
	// link is not disturbed and short enough that a recovered primary Server is
	// noticed within a minute.
	failbackInterval := 30 * time.Second
	return Config{Role: role, LogOutput: "stderr", LogMaxSize: 100, LogBackups: 10, LogMaxAge: 30, APIListenAddress: ":8080", ChannelListenAddress: ":8443", DatabasePath: databasePath, AuthToken: "development.key", EndpointExpiry: 24 * time.Hour, CommandRetention: 720 * time.Hour, EndpointDegradedRetention: 720 * time.Hour, FollowTimeout: followTimeout, WriteLivenessBudget: 2 * time.Minute, WriteLivenessInterval: 5 * time.Second, InstanceID: "default", ChannelDirection: DirectionEndpointInitiated, ServerName: "agent-cluster-server", HeartbeatAckTimeout: 3 * time.Second, UnhealthyWindow: 30 * time.Second, ChannelWriteTimeout: 10 * time.Second, ChannelSlowWriteThreshold: 2 * time.Second, ChannelHandshakeTimeout: 10 * time.Second, ChannelFailbackEnabled: true, ChannelFailbackInterval: failbackInterval, AuthMode: string(security.DefaultAuthMode), SignatureWindow: security.DefaultSignatureWindow}
}

// Load parses command-line flags and applies environment configuration.
func Load(args []string, role string) (Config, error) {
	cfg := Defaults(role)
	serverRole := role == "agent-cluster-server"
	endpointRole := role == "agent-cluster-endpoint"
	genericRole := !serverRole && !endpointRole

	if serverRole || genericRole {
		if value := os.Getenv("AGENT_CLUSTER_SERVER_API_LISTEN_ADDR"); value != "" {
			cfg.APIListenAddress = value
		}
		if value := os.Getenv("AGENT_CLUSTER_SERVER_CHANNEL_LISTEN_ADDR"); value != "" {
			cfg.ChannelListenAddress = value
		}
		if value := os.Getenv("AGENT_CLUSTER_SERVER_AUTH_TOKEN"); value != "" {
			cfg.AuthToken = value
		}
		if value := os.Getenv("AGENT_CLUSTER_SERVER_ENDPOINT_EXPIRY"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_SERVER_ENDPOINT_EXPIRY: %w", err)
			}
			cfg.EndpointExpiry = parsed
		}
		// The write-liveness bounds are read here rather than inside the watchdog so
		// the process boundary owns configuration, exactly as every other setting
		// does. A malformed duration is rejected at startup instead of silently
		// falling back to the default, because a watchdog that runs with an
		// unintended budget is indistinguishable from one that is disabled.
		if value := os.Getenv("AGENT_CLUSTER_SERVER_WRITE_LIVENESS_BUDGET"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_SERVER_WRITE_LIVENESS_BUDGET: %w", err)
			}
			cfg.WriteLivenessBudget = parsed
		}
		if value := os.Getenv("AGENT_CLUSTER_SERVER_WRITE_LIVENESS_INTERVAL"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_SERVER_WRITE_LIVENESS_INTERVAL: %w", err)
			}
			cfg.WriteLivenessInterval = parsed
		}
		if value := os.Getenv("AGENT_CLUSTER_SERVER_COMMAND_RETENTION"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_SERVER_COMMAND_RETENTION: %w", err)
			}
			cfg.CommandRetention = parsed
		}
		if value := os.Getenv("AGENT_CLUSTER_SERVER_ENDPOINT_DEGRADED_RETENTION"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_SERVER_ENDPOINT_DEGRADED_RETENTION: %w", err)
			}
			cfg.EndpointDegradedRetention = parsed
		}
		if value := os.Getenv("AGENT_CLUSTER_SERVER_ENDPOINT_DIAL_ADDRESSES"); value != "" {
			addresses, err := ParseDialAddresses(value)
			if err != nil {
				return Config{}, err
			}
			cfg.EndpointDialAddresses = addresses
		}
		if value := os.Getenv("AGENT_CLUSTER_SERVER_TLS_SHARED_CERTIFICATE"); value != "" {
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_SERVER_TLS_SHARED_CERTIFICATE: %w", err)
			}
			cfg.TLSSharedCertificate = parsed
		}
		// The Server verifies the operator credential, so it owns the Server
		// authentication mode and the window it will accept. A malformed value is
		// rejected at startup rather than falling back to the default, because a
		// verifier that silently runs a different mode than the operator configured
		// refuses every request for a reason nobody can see.
		if value := os.Getenv("AGENT_CLUSTER_SERVER_AUTH_MODE"); value != "" {
			parsed, err := security.ParseAuthMode(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_SERVER_AUTH_MODE: %w", err)
			}
			cfg.AuthMode = string(parsed)
		}
		if value := os.Getenv("AGENT_CLUSTER_SERVER_SIGNATURE_WINDOW"); value != "" {
			parsed, err := security.ParseSignatureWindow(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_SERVER_SIGNATURE_WINDOW: %w", err)
			}
			cfg.SignatureWindow = parsed
		}
		// The Server writes to the same channel the Endpoint writes to, so it needs
		// the same two bounds. Before this read existed only the Endpoint consumed
		// them, so an operator who configured a bound believed both directions were
		// bounded while every Server write stayed unbounded. The names carry the
		// Server prefix because each role owns its own value, exactly as the
		// Endpoint names do.
		if value := os.Getenv("AGENT_CLUSTER_SERVER_CHANNEL_WRITE_TIMEOUT"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_SERVER_CHANNEL_WRITE_TIMEOUT: %w", err)
			}
			cfg.ChannelWriteTimeout = parsed
		}
		if value := os.Getenv("AGENT_CLUSTER_SERVER_CHANNEL_SLOW_WRITE_THRESHOLD"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_SERVER_CHANNEL_SLOW_WRITE_THRESHOLD: %w", err)
			}
			cfg.ChannelSlowWriteThreshold = parsed
		}
		if value := os.Getenv("AGENT_CLUSTER_SERVER_CHANNEL_HANDSHAKE_TIMEOUT"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_SERVER_CHANNEL_HANDSHAKE_TIMEOUT: %w", err)
			}
			cfg.ChannelHandshakeTimeout = parsed
		}
	}
	if endpointRole || genericRole {
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_COMMAND_ALLOWLIST_FILE"); value != "" {
			cfg.CommandAllowlistFile = value
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_COMMAND_DIR"); value != "" {
			cfg.CommandDir = value
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_PROJECT_ROOT"); value != "" {
			cfg.ProjectRoot = value
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_PERSONALIZATION_FILES"); value != "" {
			cfg.PersonalizationFiles = splitList(value)
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_ACCESS_POLICY_DIR"); value != "" {
			cfg.EndpointAccessPolicyDir = value
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_REPLACE_REQUEST_FILE"); value != "" {
			cfg.ReplaceRequestFile = value
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_CHANNEL_ADDRESS"); value != "" {
			cfg.ChannelAddress = value
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_CHANNEL_ADDRESSES"); value != "" {
			cfg.ChannelAddresses = splitList(value)
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_CHANNEL_LISTEN_ADDR"); value != "" {
			cfg.EndpointChannelListen = value
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_HEARTBEAT_ACK_TIMEOUT"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_ENDPOINT_HEARTBEAT_ACK_TIMEOUT: %w", err)
			}
			cfg.HeartbeatAckTimeout = parsed
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW: %w", err)
			}
			cfg.UnhealthyWindow = parsed
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_CHANNEL_WRITE_TIMEOUT"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_ENDPOINT_CHANNEL_WRITE_TIMEOUT: %w", err)
			}
			cfg.ChannelWriteTimeout = parsed
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_CHANNEL_SLOW_WRITE_THRESHOLD"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_ENDPOINT_CHANNEL_SLOW_WRITE_THRESHOLD: %w", err)
			}
			cfg.ChannelSlowWriteThreshold = parsed
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_CHANNEL_HANDSHAKE_TIMEOUT"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_ENDPOINT_CHANNEL_HANDSHAKE_TIMEOUT: %w", err)
			}
			cfg.ChannelHandshakeTimeout = parsed
		}
		// Failback is Endpoint configuration because only the Endpoint knows
		// which Server it is attached to and which address it prefers. A
		// malformed value is rejected at startup instead of falling back to the
		// default, because an Endpoint running with an unintended failback
		// setting is indistinguishable from one the operator configured.
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_CHANNEL_FAILBACK_ENABLED"); value != "" {
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_ENDPOINT_CHANNEL_FAILBACK_ENABLED: %w", err)
			}
			cfg.ChannelFailbackEnabled = parsed
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_CHANNEL_FAILBACK_INTERVAL"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_ENDPOINT_CHANNEL_FAILBACK_INTERVAL: %w", err)
			}
			cfg.ChannelFailbackInterval = parsed
		}
		// The Endpoint verifies the endpoint-token, so it owns its own mode and
		// window. The two roles are separate processes, so one field pair serves
		// whichever role is running; a single process never verifies both
		// credentials.
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_AUTH_MODE"); value != "" {
			parsed, err := security.ParseAuthMode(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_ENDPOINT_AUTH_MODE: %w", err)
			}
			cfg.AuthMode = string(parsed)
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_SIGNATURE_WINDOW"); value != "" {
			parsed, err := security.ParseSignatureWindow(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_ENDPOINT_SIGNATURE_WINDOW: %w", err)
			}
			cfg.SignatureWindow = parsed
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_ID"); value != "" {
			cfg.EndpointID = value
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_INSTANCE_ID"); value != "" {
			cfg.InstanceID = value
		}
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_ADAPTERS"); value != "" {
			adapters, err := ParseAdapters(value)
			if err != nil {
				return Config{}, err
			}
			cfg.Adapters = adapters
		}
		// The detail bound is read here rather than inside the adapter so the
		// process boundary owns configuration, exactly as every other setting does.
		// A malformed value is rejected at startup instead of silently falling back
		// to the default, because an adapter running with an unintended bound is
		// indistinguishable from one the operator configured.
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_DETAIL_MAX_BYTES"); value != "" {
			parsed, err := strconv.Atoi(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_ENDPOINT_DETAIL_MAX_BYTES: %w", err)
			}
			cfg.DetailMaxBytes = parsed
		}
		// The task bound is read here for the same reason as the detail bound:
		// the process boundary owns configuration, and a malformed value is
		// rejected at startup instead of silently falling back to the default.
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_TASK_MAX_BYTES"); value != "" {
			parsed, err := strconv.Atoi(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_ENDPOINT_TASK_MAX_BYTES: %w", err)
			}
			cfg.TaskMaxBytes = parsed
		}
		// The follow budget is read here for the same reason as the detail bound:
		// the process boundary owns configuration. A malformed value is rejected
		// at startup instead of silently falling back, because an Endpoint
		// running with an unintended follow bound is indistinguishable from one
		// the operator configured.
		if value := os.Getenv("AGENT_CLUSTER_ENDPOINT_FOLLOW_TIMEOUT"); value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return Config{}, fmt.Errorf("parse AGENT_CLUSTER_ENDPOINT_FOLLOW_TIMEOUT: %w", err)
			}
			cfg.FollowTimeout = parsed
		}
	}
	if value := os.Getenv("AGENT_CLUSTER_DATABASE_PATH"); value != "" {
		cfg.DatabasePath = value
	}
	if value := os.Getenv("AGENT_CLUSTER_CHANNEL_DIRECTION"); value != "" {
		cfg.ChannelDirection = value
	}
	if value := os.Getenv("AGENT_CLUSTER_TLS_SERVER_NAME"); value != "" {
		cfg.ServerName = value
	}
	if value := os.Getenv("AGENT_CLUSTER_TLS_CA_FILE"); value != "" {
		cfg.TLSCAFile = value
	}
	if value := os.Getenv("AGENT_CLUSTER_TLS_CERTIFICATE_FILE"); value != "" {
		cfg.TLSCertificateFile = value
	}
	if value := os.Getenv("AGENT_CLUSTER_TLS_KEY_FILE"); value != "" {
		cfg.TLSKeyFile = value
	}
	if value := os.Getenv("AGENT_CLUSTER_TLS_REVOKED_SERIALS_FILE"); value != "" {
		cfg.TLSRevokedSerialsFile = value
	}
	if value := os.Getenv("AGENT_CLUSTER_LOG_OUTPUT"); value != "" {
		cfg.LogOutput = value
	}
	if value := os.Getenv("AGENT_CLUSTER_LOG_PATH"); value != "" {
		cfg.LogPath = value
	}
	applyIntEnv("AGENT_CLUSTER_LOG_MAX_SIZE_MB", &cfg.LogMaxSize)
	applyIntEnv("AGENT_CLUSTER_LOG_MAX_BACKUPS", &cfg.LogBackups)
	applyIntEnv("AGENT_CLUSTER_LOG_MAX_AGE_DAYS", &cfg.LogMaxAge)

	flags := flag.NewFlagSet(role, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	registerFlags(flags, &cfg, role)
	if err := flags.Parse(args); err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// registerFlags declares every option this role accepts.
//
// It is a separate function because two callers need the same declaration for
// different reasons: Load parses the arguments, and ValueOptionNames reports which
// options consume a following argument. Keeping one declaration means the reported
// set cannot drift from the parsed set, which is the failure a hand-written list
// would produce: a newly added option would be parsed correctly while a raw scan
// still treated its value as an option.
func registerFlags(flags *flag.FlagSet, cfg *Config, role string) {
	serverRole := role == "agent-cluster-server"
	endpointRole := role == "agent-cluster-endpoint"
	genericRole := !serverRole && !endpointRole

	flags.StringVar(&cfg.DatabasePath, "database-path", cfg.DatabasePath, "SQLite database path")
	flags.StringVar(&cfg.ChannelDirection, "channel-direction", cfg.ChannelDirection, "channel direction: endpoint-initiated, server-initiated or bidirectional")
	flags.StringVar(&cfg.ServerName, "server-name", cfg.ServerName, "expected Server certificate identity when the Endpoint accepts a connection")
	flags.StringVar(&cfg.TLSCAFile, "tls-ca-file", cfg.TLSCAFile, "TLS CA file")
	flags.StringVar(&cfg.TLSCertificateFile, "tls-certificate-file", cfg.TLSCertificateFile, "TLS certificate file")
	flags.StringVar(&cfg.TLSKeyFile, "tls-key-file", cfg.TLSKeyFile, "TLS key file")
	flags.StringVar(&cfg.TLSRevokedSerialsFile, "tls-revoked-serials-file", cfg.TLSRevokedSerialsFile, "revoked certificate serial file")
	flags.StringVar(&cfg.LogOutput, "log-output", cfg.LogOutput, "log destination: stderr or file")
	flags.StringVar(&cfg.LogPath, "log-path", cfg.LogPath, "log file path when file output is selected")
	flags.IntVar(&cfg.LogMaxSize, "log-max-size-mb", cfg.LogMaxSize, "maximum log file size in megabytes")
	flags.IntVar(&cfg.LogBackups, "log-max-backups", cfg.LogBackups, "maximum retained log backups")
	flags.IntVar(&cfg.LogMaxAge, "log-max-age-days", cfg.LogMaxAge, "maximum log backup age in days")
	if serverRole || genericRole {
		flags.StringVar(&cfg.APIListenAddress, "api-listen-addr", cfg.APIListenAddress, "Bearer-authenticated API listen address")
		flags.StringVar(&cfg.ChannelListenAddress, "channel-listen-addr", cfg.ChannelListenAddress, "mTLS channel listen address")
		flags.StringVar(&cfg.AuthToken, "auth-token", cfg.AuthToken, "pre-provisioned bearer token")
		flags.DurationVar(&cfg.EndpointExpiry, "endpoint-expiry", cfg.EndpointExpiry, "retention window for offline Endpoint records")
		flags.DurationVar(&cfg.CommandRetention, "command-retention", cfg.CommandRetention, "retention window for terminal command records")
		flags.DurationVar(&cfg.EndpointDegradedRetention, "endpoint-degraded-retention", cfg.EndpointDegradedRetention, "retention window for degraded Endpoint records")
		flags.DurationVar(&cfg.WriteLivenessBudget, "write-liveness-budget", cfg.WriteLivenessBudget, "how long the Server may run while the database refuses every write; zero disables the watchdog")
		flags.DurationVar(&cfg.WriteLivenessInterval, "write-liveness-interval", cfg.WriteLivenessInterval, "how often the write-liveness watchdog probes the database")
		flags.Func("endpoint-dial-addresses", "comma-separated endpoint_id=wss://address pairs the Server dials", func(value string) error {
			addresses, err := ParseDialAddresses(value)
			if err != nil {
				return err
			}
			cfg.EndpointDialAddresses = addresses
			return nil
		})
		flags.BoolVar(&cfg.TLSSharedCertificate, "tls-shared-certificate", cfg.TLSSharedCertificate, "every Endpoint presents the same Server certificate; the certificate no longer proves Endpoint identity")
	}
	if endpointRole || genericRole {
		flags.StringVar(&cfg.CommandAllowlistFile, "command-allowlist-file", cfg.CommandAllowlistFile, "Endpoint-global command allowlist file")
		flags.StringVar(&cfg.CommandDir, "command-dir", cfg.CommandDir, "Endpoint-local working directory for a command.exec request that carries no session target")
		flags.StringVar(&cfg.ProjectRoot, "project-root", cfg.ProjectRoot, "Endpoint-local directory that bounds every folder a remote project.add may register")
		flags.Func("personalization-files", "comma-separated absolute paths of the personalization markdown files injected into every agent this endpoint starts", func(value string) error {
			cfg.PersonalizationFiles = splitList(value)
			return nil
		})
		flags.StringVar(&cfg.EndpointAccessPolicyDir, "endpoint-access-policy-dir", cfg.EndpointAccessPolicyDir, "Endpoint-local directory holding one access policy file per caller token")
		flags.StringVar(&cfg.ReplaceRequestFile, "replace-request-file", cfg.ReplaceRequestFile, "Endpoint-local request document that activates one Provider CLI version for one adapter")
		flags.StringVar(&cfg.ChannelAddress, "channel-address", cfg.ChannelAddress, "Server WSS address the Endpoint dials")
		flags.Func("channel-addresses", "ordered Server WSS addresses the Endpoint tries in turn", func(value string) error {
			cfg.ChannelAddresses = splitList(value)
			return nil
		})
		flags.StringVar(&cfg.EndpointChannelListen, "endpoint-channel-listen-addr", cfg.EndpointChannelListen, "Endpoint mTLS channel listen address for server-initiated connections")
		flags.DurationVar(&cfg.HeartbeatAckTimeout, "heartbeat-ack-timeout", cfg.HeartbeatAckTimeout, "how long one Endpoint heartbeat waits for the Server acknowledgement")
		flags.DurationVar(&cfg.UnhealthyWindow, "unhealthy-window", cfg.UnhealthyWindow, "how long consecutive unacknowledged heartbeats accumulate before the Server is declared unhealthy")
		flags.StringVar(&cfg.EndpointID, "endpoint-id", cfg.EndpointID, "Endpoint identity")
		flags.StringVar(&cfg.InstanceID, "instance-id", cfg.InstanceID, "Endpoint instance identity")
		flags.IntVar(&cfg.DetailMaxBytes, "detail-max-bytes", cfg.DetailMaxBytes, "maximum accepted size of one provider detail document in bytes; zero uses the protocol default")
		flags.IntVar(&cfg.TaskMaxBytes, "task-max-bytes", cfg.TaskMaxBytes, "maximum accepted size of one agent.start task in bytes; zero uses the protocol default")
		flags.DurationVar(&cfg.FollowTimeout, "follow-timeout", cfg.FollowTimeout, "how long one streaming follow may run before it is stopped; zero uses the adapter call timeout")
		flags.BoolVar(&cfg.ChannelFailbackEnabled, "channel-failback-enabled", cfg.ChannelFailbackEnabled, "return to the first configured Server address after it answers again while attached to another Server")
		flags.DurationVar(&cfg.ChannelFailbackInterval, "channel-failback-interval", cfg.ChannelFailbackInterval, "how often the Endpoint probes the first configured Server address while attached to another one")
	}
	// The credential mode and window belong to whichever role verifies a
	// credential, so both roles register them. Registering them once outside the
	// role branches keeps one spelling for one setting instead of a Server flag
	// and an Endpoint flag that could drift apart.
	flags.StringVar(&cfg.AuthMode, "auth-mode", cfg.AuthMode, "credential authentication mode: hmac (default) or bearer")
	flags.DurationVar(&cfg.SignatureWindow, "signature-window", cfg.SignatureWindow, "how far a signed request timestamp may differ from the verifier clock")
	// The channel write budget belongs to whichever role writes on a channel, so
	// both roles register it. Registering it once outside the role branches keeps
	// one spelling for one setting, and it is also what makes the generic role
	// legal: a generic role enters both branches, so a per-branch registration
	// would define the same flag twice and panic.
	flags.DurationVar(&cfg.ChannelWriteTimeout, "channel-write-timeout", cfg.ChannelWriteTimeout, "how long one channel write may block before it fails and the connection is retired")
	flags.DurationVar(&cfg.ChannelSlowWriteThreshold, "channel-slow-write-threshold", cfg.ChannelSlowWriteThreshold, "duration above which a completed channel write is logged with its measured duration; zero disables the report")
	flags.DurationVar(&cfg.ChannelHandshakeTimeout, "channel-handshake-timeout", cfg.ChannelHandshakeTimeout, "how long one complete channel handshake attempt may take before the candidate connection is discarded")
}

// ValueOptionNames reports the options of one role that consume the following
// argument.
//
// A raw argument scan needs this set to avoid reading an option's value as an
// option of its own: "--tls-certificate-file -v" names a file called "-v", and a
// scan that ignored the value would answer a version request the operator never
// made. The set is derived from the same declaration Load parses, so a newly added
// option is covered without anyone remembering to update a second list.
//
// The role matters because the two daemons accept different options. Reporting the
// union would be safe but imprecise, and imprecision here means a Server would
// consume the argument after an Endpoint-only option it does not accept.
func ValueOptionNames(role string) map[string]bool {
	cfg := Defaults(role)
	flags := flag.NewFlagSet(role, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	registerFlags(flags, &cfg, role)

	names := make(map[string]bool)
	flags.VisitAll(func(one *flag.Flag) {
		// A boolean option never consumes the following argument, so its value
		// cannot be mistaken for an option. Every other kind does, including the
		// Func options above, which take exactly one argument.
		if _, isBoolean := one.Value.(interface{ IsBoolFlag() bool }); isBoolean {
			return
		}
		names[one.Name] = true
	})
	return names
}

// ParseDialAddresses parses endpoint_id=wss://address pairs the Server dials in
// the server-initiated direction. The address is operator configuration, never a
// remote payload, so a command can never choose where the Server connects.
func ParseDialAddresses(value string) (map[string]string, error) {
	result := make(map[string]string)
	for _, pair := range splitList(value) {
		endpointID, address, found := strings.Cut(pair, "=")
		endpointID = strings.TrimSpace(endpointID)
		address = strings.TrimSpace(address)
		if !found || endpointID == "" || address == "" {
			return nil, fmt.Errorf("dial address %q must be endpoint_id=address", pair)
		}
		if _, ok := result[endpointID]; ok {
			return nil, fmt.Errorf("dial address for endpoint %q is duplicated", endpointID)
		}
		result[endpointID] = address
	}
	return result, nil
}

// ParseAdapters validates the JSON adapter configuration supplied at the process boundary.
func ParseAdapters(value string) ([]AdapterConfig, error) {
	var adapters []AdapterConfig
	if err := json.Unmarshal([]byte(value), &adapters); err != nil {
		return nil, fmt.Errorf("parse AGENT_CLUSTER_ENDPOINT_ADAPTERS: %w", err)
	}
	// An empty list is valid and means the Endpoint is configured with no
	// Adapter. Such an Endpoint still starts, connects and reports health; it
	// simply advertises no resource and refuses every command, because there is
	// no Adapter to route to. Rejecting the empty list would make a
	// zero-Adapter node impossible to run, which is the state a fresh install
	// and a Provider CLI rollout both pass through.
	seen := make(map[string]struct{}, len(adapters))
	for i := range adapters {
		item := &adapters[i]
		if item.AdapterID == "" || item.ProviderType == "" || item.Command == "" {
			return nil, fmt.Errorf("adapter %d requires adapter_id, provider_type, and command", i)
		}
		if _, ok := seen[item.AdapterID]; ok {
			return nil, fmt.Errorf("adapter ID %q is duplicated", item.AdapterID)
		}
		seen[item.AdapterID] = struct{}{}
		if !filepath.IsAbs(item.Command) {
			return nil, fmt.Errorf("adapter %q command must be an absolute path", item.AdapterID)
		}
		if item.TimeoutMS <= 0 {
			return nil, fmt.Errorf("adapter %q timeout_ms must be positive", item.AdapterID)
		}
	}
	return adapters, nil
}

// validateCommandDir checks the endpoint-scope command working directory.
//
// An empty value is valid and disables the endpoint-scope form. A configured
// value must be absolute and must resolve to an existing directory, because the
// confinement check for command arguments is performed relative to this
// directory: a path that does not exist would make every command fail with a
// directory error that looks like a runtime fault instead of the configuration
// mistake it is. Symlinks are resolved so the directory the operator configured
// and the directory commands actually run in are the same fact.
func validateCommandDir(directory string) error {
	if directory == "" {
		return nil
	}
	if !filepath.IsAbs(directory) {
		return fmt.Errorf("command dir %q must be an absolute path", directory)
	}
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return fmt.Errorf("command dir %q does not resolve: %w", directory, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return fmt.Errorf("command dir %q cannot be inspected: %w", directory, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("command dir %q is not a directory", directory)
	}
	return nil
}

// validateProjectRoot checks the Endpoint-local project registration root.
//
// An empty value is valid and disables project.add. A configured value must be
// absolute and must resolve to an existing directory, because the confinement
// check for a registered folder is performed relative to this root: a path that
// does not exist would make every registration fail with a directory error that
// looks like a runtime fault instead of the configuration mistake it is.
// Symlinks are resolved so the root the operator configured and the root the
// confinement decision uses are the same fact.
func validateProjectRoot(directory string) error {
	if directory == "" {
		return nil
	}
	if !filepath.IsAbs(directory) {
		return fmt.Errorf("project root %q must be an absolute path", directory)
	}
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return fmt.Errorf("project root %q does not resolve: %w", directory, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return fmt.Errorf("project root %q cannot be inspected: %w", directory, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("project root %q is not a directory", directory)
	}
	return nil
}

// validatePersonalizationFiles checks the Endpoint-local personalization list.
//
// An empty list is valid and disables the feature, which is the fail-closed
// default and the normal state of a node whose operator wrote no personalization.
// Every configured entry must be an absolute path to an existing regular file,
// because the files are read by the TopsailAI core prompt seam at agent launch:
// a missing file raises FileNotFoundError while the agent process is starting,
// which surfaces as a launch failure that names neither this setting nor the
// file. Validating here turns that into one startup error that names both.
//
// Symlinks are resolved so the path the operator configured and the path the
// core seam opens are the same fact.
func validatePersonalizationFiles(files []string) error {
	for _, file := range files {
		if file == "" {
			return fmt.Errorf("personalization file must not be empty")
		}
		if !filepath.IsAbs(file) {
			return fmt.Errorf("personalization file %q must be an absolute path", file)
		}
		resolved, err := filepath.EvalSymlinks(file)
		if err != nil {
			return fmt.Errorf("personalization file %q does not resolve: %w", file, err)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return fmt.Errorf("personalization file %q cannot be inspected: %w", file, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("personalization file %q is not a regular file", file)
		}
	}
	return nil
}

// Validate checks configuration values before service initialization.
func (c Config) Validate() error {
	if c.LogOutput != "stderr" && c.LogOutput != "file" {
		return fmt.Errorf("invalid log output %q", c.LogOutput)
	}
	if c.LogOutput == "file" && c.LogPath == "" {
		return fmt.Errorf("log path is required for file output")
	}
	if c.LogMaxSize <= 0 || c.LogBackups < 0 || c.LogMaxAge < 0 {
		return fmt.Errorf("log rotation limits must be positive or zero where allowed")
	}
	if c.EndpointExpiry <= 0 {
		return fmt.Errorf("endpoint expiry must be positive")
	}
	if c.CommandRetention <= 0 {
		return fmt.Errorf("command retention must be positive")
	}
	if c.EndpointDegradedRetention <= 0 {
		return fmt.Errorf("endpoint degraded retention must be positive")
	}
	// A non-positive heartbeat bound would disable the Endpoint's only liveness
	// judgement, and a disabled judgement is indistinguishable from a healthy
	// Server. Rejecting it at startup keeps that failure visible instead of
	// letting the Endpoint stay attached to an unresponsive Server forever.
	if c.HeartbeatAckTimeout <= 0 {
		return fmt.Errorf("heartbeat acknowledgement timeout must be positive")
	}
	if c.UnhealthyWindow <= 0 {
		return fmt.Errorf("unhealthy window must be positive")
	}
	// A non-positive channel write bound would restore the original defect: a
	// blocked write would wait for the kernel's own timeout, so no heartbeat
	// would be sent and the Server would expire the peer while the Endpoint was
	// still inside one write call. A bound at or above the unhealthy window is
	// equally wrong, because the Server would decide the Endpoint is silent
	// before the write could fail, so the reconnect path would never run first.
	if c.ChannelWriteTimeout <= 0 {
		return fmt.Errorf("channel write timeout must be positive")
	}
	if c.ChannelWriteTimeout >= c.UnhealthyWindow {
		return fmt.Errorf("channel write timeout must be shorter than the unhealthy window, so a blocked write fails before the Server expires the peer")
	}
	// A negative slow-write threshold is a configuration mistake, not a request
	// to disable the report: zero is the documented way to disable it. Accepting
	// a negative value would report every write as slow, which turns a diagnostic
	// into noise on a healthy link.
	// A non-positive handshake bound would restore the unbounded handshake: a
	// candidate that completes the transport upgrade and then stops answering
	// would hold the attempt open, and nothing is installed yet so the silent-peer
	// sweep cannot see it. A bound at or above the unhealthy window is equally
	// wrong, because a candidate would outlive the liveness judgement that is
	// supposed to discard it.
	if c.ChannelHandshakeTimeout <= 0 {
		return fmt.Errorf("channel handshake timeout must be positive")
	}
	if c.ChannelHandshakeTimeout >= c.UnhealthyWindow {
		return fmt.Errorf("channel handshake timeout must be shorter than the unhealthy window, so a stalled candidate is discarded before the liveness judgement")
	}
	if c.ChannelSlowWriteThreshold < 0 {
		return fmt.Errorf("channel slow write threshold must not be negative")
	}
	// A non-positive failback interval would probe the preferred Server in a
	// tight loop, which turns a diagnostic into a load source on the very Server
	// it is watching. The switch is a boolean and needs no bound; the interval is
	// validated even when the switch is off, because a value that is wrong is a
	// configuration mistake whether or not it is currently in force.
	if c.ChannelFailbackInterval <= 0 {
		return fmt.Errorf("channel failback interval must be positive")
	}
	// A negative write-liveness budget is a configuration mistake, not a request to
	// disable the watchdog: zero is the documented way to disable it. Accepting a
	// negative value would make the watchdog fire on the first probe, which looks
	// like a database fault rather than the misconfiguration it is.
	if c.WriteLivenessBudget < 0 {
		return fmt.Errorf("write liveness budget must not be negative")
	}
	// A non-positive interval would make the watchdog probe in a tight loop, which
	// turns a diagnostic into a load source on the very database it is watching.
	if c.WriteLivenessInterval <= 0 {
		return fmt.Errorf("write liveness interval must be positive")
	}
	// The endpoint-scope command directory is validated here rather than at first
	// execution, because a wrong value is a configuration mistake and the operator
	// who made it is looking at startup output. An empty value is valid and means
	// the endpoint-scope form is disabled. A relative path is rejected because it
	// would resolve against the process working directory, which is exactly the
	// implicit location this setting exists to replace.
	if err := validateCommandDir(c.CommandDir); err != nil {
		return err
	}
	// The project root is validated here for the same reason as the command
	// directory: a wrong value is a configuration mistake, and the operator who
	// made it is looking at startup output. An empty value is valid and means
	// project.add is disabled, which is the fail-closed default.
	if err := validateProjectRoot(c.ProjectRoot); err != nil {
		return err
	}
	// The personalization list is validated here for the same reason: the files
	// are opened by the core prompt seam at agent launch, so a missing or
	// non-regular entry would surface as a launch failure that names neither the
	// setting nor the file. An empty list is valid and disables the feature.
	if err := validatePersonalizationFiles(c.PersonalizationFiles); err != nil {
		return err
	}
	switch c.ChannelDirection {
	case DirectionEndpointInitiated, DirectionServerInitiated, DirectionBidirectional:
	default:
		return fmt.Errorf("invalid channel direction %q", c.ChannelDirection)
	}
	// An unrecognized authentication mode must fail at startup, because the
	// verifier refuses every request when it cannot resolve a mode. Rejecting it
	// here names the setting, while the runtime refusal would look like a wrong
	// credential.
	if _, err := security.ParseAuthMode(c.AuthMode); err != nil {
		return err
	}
	// A non-positive window would reject every signed request, and an oversized
	// one would make a captured signature replayable for that whole period.
	if c.SignatureWindow <= 0 || c.SignatureWindow > security.MaxSignatureWindow {
		return fmt.Errorf("signature window must be positive and at most %s", security.MaxSignatureWindow)
	}
	// A negative detail bound is a configuration mistake, not a request to use the
	// default: zero is the documented way to ask for the default. Accepting a
	// negative value would make the adapter reject every provider document, which
	// looks like a provider fault rather than the misconfiguration it is. A bound
	// above the contract ceiling is refused for the same reason the ceiling exists:
	// the transport could never carry a document that large, so the setting would
	// appear to work while every read failed at the transport instead.
	if c.DetailMaxBytes < 0 {
		return fmt.Errorf("detail max bytes must not be negative")
	}
	if c.DetailMaxBytes > protocol.MaxDetailCeilingBytes {
		return fmt.Errorf("detail max bytes must be at most %d", protocol.MaxDetailCeilingBytes)
	}
	// The task bound is validated against the contract ceiling for the same
	// reason: the task travels as one argv value, so a bound above the ceiling
	// could never be satisfied and every launch would fail at exec while the
	// setting appeared to work.
	if c.TaskMaxBytes < 0 {
		return fmt.Errorf("task max bytes must not be negative")
	}
	if c.TaskMaxBytes > protocol.MaxInitialTaskCeilingBytes {
		return fmt.Errorf("task max bytes must be at most %d", protocol.MaxInitialTaskCeilingBytes)
	}
	// A negative follow budget is a configuration mistake, not a request to use
	// the fallback: zero is the documented way to ask for the adapter call
	// timeout. Accepting a negative value would make every follow end
	// immediately, which looks like a provider fault rather than the
	// misconfiguration it is.
	if c.FollowTimeout < 0 {
		return fmt.Errorf("follow timeout must not be negative")
	}
	return nil
}

// splitList splits a comma-separated value and drops empty entries.
func splitList(value string) []string {
	parts := strings.Split(value, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

func applyIntEnv(name string, target *int) {
	value := os.Getenv(name)
	if value == "" {
		return
	}
	parsed, err := strconv.Atoi(value)
	if err == nil {
		*target = parsed
	}
}
