package config

import (
	"testing"
	"time"
)

func TestDefaultsAndLoad(t *testing.T) {
	defaults := Defaults("test")
	if defaults.Role != "test" || defaults.LogOutput != "stderr" || defaults.LogMaxSize != 100 {
		t.Fatalf("unexpected defaults: %+v", defaults)
	}
	loaded, err := Load([]string{"-log-output", "file", "-log-path", "/tmp/agent-cluster-test.log"}, "test")
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if loaded.LogOutput != "file" || loaded.LogPath == "" {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}
}

func TestValidateRejectsInvalidConfiguration(t *testing.T) {
	cases := []Config{
		{LogOutput: "syslog"},
		{LogOutput: "file"},
		{LogOutput: "stderr", LogMaxSize: 0},
		{LogOutput: "stderr", LogMaxSize: 1, LogBackups: -1},
	}
	for _, cfg := range cases {
		if err := cfg.Validate(); err == nil {
			t.Errorf("Validate accepted invalid config: %+v", cfg)
		}
	}
}

func TestRoleDefaultsUseOwnedDatabase(t *testing.T) {
	if got := Defaults("agent-cluster-server").DatabasePath; got != ".tmp/server.sqlite" {
		t.Fatalf("server database path = %q", got)
	}
	if got := Defaults("agent-cluster-endpoint").DatabasePath; got != ".tmp/endpoint.sqlite" {
		t.Fatalf("endpoint database path = %q", got)
	}
}

func TestLoadIgnoresMalformedForeignRoleEnvironment(t *testing.T) {
	t.Setenv("AGENT_CLUSTER_ENDPOINT_ADAPTERS", "{")
	if _, err := Load(nil, "agent-cluster-server"); err != nil {
		t.Fatalf("server parsed Endpoint adapter configuration: %v", err)
	}
	t.Setenv("AGENT_CLUSTER_ENDPOINT_ADAPTERS", "")
	t.Setenv("AGENT_CLUSTER_SERVER_ENDPOINT_DIAL_ADDRESSES", "invalid")
	if _, err := Load(nil, "agent-cluster-endpoint"); err != nil {
		t.Fatalf("Endpoint parsed Server dial configuration: %v", err)
	}
}

func TestLoadRejectsMalformedOwnedRoleEnvironment(t *testing.T) {
	t.Setenv("AGENT_CLUSTER_ENDPOINT_ADAPTERS", "{")
	if _, err := Load(nil, "agent-cluster-endpoint"); err == nil {
		t.Fatal("Endpoint accepted malformed adapter configuration")
	}
	t.Setenv("AGENT_CLUSTER_ENDPOINT_ADAPTERS", "")
	t.Setenv("AGENT_CLUSTER_SERVER_ENDPOINT_DIAL_ADDRESSES", "invalid")
	if _, err := Load(nil, "agent-cluster-server"); err == nil {
		t.Fatal("Server accepted malformed dial configuration")
	}
}

func TestServerEnvironmentNamesConfigure(t *testing.T) {
	t.Setenv("AGENT_CLUSTER_SERVER_API_LISTEN_ADDR", "new-api")
	t.Setenv("AGENT_CLUSTER_SERVER_CHANNEL_LISTEN_ADDR", "new-channel")
	t.Setenv("AGENT_CLUSTER_SERVER_AUTH_TOKEN", "new-token")
	t.Setenv("AGENT_CLUSTER_SERVER_ENDPOINT_DIAL_ADDRESSES", "new=wss://new")
	t.Setenv("AGENT_CLUSTER_SERVER_TLS_SHARED_CERTIFICATE", "true")
	t.Setenv("AGENT_CLUSTER_TLS_SERVER_NAME", "new-name")
	cfg, err := Load(nil, "agent-cluster-server")
	if err != nil {
		t.Fatalf("load Server configuration: %v", err)
	}
	if cfg.APIListenAddress != "new-api" || cfg.ChannelListenAddress != "new-channel" || cfg.AuthToken != "new-token" {
		t.Fatalf("Server names did not configure the API: %+v", cfg)
	}
	if cfg.EndpointDialAddresses["new"] != "wss://new" || !cfg.TLSSharedCertificate || cfg.ServerName != "new-name" {
		t.Fatalf("Server names did not configure the channel: %+v", cfg)
	}
}

