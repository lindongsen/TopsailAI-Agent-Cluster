package clievolution

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// CLIResult is one real standalone CLI invocation and its captured streams.
type CLIResult struct {
	Args   []string
	Code   int
	Stdout string
	Stderr string
}

// CLIEnvironment returns the isolated CLI environment for this cluster. The
// endpoint token map is mandatory: Server authentication cannot substitute for
// the Endpoint-local authorization credential.
func (c *Cluster) CLIEnvironment() ([]string, error) {
	return Environment(RoleCLI, c.Run.Path("home"), c.Run.Path("tmp"), []string{
		"AGENT_CLUSTER_CLI_SERVER_URL=" + c.APIURL,
		"AGENT_CLUSTER_CLI_SERVER_TOKEN=" + c.ServerToken,
		"AGENT_CLUSTER_CLI_AUTH_MODE=bearer",
		"AGENT_CLUSTER_CLI_ENDPOINT_TOKENS=" + c.EndpointID + "=" + c.EndpointToken,
		"AGENT_CLUSTER_CLI_HISTORY_FILE=" + c.Run.Path("data", "cli-history.jsonl"),
		"AGENT_CLUSTER_CLI_SERVER_PROFILE_STICKY_FILE=" + c.Run.Path("data", "server-profile"),
		"AGENT_CLUSTER_TLS_CA_FILE=" + c.Certs.CA,
	})
}

// RunCLI executes the real built CLI with only the run-owned environment.
func (c *Cluster) RunCLI(stdin string, args ...string) (CLIResult, error) {
	env, err := c.CLIEnvironment()
	if err != nil {
		return CLIResult{}, err
	}
	cmd := exec.Command(c.Binaries.CLI, args...)
	cmd.Env = env
	cmd.Dir = c.Run.Root
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	result := CLIResult{Args: append([]string(nil), args...), Stdout: stdout.String(), Stderr: stderr.String()}
	if runErr == nil {
		return result, nil
	}
	if exitErr, ok := runErr.(*exec.ExitError); ok {
		result.Code = exitErr.ExitCode()
		return result, nil
	}
	return result, fmt.Errorf("run CLI %v: %w", args, runErr)
}

// ProviderRecord is one Mock Provider invocation evidence row.
type ProviderRecord struct {
	Kind              string `json:"kind"`
	Operation         string `json:"operation"`
	RequestID         string `json:"request_id"`
	TargetResourceKey string `json:"target_resource_key"`
	TargetGeneration  string `json:"target_generation"`
	Payload           string `json:"payload"`
}

// ProviderRecords reads all complete Mock Provider invocation rows.
func (c *Cluster) ProviderRecords() ([]ProviderRecord, error) {
	raw, err := os.ReadFile(c.RecordFile)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil, nil
	}
	result := make([]ProviderRecord, 0, len(lines))
	for lineNo, line := range lines {
		var record ProviderRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			return nil, fmt.Errorf("decode Provider record line %d: %w", lineNo+1, err)
		}
		result = append(result, record)
	}
	return result, nil
}

// DiscoveryCount reads the Mock Provider's durable discover-call counter.
func (c *Cluster) DiscoveryCount() (int, error) {
	raw, err := os.ReadFile(c.Discovery)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	value, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return 0, fmt.Errorf("parse discovery count: %w", err)
	}
	return value, nil
}

// MutationRecords reads the Mock Provider's applied-mutation marker file. One
// line is one request ID whose mutation was applied, so an empty result proves
// no mutation reached the provider's success path.
func (c *Cluster) MutationRecords() ([]string, error) {
	raw, err := os.ReadFile(c.MutationFile)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, nil
	}
	return strings.Split(trimmed, "\n"), nil
}

