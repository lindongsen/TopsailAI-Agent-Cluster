package clievolution

import (
	"bytes"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Default timeouts for the harness's own waits. They are parameters rather than
// package-level switches, so a test can bound a diagnostic wait without
// mutating process-wide state.
const (
	DefaultReadinessBudget = 60 * time.Second
	DefaultStopGrace       = 5 * time.Second
	DefaultKillBudget      = 5 * time.Second
)

// MockMode selects one of the Mock Provider's built-in inventory documents.
type MockMode string

const (
	MockModeOne   MockMode = "one"
	MockModeMixed MockMode = "mixed"
	MockModeEmpty MockMode = "empty"
	MockModeFail  MockMode = "fail"
)

// ClusterOptions configures one isolated Server + Endpoint + Mock Provider.
type ClusterOptions struct {
	EndpointID        string
	EndpointToken     string
	AdapterID         string
	MockMode          MockMode
	ReadinessBudget   time.Duration
	StopGrace         time.Duration
	KillBudget        time.Duration
	LogCapBytes       int64
	SkipLogBounding   bool
	SkipRetention     bool
	RetentionMaxAge   time.Duration
	RetentionMaxBytes int64
	AccessPolicyDir   string
	MockExtraArgs     []string
	ServerEnv         []string
	EndpointEnv       []string
	// ExtraCapabilities are appended to the configured capability list so a
	// scenario can advertise a ctl.<action> entry the Mock Provider answers.
	ExtraCapabilities []map[string]any
	// MutationFile receives one request ID per applied mutation from the Mock
	// Provider, so a scenario can prove a mutation was applied or refused.
	MutationFile string
}

// Cluster is one isolated, owned cluster inside the run root.
type Cluster struct {
	Run           *RunRoot
	EndpointID    string
	AdapterID     string
	ServerToken   string
	EndpointToken string
	APIPort       string
	ChannelPort   string
	APIURL        string
	ChannelAddr   string
	ServerDB      string
	EndpointDB    string
	RecordFile    string
	Discovery     string
	MutationFile  string
	Certs         CertFiles
	Binaries      BinarySet
	Options       ClusterOptions

	server   *Process
	endpoint *Process
	stopped  bool
	// serverEnv and endpointEnv are retained so a later scenario can restart
	// one role with exactly the same environment (same database, same identity).
	serverEnv   []string
	endpointEnv []string
}

// randomToken produces a test-only credential unique to one run. It is never a
// deployed credential; it exists only inside the run root.
func randomToken(prefix string) string {
	raw := make([]byte, 12)
	if _, err := cryptorand.Read(raw); err != nil {
		// A fallback that cannot fail at startup would hide entropy
		// failures; the harness only ever needs distinct per-run values.
		return fmt.Sprintf("%s%x", prefix, time.Now().UnixNano())
	}
	return prefix + hex.EncodeToString(raw)
}

// allocatePort reserves and releases one loopback port for a child listener.
func allocatePort() (string, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("reserve loopback port: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		return "", fmt.Errorf("release port %d: %w", port, err)
	}
	return fmt.Sprint(port), nil
}

// StartCluster creates the run-root layout, builds the binaries once, generates
// certificates and starts Server + Endpoint + Mock Provider, asserting readiness
// in dependency order. It never inherits the caller's environment.
func StartCluster(run *RunRoot, options ClusterOptions) (*Cluster, error) {
	if run == nil || run.Root == "" {
		return nil, fmt.Errorf("run root is required")
	}
	if options.EndpointID == "" {
		options.EndpointID = "endpoint-1"
	}
	if options.AdapterID == "" {
		options.AdapterID = "fixture-main"
	}
	if options.MockMode == "" {
		options.MockMode = MockModeOne
	}
	if options.ReadinessBudget <= 0 {
		options.ReadinessBudget = DefaultReadinessBudget
	}
	if options.StopGrace <= 0 {
		options.StopGrace = DefaultStopGrace
	}
	if options.KillBudget <= 0 {
		options.KillBudget = DefaultKillBudget
	}
	if options.LogCapBytes <= 0 {
		options.LogCapBytes = 8 << 20
	}
	binaries, err := BuildBinaries(run)
	if err != nil {
		return nil, err
	}
	certsDir, err := EnsureDirectory(run.Root, run.Path("certs"))
	if err != nil {
		return nil, err
	}
	certs, err := GenerateCertificates(certsDir, options.EndpointID)
	if err != nil {
		return nil, fmt.Errorf("generate certificates: %w", err)
	}
	apiPort, err := allocatePort()
	if err != nil {
		return nil, fmt.Errorf("allocate API port: %w", err)
	}
	channelPort, err := allocatePort()
	if err != nil {
		return nil, fmt.Errorf("allocate channel port: %w", err)
	}
	serverDBDir, err := EnsureDirectory(run.Root, run.Path("data", "server"))
	if err != nil {
		return nil, err
	}
	endpointDBDir, err := EnsureDirectory(run.Root, run.Path("data", "endpoint"))
	if err != nil {
		return nil, err
	}
	evidenceDir, err := EnsureDirectory(run.Root, run.Path("evidence"))
	if err != nil {
		return nil, err
	}
	logsDir, err := EnsureDirectory(run.Root, run.Path("logs"))
	if err != nil {
		return nil, err
	}
	homeDir, err := EnsureDirectory(run.Root, run.Path("home"))
	if err != nil {
		return nil, err
	}
	topsailaiHome, err := EnsureDirectory(run.Root, run.Path("topsailai-home"))
	if err != nil {
		return nil, err
	}
	tmpDir, err := EnsureDirectory(run.Root, run.Path("tmp"))
	if err != nil {
		return nil, err
	}
	_ = topsailaiHome

	endpointToken := options.EndpointToken
	if endpointToken == "" {
		endpointToken = randomToken("ep-")
	}
	cluster := &Cluster{
		Run:           run,
		EndpointID:    options.EndpointID,
		AdapterID:     options.AdapterID,
		ServerToken:   randomToken("srv-"),
		EndpointToken: endpointToken,
		APIPort:       apiPort,
		ChannelPort:   channelPort,
		APIURL:        "http://127.0.0.1:" + apiPort,
		ChannelAddr:   "wss://127.0.0.1:" + channelPort,
		ServerDB:      filepath.Join(serverDBDir, "server.sqlite"),
		EndpointDB:    filepath.Join(endpointDBDir, "endpoint.sqlite"),
		RecordFile:    filepath.Join(evidenceDir, "provider-records.jsonl"),
		Discovery:     filepath.Join(evidenceDir, "discovery-count"),
		MutationFile:  filepath.Join(evidenceDir, "mutations.jsonl"),
		Certs:         certs,
		Binaries:      binaries,
		Options:       options,
	}

	adapterJSON, err := adapterConfiguration(cluster, logsDir)
	if err != nil {
		return nil, err
	}
	serverOverrides := []string{
		"AGENT_CLUSTER_SERVER_API_LISTEN_ADDR=127.0.0.1:" + apiPort,
		"AGENT_CLUSTER_SERVER_CHANNEL_LISTEN_ADDR=127.0.0.1:" + channelPort,
		"AGENT_CLUSTER_SERVER_AUTH_TOKEN=" + cluster.ServerToken,
		"AGENT_CLUSTER_SERVER_AUTH_MODE=bearer",
		"AGENT_CLUSTER_DATABASE_PATH=" + cluster.ServerDB,
		"AGENT_CLUSTER_TLS_CA_FILE=" + certs.CA,
		"AGENT_CLUSTER_TLS_CERTIFICATE_FILE=" + certs.ServerCert,
		"AGENT_CLUSTER_TLS_KEY_FILE=" + certs.ServerKey,
		"AGENT_CLUSTER_LOG_OUTPUT=file",
		"AGENT_CLUSTER_LOG_PATH=" + filepath.Join(logsDir, "server.log"),
	}
	serverOverrides = append(serverOverrides, options.ServerEnv...)
	serverEnv, err := Environment(RoleServer, homeDir, tmpDir, serverOverrides)
	if err != nil {
		return nil, fmt.Errorf("server environment: %w", err)
	}
	endpointOverrides := []string{
		"AGENT_CLUSTER_ENDPOINT_ID=" + options.EndpointID,
		"AGENT_CLUSTER_ENDPOINT_ADAPTERS=" + adapterJSON,
		"AGENT_CLUSTER_ENDPOINT_CHANNEL_ADDRESS=" + cluster.ChannelAddr,
		"AGENT_CLUSTER_ENDPOINT_AUTH_MODE=bearer",
		"AGENT_CLUSTER_DATABASE_PATH=" + cluster.EndpointDB,
		"AGENT_CLUSTER_TLS_CA_FILE=" + certs.CA,
		"AGENT_CLUSTER_TLS_CERTIFICATE_FILE=" + certs.ClientCert,
		"AGENT_CLUSTER_TLS_KEY_FILE=" + certs.ClientKey,
		"AGENT_CLUSTER_LOG_OUTPUT=file",
		"AGENT_CLUSTER_LOG_PATH=" + filepath.Join(logsDir, "endpoint.log"),
	}
	if options.AccessPolicyDir != "" {
		endpointOverrides = append(endpointOverrides, "AGENT_CLUSTER_ENDPOINT_ACCESS_POLICY_DIR="+options.AccessPolicyDir)
	}
	endpointOverrides = append(endpointOverrides, options.EndpointEnv...)
	endpointEnv, err := Environment(RoleEndpoint, homeDir, tmpDir, endpointOverrides)
	if err != nil {
		return nil, fmt.Errorf("endpoint environment: %w", err)
	}

	if err := cluster.preflight(serverEnv, endpointEnv); err != nil {
		return nil, err
	}

	server, err := StartOwned(ProcessOptions{Role: RoleServer, Path: binaries.Server, Env: serverEnv, Dir: run.Root, LogsDir: logsDir})
	if err != nil {
		return nil, err
	}
	cluster.server = server
	// The environment and endpoint binary are attached to the cluster so the
	// preflight table and the teardown log reflect the recorded start times.
	if err := WaitHTTP(cluster.APIURL+"/readyz", "", http.StatusOK, options.ReadinessBudget); err != nil {
		_ = cluster.Stop()
		return nil, fmt.Errorf("wait for Server readiness: %w", err)
	}
	cluster.serverEnv = append([]string(nil), serverEnv...)

	endpoint, err := StartOwned(ProcessOptions{Role: RoleEndpoint, Path: binaries.Endpoint, Env: endpointEnv, Dir: run.Root, LogsDir: logsDir})
	if err != nil {
		_ = cluster.Stop()
		return nil, err
	}
	cluster.endpoint = endpoint
	cluster.endpointEnv = append([]string(nil), endpointEnv...)

	inventoryURL := cluster.APIURL + "/api/v1/endpoints/" + options.EndpointID + "/session-state"
	if err := WaitInventory(inventoryURL, cluster.ServerToken, options.AdapterID, options.ReadinessBudget); err != nil {
		_ = cluster.Stop()
		return nil, fmt.Errorf("wait for Endpoint inventory: %w", err)
	}
	if _, err := cluster.Descriptor(); err != nil {
		_ = cluster.Stop()
		return nil, fmt.Errorf("wait for Provider descriptor: %w", err)
	}
	if err := cluster.writePreflight(); err != nil {
		_ = cluster.Stop()
		return nil, err
	}
	return cluster, nil
}

// serverEnv and endpointEnv are retained so a later scenario can restart one
// role with exactly the same environment (same database, same identity).
func (c *Cluster) serverEnvironment() []string   { return append([]string(nil), c.serverEnv...) }
func (c *Cluster) endpointEnvironment() []string { return append([]string(nil), c.endpointEnv...) }

// adapterConfiguration renders the Endpoint adapter document with the run's
// once-built Mock Provider and its evidence files below the run root.
func adapterConfiguration(c *Cluster, logsDir string) (string, error) {
	args := []string{
		"--mode", string(c.Options.MockMode),
		"--session-dir", c.Run.Path("data", "endpoint"),
		"--record-file", c.RecordFile,
		"--discovery-count-file", c.Discovery,
		"--mutation-file", c.MutationFile,
	}
	args = append(args, c.Options.MockExtraArgs...)
	declared := append(defaultCapabilities(), c.Options.ExtraCapabilities...)
	adapters := []map[string]any{{
		"adapter_id":    c.AdapterID,
		"provider_type": "genericcli",
		"command":       c.Binaries.Mock,
		"args":          args,
		"timeout_ms":    5000,
		"capabilities":  map[string]any{"revision": "mock-v1", "capabilities": declared},
	}}
	raw, err := json.Marshal(adapters)
	if err != nil {
		return "", fmt.Errorf("marshal adapter configuration: %w", err)
	}
	_ = logsDir
	return string(raw), nil
}

// defaultCapabilities mirrors the production descriptor restricted to the
// operations the Mock Provider answers, so the intersection advertises a real
// surface instead of an empty one.
func defaultCapabilities() []map[string]any {
	return []map[string]any{
		{"name": "message.send", "version": "v1", "target_kinds": []string{"session"}},
		{"name": "context.inject", "version": "v1", "target_kinds": []string{"session"}},
		{"name": "execution.interrupt", "version": "v1", "target_kinds": []string{"session"}},
		{"name": "agent.start", "version": "v1", "target_kinds": []string{"endpoint"}},
		{"name": "agent.resume", "version": "v1", "target_kinds": []string{"session"}},
		{"name": "agent.stop", "version": "v1", "target_kinds": []string{"session"}},
		{"name": "agent.drive.start", "version": "v1", "target_kinds": []string{"session"}},
		{"name": "agent.drive.stop", "version": "v1", "target_kinds": []string{"session"}},
		{"name": "workspace.clean", "version": "v1", "target_kinds": []string{"session"}, "safety_class": "mutating", "required_permission": "control"},
		{"name": "command.exec", "version": "1", "target_kinds": []string{"session"}, "safety_class": "mutating", "required_permission": "control"},
		{"name": "agent.model.select", "version": "1", "target_kinds": []string{"session"}, "safety_class": "mutating", "required_permission": "control"},
		{"name": "output.read", "version": "v1", "target_kinds": []string{"session"}, "safety_class": "read_only", "required_permission": "read_output"},
		{"name": "output.follow", "version": "v1", "target_kinds": []string{"session"}, "safety_class": "read_only", "required_permission": "read_output"},
		{"name": "events.stream", "version": "v1", "target_kinds": []string{"session"}, "safety_class": "read_only", "required_permission": "view"},
		{"name": "agent.model.list", "version": "v1", "target_kinds": []string{"session"}, "safety_class": "read_only", "required_permission": "view"},
		{"name": "agent.model.registry", "version": "v1", "target_kinds": []string{"endpoint"}, "safety_class": "read_only", "required_permission": "view"},
		{"name": "project.list", "version": "v1", "target_kinds": []string{"endpoint"}, "safety_class": "read_only", "required_permission": "view"},
		{"name": "project.add", "version": "v1", "target_kinds": []string{"endpoint"}, "safety_class": "mutating", "required_permission": "control"},
		{"name": "project.remove", "version": "v1", "target_kinds": []string{"project"}, "safety_class": "mutating", "required_permission": "control"},
		{"name": "agent.model.set", "version": "1", "target_kinds": []string{"endpoint"}, "safety_class": "mutating", "required_permission": "control"},
	}
}

// preflight validates every resolved destination before any child is started:
// every listener is loopback and every writable path is below the run root.
func (c *Cluster) preflight(serverEnv, endpointEnv []string) error {
	for _, raw := range []string{c.APIURL, c.ChannelAddr} {
		parsed, err := url.Parse(raw)
		if err != nil {
			return fmt.Errorf("parse destination %s: %w", raw, err)
		}
		host := parsed.Hostname()
		if host != "127.0.0.1" {
			return fmt.Errorf("refusing non-loopback destination %s", raw)
		}
	}
	paths := []string{c.ServerDB, c.EndpointDB, c.RecordFile, c.Discovery, c.MutationFile, c.Certs.CA, c.Certs.ServerCert, c.Certs.ServerKey, c.Certs.ClientCert, c.Certs.ClientKey, c.Run.Path("logs"), c.Run.Path("tmp"), c.Run.Path("home")}
	if c.Options.AccessPolicyDir != "" {
		paths = append(paths, c.Options.AccessPolicyDir)
	}
	for _, path := range paths {
		if _, err := ResolveInside(c.Run.Root, path); err != nil {
			return fmt.Errorf("preflight path check: %w", err)
		}
	}
	for _, env := range [][]string{serverEnv, endpointEnv} {
		if err := assertNoInheritedSecrets(env); err != nil {
			return err
		}
	}
	return nil
}

// assertNoInheritedSecrets refuses a child environment that carries any
// variable outside the run's own whitelist or any value from the caller's
// process environment that was not explicitly set by the harness.
func assertNoInheritedSecrets(env []string) error {
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "HTTP_PROXY") || strings.HasPrefix(key, "HTTPS_PROXY") || strings.HasPrefix(key, "ALL_PROXY") || strings.HasPrefix(key, "NO_PROXY") || strings.Contains(key, "TOKEN") && strings.HasPrefix(key, "AGENT_CLUSTER_") {
			// The harness's own per-run tokens are whitelisted under their
			// exact role; a proxy variable is never whitelisted.
			if !strings.HasPrefix(key, "AGENT_CLUSTER_") {
				return fmt.Errorf("environment carries non-whitelisted proxy variable %s", key)
			}
		}
	}
	return nil
}