// TestServerDeprecatedEnvironmentNamesAreIgnored pins the removal of the
// compatibility fallback. A deprecated name must not configure anything, so an
// operator who still exports one gets the documented default instead of a
// silently different behaviour.
func TestServerDeprecatedEnvironmentNamesAreIgnored(t *testing.T) {
	t.Setenv("AGENT_CLUSTER_API_LISTEN_ADDR", "old-api")
	t.Setenv("AGENT_CLUSTER_CHANNEL_LISTEN_ADDR", "old-channel")
	t.Setenv("AGENT_CLUSTER_AUTH_TOKEN", "old-token")
	t.Setenv("AGENT_CLUSTER_ENDPOINT_DIAL_ADDRESSES", "old=wss://old")
	t.Setenv("AGENT_CLUSTER_TLS_SHARED_CERTIFICATE", "true")
	t.Setenv("AGENT_CLUSTER_SERVER_NAME", "old-name")
	cfg, err := Load(nil, "agent-cluster-server")
	if err != nil {
		t.Fatalf("load Server configuration: %v", err)
	}
	defaults := Defaults("agent-cluster-server")
	if cfg.APIListenAddress != defaults.APIListenAddress || cfg.ChannelListenAddress != defaults.ChannelListenAddress || cfg.AuthToken != defaults.AuthToken {
		t.Fatalf("deprecated Server names configured the API: %+v", cfg)
	}
	if len(cfg.EndpointDialAddresses) != 0 || cfg.TLSSharedCertificate || cfg.ServerName != defaults.ServerName {
		t.Fatalf("deprecated Server names configured the channel: %+v", cfg)
	}
}

func TestEndpointEnvironmentNamesConfigure(t *testing.T) {
	newAdapters := `[ {"adapter_id":"new","provider_type":"fixture","command":"/bin/echo","timeout_ms":1} ]`
	t.Setenv("AGENT_CLUSTER_ENDPOINT_CHANNEL_ADDRESS", "wss://new")
	t.Setenv("AGENT_CLUSTER_ENDPOINT_INSTANCE_ID", "new-instance")
	t.Setenv("AGENT_CLUSTER_ENDPOINT_ADAPTERS", newAdapters)
	t.Setenv("AGENT_CLUSTER_ENDPOINT_COMMAND_ALLOWLIST_FILE", "/new/allowlist")
	cfg, err := Load(nil, "agent-cluster-endpoint")
	if err != nil {
		t.Fatalf("load Endpoint configuration: %v", err)
	}
	if cfg.ChannelAddress != "wss://new" || cfg.InstanceID != "new-instance" || len(cfg.Adapters) != 1 || cfg.Adapters[0].AdapterID != "new" {
		t.Fatalf("Endpoint names did not configure the channel: %+v", cfg)
	}
	if cfg.CommandAllowlistFile != "/new/allowlist" {
		t.Fatalf("Endpoint names did not configure the files: %+v", cfg)
	}
}

// TestEndpointDeprecatedEnvironmentNamesAreIgnored pins the removal of the
// compatibility fallback for the Endpoint role.
func TestEndpointDeprecatedEnvironmentNamesAreIgnored(t *testing.T) {
	t.Setenv("AGENT_CLUSTER_CHANNEL_ADDRESS", "wss://old")
	t.Setenv("AGENT_CLUSTER_INSTANCE_ID", "old-instance")
	t.Setenv("AGENT_CLUSTER_ADAPTERS", `[ {"adapter_id":"old","provider_type":"fixture","command":"/bin/echo","timeout_ms":1} ]`)
	t.Setenv("AGENT_CLUSTER_COMMAND_ALLOWLIST_FILE", "/old/allowlist")
	cfg, err := Load(nil, "agent-cluster-endpoint")
	if err != nil {
		t.Fatalf("load Endpoint configuration: %v", err)
	}
	defaults := Defaults("agent-cluster-endpoint")
	if cfg.ChannelAddress != defaults.ChannelAddress || cfg.InstanceID != defaults.InstanceID || len(cfg.Adapters) != 0 {
		t.Fatalf("deprecated Endpoint names configured the channel: %+v", cfg)
	}
	if cfg.CommandAllowlistFile != defaults.CommandAllowlistFile {
		t.Fatalf("deprecated Endpoint names configured the files: %+v", cfg)
	}
}