// CommandRecord is one durable Server command record decoded from
// GET /api/v1/commands/{id}. IntentJSON is base64 on the wire because the
// stored field is a byte slice, so it is decoded here into the intent document.
type CommandRecord struct {
	CommandID                 string          `json:"command_id"`
	EndpointID                string          `json:"endpoint_id"`
	Operation                 string          `json:"operation"`
	IntentJSON                json.RawMessage `json:"intent_json"`
	Status                    string          `json:"status"`
	Phase                     string          `json:"phase"`
	DeliveryBoundary          string          `json:"delivery_boundary"`
	EffectCertainty           string          `json:"effect_certainty"`
	ExitConfirmed             bool            `json:"exit_confirmed"`
	ErrorCode                 string          `json:"error_code"`
	ErrorMessage              string          `json:"error_message"`
	ProviderResponse          string          `json:"provider_response"`
	ProviderResponseTruncated bool            `json:"provider_response_truncated"`
	Warnings                  []string        `json:"warnings"`
	DeadlineAtMS              int64           `json:"deadline_at_ms"`
	CreateAtMS                int64           `json:"create_at_ms"`
}

// CommandIntent is the decoded immutable intent carried by one command record.
type CommandIntent struct {
	CommandID          string          `json:"command_id"`
	EndpointID         string          `json:"endpoint_id"`
	Operation          string          `json:"operation"`
	OperationVersion   string          `json:"operation_version"`
	CapabilityRevision string          `json:"capability_revision"`
	Payload            json.RawMessage `json:"payload"`
	Folder             string          `json:"folder"`
	LaunchProfileID    string          `json:"launch_profile_id"`
	ProfileRevision    string          `json:"profile_revision"`
	Target             *struct {
		Kind               string `json:"kind"`
		ResourceID         string `json:"resource_id"`
		ProviderGeneration string `json:"provider_generation"`
		ProviderTarget     string `json:"provider_target"`
	} `json:"target"`
}

// CommandRecord reads one durable command record from the Server API.
func (c *Cluster) CommandRecord(commandID string) (CommandRecord, error) {
	body, err := httpGet(c.APIURL+"/api/v1/commands/"+commandID, c.ServerToken)
	if err != nil {
		return CommandRecord{}, err
	}
	var envelope struct {
		Data CommandRecord `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return CommandRecord{}, fmt.Errorf("decode command record: %w", err)
	}
	return envelope.Data, nil
}

// Intent decodes the base64 intent_json field of one command record.
func (r CommandRecord) Intent() (CommandIntent, error) {
	var encoded string
	if err := json.Unmarshal(r.IntentJSON, &encoded); err != nil {
		return CommandIntent{}, fmt.Errorf("decode intent_json string: %w", err)
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return CommandIntent{}, fmt.Errorf("decode intent_json base64: %w", err)
	}
	var intent CommandIntent
	if err := json.Unmarshal(raw, &intent); err != nil {
		return CommandIntent{}, fmt.Errorf("decode intent document: %w", err)
	}
	return intent, nil
}

// StopEndpoint stops only the owned Endpoint process group and leaves Server
// running so read-only offline behaviour can be observed.
func (c *Cluster) StopEndpoint() error {
	if c.endpoint == nil {
		return nil
	}
	c.logf("stopping endpoint for scenario pid=%d pgid=%d", c.endpoint.PID, c.endpoint.PGID)
	if err := c.endpoint.Stop(c.Options.StopGrace, c.Options.KillBudget); err != nil {
		return err
	}
	if c.endpoint.Alive() {
		return fmt.Errorf("endpoint process group %d remains alive", c.endpoint.PGID)
	}
	c.logf("verified endpoint scenario process pid=%d gone", c.endpoint.PID)
	return nil
}

// WaitEndpointState waits until the Server projection reports the requested
// connection state. It reads only the Server and never contacts the Provider.
func (c *Cluster) WaitEndpointState(state string, budget time.Duration) error {
	deadline := time.Now().Add(budget)
	needle := []byte(`"connection_state":"` + state + `"`)
	for time.Now().Before(deadline) {
		body, err := httpGet(c.APIURL+"/api/v1/endpoints", c.ServerToken)
		if err == nil && bytes.Contains(body, needle) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("endpoint %q did not reach state %q within %s", c.EndpointID, state, budget)
}