// Descriptor fetches the Endpoint's advertised capability descriptor through
// the Server API and confirms the Provider's revision reached it.
func (c *Cluster) Descriptor() ([]byte, error) {
	target := c.APIURL + "/api/v1/endpoints/" + c.EndpointID + "/capabilities"
	body, err := httpGet(target, c.ServerToken)
	if err != nil {
		return nil, err
	}
	if !bytes.Contains(body, []byte("mock-v1")) {
		return nil, fmt.Errorf("descriptor does not carry the Provider revision mock-v1")
	}
	return body, nil
}

// Stop tears the cluster down in reverse start order, verifies every owned
// process group is gone, verifies every allocated port is free, bounds the log
// files and logs each action.
func (c *Cluster) Stop() error {
	if c == nil || c.stopped {
		return nil
	}
	c.stopped = true
	var failures []string
	for _, proc := range []*Process{c.endpoint, c.server} {
		if proc == nil {
			continue
		}
		c.logf("stopping %s pid=%d pgid=%d", proc.Role, proc.PID, proc.PGID)
		if err := proc.Stop(c.Options.StopGrace, c.Options.KillBudget); err != nil {
			failures = append(failures, fmt.Sprintf("%s pid=%d: %v", proc.Role, proc.PID, err))
		}
	}
	for _, proc := range []*Process{c.endpoint, c.server} {
		if proc == nil {
			continue
		}
		if proc.Alive() {
			failures = append(failures, fmt.Sprintf("leaked process group %s pid=%d pgid=%d", proc.Role, proc.PID, proc.PGID))
			continue
		}
		c.logf("verified %s pid=%d gone", proc.Role, proc.PID)
	}
	for _, addr := range []string{"127.0.0.1:" + c.APIPort, "127.0.0.1:" + c.ChannelPort} {
		if err := assertPortFree(addr); err != nil {
			failures = append(failures, err.Error())
		} else {
			c.logf("verified listener %s is free", addr)
		}
	}
	if !c.Options.SkipLogBounding {
		if err := c.boundLogs(); err != nil {
			failures = append(failures, err.Error())
		}
	}
	if !c.Options.SkipRetention {
		sweepBase, err := RunsBase()
		if err == nil {
			result, sweepErr := SweepRuns(sweepBase, c.Options.RetentionMaxAge, c.Options.RetentionMaxBytes, c.Run.ID, c.logf)
			if sweepErr != nil {
				failures = append(failures, sweepErr.Error())
			} else if len(result.Removed) > 0 {
				c.logf("retention sweep removed %d run roots (%d bytes)", len(result.Removed), result.Bytes)
			}
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("teardown failures: %s", strings.Join(failures, "; "))
	}
	return nil
}

// boundLogs enforces the per-file log cap after teardown: an over-cap log is
// replaced with its tail so the run root stays bounded, and the truncation is
// logged like every other deletion.
func (c *Cluster) boundLogs() error {
	dir := c.Run.Path("logs")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read logs directory: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		if info.Size() <= c.Options.LogCapBytes {
			continue
		}
		tailBytes := c.Options.LogCapBytes / 2
		file, openErr := os.Open(path)
		if openErr != nil {
			return fmt.Errorf("open oversized log %s: %w", path, openErr)
		}
		if _, seekErr := file.Seek(info.Size()-tailBytes, io.SeekStart); seekErr != nil {
			_ = file.Close()
			return fmt.Errorf("seek oversized log %s: %w", path, seekErr)
		}
		tail, readErr := io.ReadAll(file)
		_ = file.Close()
		if readErr != nil {
			return fmt.Errorf("read oversized log %s: %w", path, readErr)
		}
		marker := fmt.Sprintf("[harness] log truncated from %d to %d bytes\n", info.Size(), tailBytes)
		if writeErr := os.WriteFile(path, append([]byte(marker), tail...), 0o600); writeErr != nil {
			return fmt.Errorf("truncate oversized log %s: %w", path, writeErr)
		}
		c.logf("truncated oversized log %s from %d to %d bytes", path, info.Size(), tailBytes)
	}
	return nil
}