func TestServerEndpointExpiryConfiguration(t *testing.T) {
	if got := Defaults("agent-cluster-server").EndpointExpiry; got != 24*time.Hour {
		t.Fatalf("default Endpoint expiry = %s", got)
	}
	t.Setenv("AGENT_CLUSTER_SERVER_ENDPOINT_EXPIRY", "7m30s")
	cfg, err := Load([]string{"--endpoint-expiry", "9m"}, "agent-cluster-server")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.EndpointExpiry != 9*time.Minute {
		t.Fatalf("flag did not override environment: %s", cfg.EndpointExpiry)
	}
}

func TestServerEndpointExpiryRejectsInvalidValues(t *testing.T) {
	for _, value := range []string{"invalid", "0s", "-1m"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("AGENT_CLUSTER_SERVER_ENDPOINT_EXPIRY", value)
			if _, err := Load(nil, "agent-cluster-server"); err == nil {
				t.Fatalf("accepted Endpoint expiry %q", value)
			}
		})
	}
}

func TestEndpointIgnoresServerEndpointExpiry(t *testing.T) {
	t.Setenv("AGENT_CLUSTER_SERVER_ENDPOINT_EXPIRY", "invalid")
	if _, err := Load(nil, "agent-cluster-endpoint"); err != nil {
		t.Fatalf("Endpoint parsed Server expiry: %v", err)
	}
}

func TestServerEndpointDegradedRetentionConfiguration(t *testing.T) {
	if got := Defaults("agent-cluster-server").EndpointDegradedRetention; got != 720*time.Hour {
		t.Fatalf("default degraded retention = %s, want 720h", got)
	}
	t.Setenv("AGENT_CLUSTER_SERVER_ENDPOINT_DEGRADED_RETENTION", "7m30s")
	cfg, err := Load([]string{"--endpoint-degraded-retention", "9m"}, "agent-cluster-server")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.EndpointDegradedRetention != 9*time.Minute {
		t.Fatalf("flag did not override environment: %s", cfg.EndpointDegradedRetention)
	}
}

func TestServerEndpointDegradedRetentionRejectsInvalidValues(t *testing.T) {
	for _, value := range []string{"invalid", "0s", "-1m"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("AGENT_CLUSTER_SERVER_ENDPOINT_DEGRADED_RETENTION", value)
			if _, err := Load(nil, "agent-cluster-server"); err == nil {
				t.Fatalf("accepted degraded retention %q", value)
			}
		})
	}
}

func TestEndpointIgnoresServerEndpointDegradedRetention(t *testing.T) {
	t.Setenv("AGENT_CLUSTER_SERVER_ENDPOINT_DEGRADED_RETENTION", "invalid")
	if _, err := Load(nil, "agent-cluster-endpoint"); err != nil {
		t.Fatalf("Endpoint parsed Server degraded retention: %v", err)
	}
}

func TestEndpointHeartbeatLivenessConfiguration(t *testing.T) {
	defaults := Defaults("agent-cluster-endpoint")
	if defaults.HeartbeatAckTimeout != 3*time.Second {
		t.Fatalf("default heartbeat acknowledgement timeout = %s, want 3s", defaults.HeartbeatAckTimeout)
	}
	if defaults.UnhealthyWindow != 30*time.Second {
		t.Fatalf("default unhealthy window = %s, want 30s", defaults.UnhealthyWindow)
	}
	t.Setenv("AGENT_CLUSTER_ENDPOINT_HEARTBEAT_ACK_TIMEOUT", "7s")
	t.Setenv("AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW", "45s")
	cfg, err := Load([]string{"--heartbeat-ack-timeout", "2s", "--unhealthy-window", "90s"}, "agent-cluster-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HeartbeatAckTimeout != 2*time.Second {
		t.Fatalf("flag did not override the acknowledgement timeout: %s", cfg.HeartbeatAckTimeout)
	}
	if cfg.UnhealthyWindow != 90*time.Second {
		t.Fatalf("flag did not override the unhealthy window: %s", cfg.UnhealthyWindow)
	}
}

func TestEndpointHeartbeatLivenessRejectsNonPositiveValues(t *testing.T) {
	// A non-positive bound would disable the Endpoint's only liveness judgement,
	// and a disabled judgement looks exactly like a healthy Server. Each case is
	// rejected at load time so the failure is visible at startup.
	cases := []struct {
		name     string
		variable string
		value    string
	}{
		{"ack timeout zero", "AGENT_CLUSTER_ENDPOINT_HEARTBEAT_ACK_TIMEOUT", "0s"},
		{"ack timeout negative", "AGENT_CLUSTER_ENDPOINT_HEARTBEAT_ACK_TIMEOUT", "-1s"},
		{"ack timeout malformed", "AGENT_CLUSTER_ENDPOINT_HEARTBEAT_ACK_TIMEOUT", "invalid"},
		{"unhealthy window zero", "AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW", "0s"},
		{"unhealthy window negative", "AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW", "-1s"},
		{"unhealthy window malformed", "AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW", "invalid"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Setenv(testCase.variable, testCase.value)
			if _, err := Load(nil, "agent-cluster-endpoint"); err == nil {
				t.Fatalf("accepted %s=%q", testCase.variable, testCase.value)
			}
		})
	}
}

func TestValidateRejectsNonPositiveHeartbeatBounds(t *testing.T) {
	// Validate is the last gate before service initialization, so it must reject
	// the same values Load rejects. A caller that builds a Config directly would
	// otherwise start an Endpoint with the liveness rule silently disabled.
	base := Defaults("agent-cluster-endpoint")
	zeroAck := base
	zeroAck.HeartbeatAckTimeout = 0
	if err := zeroAck.Validate(); err == nil {
		t.Fatal("Validate accepted a zero acknowledgement timeout")
	}
	zeroWindow := base
	zeroWindow.UnhealthyWindow = 0
	if err := zeroWindow.Validate(); err == nil {
		t.Fatal("Validate accepted a zero unhealthy window")
	}
}

func TestEndpointDetailBoundConfiguration(t *testing.T) {
	// Zero is the documented way to ask for the protocol default, so the default
	// configuration must carry zero rather than a copied constant. Copying the
	// constant here would make the default a second source of truth that could
	// drift from the protocol value the adapter actually resolves.
	defaults := Defaults("agent-cluster-endpoint")
	if defaults.DetailMaxBytes != 0 {
		t.Fatalf("default detail bound = %d, want 0 so the protocol default applies", defaults.DetailMaxBytes)
	}
	t.Setenv("AGENT_CLUSTER_ENDPOINT_DETAIL_MAX_BYTES", "2097152")
	cfg, err := Load(nil, "agent-cluster-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DetailMaxBytes != 2097152 {
		t.Fatalf("environment did not configure the detail bound: %d", cfg.DetailMaxBytes)
	}
	// A flag must win over the environment, because the flag is the more specific
	// declaration and the precedence rule is shared with every other setting.
	cfg, err = Load([]string{"--detail-max-bytes", "1048576"}, "agent-cluster-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DetailMaxBytes != 1048576 {
		t.Fatalf("flag did not override the detail bound: %d", cfg.DetailMaxBytes)
	}
}

func TestEndpointDetailBoundRejectsInvalidValues(t *testing.T) {
	// A negative bound is a configuration mistake rather than a request for the
	// default, and a bound above the ceiling could never be carried by the
	// transport. Both are rejected at load time so the operator sees the mistake
	// at startup instead of as a provider fault on the first read.
	cases := []struct {
		name  string
		value string
	}{
		{"negative", "-1"},
		{"above ceiling", "2097153"},
		{"malformed", "invalid"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Setenv("AGENT_CLUSTER_ENDPOINT_DETAIL_MAX_BYTES", testCase.value)
			if _, err := Load(nil, "agent-cluster-endpoint"); err == nil {
				t.Fatalf("accepted AGENT_CLUSTER_ENDPOINT_DETAIL_MAX_BYTES=%q", testCase.value)
			}
		})
	}
}