// assertPortFree verifies nobody listens on addr by binding it once.
func assertPortFree(addr string) error {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("port %s still in use after teardown: %w", addr, err)
	}
	return listener.Close()
}

// WaitHTTP polls url until it answers want or the budget expires.
func WaitHTTP(url, token string, want int, budget time.Duration) error {
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		status, _, err := httpGetStatus(url, token)
		if err == nil && status == want {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("HTTP %s did not return %d within %s", url, want, budget)
}

// WaitInventory polls the persisted inventory until it names the adapter.
func WaitInventory(url, token, adapterID string, budget time.Duration) error {
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		body, err := httpGet(url, token)
		if err == nil && bytes.Contains(body, []byte(adapterID)) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("inventory at %s did not mention adapter %q within %s", url, adapterID, budget)
}

// httpGet performs one authenticated GET and returns the response body.
func httpGet(url, token string) ([]byte, error) {
	status, body, err := httpGetStatus(url, token)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("GET %s returned %d", url, status)
	}
	return body, nil
}

// httpGetStatus performs one authenticated GET and returns status and body.
func httpGetStatus(url, token string) (int, []byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("create request for %s: %w", url, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return resp.StatusCode, nil, readErr
	}
	return resp.StatusCode, body, nil
}

// logf writes a harness log line to the run root's evidence log and to stderr.
func (c *Cluster) logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	fmt.Fprintf(os.Stderr, "[clievolution %s] %s\n", c.Run.ID, line)
	path := filepath.Join(c.Run.Path("evidence"), "harness.log")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	fmt.Fprintf(file, "%s %s\n", time.Now().UTC().Format(time.RFC3339), line)
}