func TestValidateRejectsInvalidDetailBound(t *testing.T) {
	// Validate is the last gate before service initialization, so a caller that
	// builds a Config directly must be refused for the same values Load refuses.
	base := Defaults("agent-cluster-endpoint")
	negative := base
	negative.DetailMaxBytes = -1
	if err := negative.Validate(); err == nil {
		t.Fatal("Validate accepted a negative detail bound")
	}
	aboveCeiling := base
	aboveCeiling.DetailMaxBytes = 2097153
	if err := aboveCeiling.Validate(); err == nil {
		t.Fatal("Validate accepted a detail bound above the contract ceiling")
	}
	atCeiling := base
	atCeiling.DetailMaxBytes = 2097152
	if err := atCeiling.Validate(); err != nil {
		t.Fatalf("Validate rejected the ceiling itself: %v", err)
	}
}

// TestEndpointTaskBoundConfiguration proves the task bound is configurable and
// that the configuration cannot escape the contract.
//
// The default must stay zero so the protocol default applies, exactly as the
// detail bound does: copying the constant here would make the default a second
// source of truth that drifts from the value the adapter resolves. The ceiling
// case is asserted too, because a bound above it could never be carried by the
// Provider argv and would fail as a provider fault instead of a startup error.
func TestEndpointTaskBoundConfiguration(t *testing.T) {
	defaults := Defaults("agent-cluster-endpoint")
	if defaults.TaskMaxBytes != 0 {
		t.Fatalf("default task bound = %d, want 0 so the protocol default applies", defaults.TaskMaxBytes)
	}
	t.Setenv("AGENT_CLUSTER_ENDPOINT_TASK_MAX_BYTES", "70000")
	cfg, err := Load(nil, "agent-cluster-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TaskMaxBytes != 70000 {
		t.Fatalf("environment did not configure the task bound: %d", cfg.TaskMaxBytes)
	}
	cfg, err = Load([]string{"--task-max-bytes", "50000"}, "agent-cluster-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TaskMaxBytes != 50000 {
		t.Fatalf("flag did not override the task bound: %d", cfg.TaskMaxBytes)
	}
}

// TestEndpointTaskBoundRejectsInvalidValues proves a bad task bound is refused at
// load time rather than becoming a provider fault on the first start.
func TestEndpointTaskBoundRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name  string
		value string
	}{
		{"negative", "-1"},
		{"above ceiling", "98305"},
		{"malformed", "invalid"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Setenv("AGENT_CLUSTER_ENDPOINT_TASK_MAX_BYTES", testCase.value)
			if _, err := Load(nil, "agent-cluster-endpoint"); err == nil {
				t.Fatalf("accepted AGENT_CLUSTER_ENDPOINT_TASK_MAX_BYTES=%q", testCase.value)
			}
		})
	}
}

// TestValidateRejectsInvalidTaskBound proves Validate refuses the same values Load
// refuses, so a caller that builds a Config directly cannot bypass the ceiling.
func TestValidateRejectsInvalidTaskBound(t *testing.T) {
	base := Defaults("agent-cluster-endpoint")
	negative := base
	negative.TaskMaxBytes = -1
	if err := negative.Validate(); err == nil {
		t.Fatal("Validate accepted a negative task bound")
	}
	aboveCeiling := base
	aboveCeiling.TaskMaxBytes = 98305
	if err := aboveCeiling.Validate(); err == nil {
		t.Fatal("Validate accepted a task bound above the contract ceiling")
	}
	atCeiling := base
	atCeiling.TaskMaxBytes = 98304
	if err := atCeiling.Validate(); err != nil {
		t.Fatalf("Validate rejected the ceiling itself: %v", err)
	}
}

func TestEndpointChannelWriteBoundConfiguration(t *testing.T) {
	// The write bound exists so a blocked write fails before the Server's
	// liveness window expires the peer. The defaults therefore have to satisfy
	// that ordering, not merely be positive: a default at or above the unhealthy
	// window would restore the original defect on every deployment that never
	// configures the value.
	defaults := Defaults("agent-cluster-endpoint")
	if defaults.ChannelWriteTimeout != 10*time.Second {
		t.Fatalf("default channel write timeout = %s, want 10s", defaults.ChannelWriteTimeout)
	}
	if defaults.ChannelSlowWriteThreshold != 2*time.Second {
		t.Fatalf("default channel slow write threshold = %s, want 2s", defaults.ChannelSlowWriteThreshold)
	}
	if defaults.ChannelWriteTimeout >= defaults.UnhealthyWindow {
		t.Fatalf("default write timeout %s is not shorter than the unhealthy window %s", defaults.ChannelWriteTimeout, defaults.UnhealthyWindow)
	}
	t.Setenv("AGENT_CLUSTER_ENDPOINT_CHANNEL_WRITE_TIMEOUT", "8s")
	t.Setenv("AGENT_CLUSTER_ENDPOINT_CHANNEL_SLOW_WRITE_THRESHOLD", "1500ms")
	cfg, err := Load([]string{"--channel-write-timeout", "5s", "--channel-slow-write-threshold", "500ms"}, "agent-cluster-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	// The flag must win over the environment, because the flag is the more
	// specific declaration and that precedence is shared with every setting.
	if cfg.ChannelWriteTimeout != 5*time.Second {
		t.Fatalf("flag did not override the channel write timeout: %s", cfg.ChannelWriteTimeout)
	}
	if cfg.ChannelSlowWriteThreshold != 500*time.Millisecond {
		t.Fatalf("flag did not override the channel slow write threshold: %s", cfg.ChannelSlowWriteThreshold)
	}
}

func TestEndpointChannelWriteBoundRejectsUnsafeValues(t *testing.T) {
	// Each case is a value that would leave the defect in place or make the
	// diagnostic useless, so each must be refused at startup rather than
	// silently accepted.
	base := Defaults("agent-cluster-endpoint")
	zero := base
	zero.ChannelWriteTimeout = 0
	if err := zero.Validate(); err == nil {
		t.Fatal("Validate accepted a zero channel write timeout, which restores the unbounded write")
	}
	negative := base
	negative.ChannelWriteTimeout = -time.Second
	if err := negative.Validate(); err == nil {
		t.Fatal("Validate accepted a negative channel write timeout")
	}
	// Equal to the unhealthy window is refused as well as greater, because the
	// Server would decide the Endpoint is silent at the same moment the write
	// fails, so the reconnect path would not run first.
	equal := base
	equal.ChannelWriteTimeout = equal.UnhealthyWindow
	if err := equal.Validate(); err == nil {
		t.Fatal("Validate accepted a write timeout equal to the unhealthy window")
	}
	above := base
	above.ChannelWriteTimeout = above.UnhealthyWindow + time.Second
	if err := above.Validate(); err == nil {
		t.Fatal("Validate accepted a write timeout above the unhealthy window")
	}
	negativeThreshold := base
	negativeThreshold.ChannelSlowWriteThreshold = -time.Millisecond
	if err := negativeThreshold.Validate(); err == nil {
		t.Fatal("Validate accepted a negative slow write threshold, which would report every write as slow")
	}
	// Zero is the documented way to disable the report, so it must be accepted.
	disabled := base
	disabled.ChannelSlowWriteThreshold = 0
	if err := disabled.Validate(); err != nil {
		t.Fatalf("Validate rejected a zero slow write threshold, which is the documented way to disable the report: %v", err)
	}
}

func TestServerChannelWriteBoundConfiguration(t *testing.T) {
	// The Server writes to the same channel the Endpoint writes to, so it needs
	// the same two bounds. Before this test existed only the Endpoint read them,
	// so an operator who configured a bound believed both directions were bounded
	// while every Server write stayed unbounded. The assertion is therefore on the
	// Server role specifically, not on the shared default.
	defaults := Defaults("agent-cluster-server")
	if defaults.ChannelWriteTimeout != 10*time.Second {
		t.Fatalf("server default channel write timeout = %s, want 10s", defaults.ChannelWriteTimeout)
	}
	if defaults.ChannelSlowWriteThreshold != 2*time.Second {
		t.Fatalf("server default channel slow write threshold = %s, want 2s", defaults.ChannelSlowWriteThreshold)
	}
	// The Server expires a silent peer after HeartbeatTimeout, so the write bound
	// must stay below it for the same reason it stays below the Endpoint's
	// unhealthy window: otherwise the peer is expired before the write can fail.
	if defaults.ChannelWriteTimeout >= defaults.UnhealthyWindow {
		t.Fatalf("server default write timeout %s is not shorter than the unhealthy window %s", defaults.ChannelWriteTimeout, defaults.UnhealthyWindow)
	}
	t.Setenv("AGENT_CLUSTER_SERVER_CHANNEL_WRITE_TIMEOUT", "8s")
	t.Setenv("AGENT_CLUSTER_SERVER_CHANNEL_SLOW_WRITE_THRESHOLD", "1500ms")
	cfg, err := Load([]string{"--channel-write-timeout", "5s", "--channel-slow-write-threshold", "500ms"}, "agent-cluster-server")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ChannelWriteTimeout != 5*time.Second {
		t.Fatalf("server flag did not override the channel write timeout: %s", cfg.ChannelWriteTimeout)
	}
	if cfg.ChannelSlowWriteThreshold != 500*time.Millisecond {
		t.Fatalf("server flag did not override the channel slow write threshold: %s", cfg.ChannelSlowWriteThreshold)
	}
	// The environment must reach the Server role too, because a deployment that
	// configures only the environment never passes a flag.
	envOnly, err := Load(nil, "agent-cluster-server")
	if err != nil {
		t.Fatal(err)
	}
	if envOnly.ChannelWriteTimeout != 8*time.Second {
		t.Fatalf("server environment did not reach the channel write timeout: %s", envOnly.ChannelWriteTimeout)
	}
	if envOnly.ChannelSlowWriteThreshold != 1500*time.Millisecond {
		t.Fatalf("server environment did not reach the channel slow write threshold: %s", envOnly.ChannelSlowWriteThreshold)
	}
}

// TestChannelHandshakeTimeoutIsBounded pins the handshake budget as a separate
// setting from the write budget.
//
// The two are separate because they bound different things: a write budget
// retires an established peer, while a handshake budget discards a candidate
// that never became a peer. Nothing is installed during a handshake, so the
// silent-peer sweep cannot bound it, which is why the value must exist and must
// stay below the unhealthy window.
func TestChannelHandshakeTimeoutIsBounded(t *testing.T) {
	defaults := Defaults("agent-cluster-server")
	if defaults.ChannelHandshakeTimeout != 10*time.Second {
		t.Fatalf("default channel handshake timeout = %s, want 10s", defaults.ChannelHandshakeTimeout)
	}
	if defaults.ChannelHandshakeTimeout >= defaults.UnhealthyWindow {
		t.Fatalf("default handshake timeout %s is not shorter than the unhealthy window %s", defaults.ChannelHandshakeTimeout, defaults.UnhealthyWindow)
	}
	// The flag must win over the environment, because a deployment that passes a
	// flag is stating the value for this process.
	t.Setenv("AGENT_CLUSTER_SERVER_CHANNEL_HANDSHAKE_TIMEOUT", "8s")
	cfg, err := Load([]string{"--channel-handshake-timeout", "4s"}, "agent-cluster-server")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ChannelHandshakeTimeout != 4*time.Second {
		t.Fatalf("flag did not override the handshake timeout: %s", cfg.ChannelHandshakeTimeout)
	}
	// The environment must reach the role too, because a deployment that
	// configures only the environment never passes a flag.
	envOnly, err := Load(nil, "agent-cluster-server")
	if err != nil {
		t.Fatal(err)
	}
	if envOnly.ChannelHandshakeTimeout != 8*time.Second {
		t.Fatalf("environment did not reach the handshake timeout: %s", envOnly.ChannelHandshakeTimeout)
	}
	// A handshake budget at or above the unhealthy window would let a candidate
	// outlive the judgement meant to discard it, so it must be refused.
	if _, err := Load([]string{"--channel-handshake-timeout", "30s"}, "agent-cluster-server"); err == nil {
		t.Fatal("Load accepted a handshake timeout equal to the unhealthy window")
	}
}

// TestGenericRoleRegistersChannelWriteFlagsOnce pins the defect that a generic
// role exposed: a role that is neither the Server nor the Endpoint enters both
// role branches, so a flag registered inside each branch is defined twice and the
// flag package panics at startup. The panic is the whole failure, so the assertion
// is simply that loading a generic role returns instead of panicking.
//
// The generic role is exercised through Load rather than through a direct
// registerFlags call, because Load is what a real process runs and it is the path
// that panicked.
func TestGenericRoleRegistersChannelWriteFlagsOnce(t *testing.T) {
	cfg, err := Load([]string{"--channel-write-timeout", "7s", "--channel-slow-write-threshold", "900ms"}, "generic")
	if err != nil {
		t.Fatalf("generic role load: %v", err)
	}
	if cfg.ChannelWriteTimeout != 7*time.Second {
		t.Fatalf("generic role channel write timeout = %s, want 7s", cfg.ChannelWriteTimeout)
	}
	if cfg.ChannelSlowWriteThreshold != 900*time.Millisecond {
		t.Fatalf("generic role channel slow write threshold = %s, want 900ms", cfg.ChannelSlowWriteThreshold)
	}
}

// TestEndpointChannelFailbackConfiguration proves the failback switch is ON by
// default and that both the environment and the flags can change it. The default
// is the requirement: an Endpoint that failed over must return to the primary
// Server without the operator changing anything.
func TestEndpointChannelFailbackConfiguration(t *testing.T) {
	defaults := Defaults("agent-cluster-endpoint")
	if !defaults.ChannelFailbackEnabled {
		t.Fatal("default channel failback is disabled, want enabled")
	}
	if defaults.ChannelFailbackInterval != 30*time.Second {
		t.Fatalf("default channel failback interval = %s, want 30s", defaults.ChannelFailbackInterval)
	}
	t.Setenv("AGENT_CLUSTER_ENDPOINT_CHANNEL_FAILBACK_ENABLED", "false")
	t.Setenv("AGENT_CLUSTER_ENDPOINT_CHANNEL_FAILBACK_INTERVAL", "45s")
	cfg, err := Load(nil, "agent-cluster-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ChannelFailbackEnabled {
		t.Fatal("environment did not disable channel failback")
	}
	if cfg.ChannelFailbackInterval != 45*time.Second {
		t.Fatalf("environment failback interval = %s, want 45s", cfg.ChannelFailbackInterval)
	}
	cfg, err = Load([]string{"--channel-failback-enabled=true", "--channel-failback-interval", "15s"}, "agent-cluster-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ChannelFailbackEnabled {
		t.Fatal("flag did not enable channel failback")
	}
	if cfg.ChannelFailbackInterval != 15*time.Second {
		t.Fatalf("flag failback interval = %s, want 15s", cfg.ChannelFailbackInterval)
	}
}

// TestEndpointChannelFailbackRejectsNonPositiveInterval proves a non-positive
// interval is refused at load time and at Validate. A zero interval would make
// the ticker panic or the loop spin, and a silently ignored value would look
// like a working switch.
func TestEndpointChannelFailbackRejectsNonPositiveInterval(t *testing.T) {
	cases := []struct {
		name  string
		value string
	}{
		{"zero", "0s"},
		{"negative", "-1s"},
		{"malformed", "invalid"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Setenv("AGENT_CLUSTER_ENDPOINT_CHANNEL_FAILBACK_INTERVAL", testCase.value)
			if _, err := Load(nil, "agent-cluster-endpoint"); err == nil {
				t.Fatalf("Load accepted failback interval %q", testCase.value)
			}
		})
	}
	base := Defaults("agent-cluster-endpoint")
	zeroInterval := base
	zeroInterval.ChannelFailbackInterval = 0
	if err := zeroInterval.Validate(); err == nil {
		t.Fatal("Validate accepted a zero channel failback interval")
	}
}