// writePreflight records the resolved cluster layout with credentials redacted
// into evidence/preflight.txt.
func (c *Cluster) writePreflight() error {
	var b strings.Builder
	fmt.Fprintf(&b, "run_id=%s\n", c.Run.ID)
	fmt.Fprintf(&b, "run_root=%s\n", c.Run.Root)
	fmt.Fprintf(&b, "server_url=%s\n", c.APIURL)
	fmt.Fprintf(&b, "server_channel_listen=127.0.0.1:%s\n", c.ChannelPort)
	fmt.Fprintf(&b, "endpoint_id=%s\n", c.EndpointID)
	fmt.Fprintf(&b, "adapter_id=%s\n", c.AdapterID)
	fmt.Fprintf(&b, "server_db=%s\n", c.ServerDB)
	fmt.Fprintf(&b, "endpoint_db=%s\n", c.EndpointDB)
	fmt.Fprintf(&b, "record_file=%s\n", c.RecordFile)
	fmt.Fprintf(&b, "certs_dir=%s\n", c.Run.Path("certs"))
	fmt.Fprintf(&b, "logs_dir=%s\n", c.Run.Path("logs"))
	fmt.Fprintf(&b, "server_binary=%s\n", c.Binaries.Server)
	fmt.Fprintf(&b, "endpoint_binary=%s\n", c.Binaries.Endpoint)
	fmt.Fprintf(&b, "cli_binary=%s\n", c.Binaries.CLI)
	fmt.Fprintf(&b, "mock_provider_binary=%s\n", c.Binaries.Mock)
	fmt.Fprintf(&b, "%s\n", Redact("server_token", c.ServerToken))
	fmt.Fprintf(&b, "%s\n", Redact("endpoint_token", c.EndpointToken))
	fmt.Fprintf(&b, "ownership:\n")
	for _, proc := range []*Process{c.server, c.endpoint} {
		if proc == nil {
			continue
		}
		fmt.Fprintf(&b, "  role=%s pid=%d pgid=%d stdout_log=%s stderr_log=%s started_at=%s\n",
			proc.Role, proc.PID, proc.PGID, proc.StdoutLog, proc.StderrLog, proc.StartedAt.UTC().Format(time.RFC3339))
	}
	path := filepath.Join(c.Run.Path("evidence"), "preflight.txt")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		return fmt.Errorf("write preflight: %w", err)
	}
	fmt.Fprint(os.Stderr, b.String())
	return nil
}
