package clievolution

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Role names one child process the harness may start. Each role has its own
// environment whitelist; the harness never merges os.Environ() into a child.
type Role string

const (
	RoleServer    Role = "server"
	RoleEndpoint  Role = "endpoint"
	RoleCLI       Role = "cli"
	RoleProvider  Role = "provider"
	RoleTopsailai Role = "topsailai"
	RoleMockLLM   Role = "mock-llm"
)

// baseWhitelist lists the runtime basics every child receives. Any variable not
// on its role's whitelist (a proxy, a credential, another tool's configuration)
// is absent from the child by construction.
func baseWhitelist(home, tmp string) map[string]string {
	return map[string]string{
		"PATH":   "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME":   home,
		"LANG":   "C.UTF-8",
		"LC_ALL": "C.UTF-8",
		"TZ":     "UTC",
		"TMPDIR": tmp,
	}
}

// Environment builds the complete environment for one role.
//
// overrides is the role's documented configuration, expressed as KEY=VALUE
// entries. A key outside the role's whitelist is refused rather than silently
// accepted, so a scenario cannot smuggle an inherited variable through the
// override list and every variable a child sees is stated here.
func Environment(role Role, home, tmp string, overrides []string) ([]string, error) {
	allowed := allowedKeys(role)
	values := baseWhitelist(home, tmp)
	if err := applyOverrides(role, allowed, values, overrides); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+values[key])
	}
	return out, nil
}

// allowedKeys returns the full whitelist for one role: the base names plus the
// documented configuration variables of that role.
func allowedKeys(role Role) map[string]bool {
	base := []string{"PATH", "HOME", "LANG", "LC_ALL", "TZ", "TMPDIR"}
	allowed := map[string]bool{}
	for _, key := range base {
		allowed[key] = true
	}
	var specific []string
	switch role {
	case RoleServer:
		specific = []string{
			"AGENT_CLUSTER_SERVER_API_LISTEN_ADDR",
			"AGENT_CLUSTER_SERVER_CHANNEL_LISTEN_ADDR",
			"AGENT_CLUSTER_SERVER_AUTH_TOKEN",
			"AGENT_CLUSTER_SERVER_AUTH_MODE",
			"AGENT_CLUSTER_DATABASE_PATH",
			"AGENT_CLUSTER_TLS_CA_FILE",
			"AGENT_CLUSTER_TLS_CERTIFICATE_FILE",
			"AGENT_CLUSTER_TLS_KEY_FILE",
			"AGENT_CLUSTER_LOG_OUTPUT",
			"AGENT_CLUSTER_LOG_PATH",
			"AGENT_CLUSTER_SERVER_ENDPOINT_EXPIRY",
			"AGENT_CLUSTER_SERVER_ENDPOINT_DEGRADED_RETENTION",
			"AGENT_CLUSTER_TEST_DISPATCH_DELAY_MS",
			"AGENT_CLUSTER_TEST_HOLD_DIR",
		}
	case RoleEndpoint:
		specific = []string{
			"AGENT_CLUSTER_ENDPOINT_ID",
			"AGENT_CLUSTER_ENDPOINT_ADAPTERS",
			"AGENT_CLUSTER_ENDPOINT_CHANNEL_ADDRESS",
			"AGENT_CLUSTER_ENDPOINT_AUTH_MODE",
			"AGENT_CLUSTER_ENDPOINT_ACCESS_POLICY_DIR",
			"AGENT_CLUSTER_DATABASE_PATH",
			"AGENT_CLUSTER_TLS_CA_FILE",
			"AGENT_CLUSTER_TLS_CERTIFICATE_FILE",
			"AGENT_CLUSTER_TLS_KEY_FILE",
			"AGENT_CLUSTER_LOG_OUTPUT",
			"AGENT_CLUSTER_LOG_PATH",
			"AGENT_CLUSTER_TEST_COLLECTION_DELAY_MS",
			"AGENT_CLUSTER_ENDPOINT_COLLECTION_DELAY_MS",
			"AGENT_CLUSTER_TEST_DELAY_RECEIPT_MS",
			"AGENT_CLUSTER_ENDPOINT_HEARTBEAT_ACK_TIMEOUT",
			"AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW",
			"AGENT_CLUSTER_ENDPOINT_COMMAND_DIR",
			"AGENT_CLUSTER_ENDPOINT_COMMAND_ALLOWLIST_FILE",
			"AGENT_CLUSTER_ENDPOINT_PROJECT_ROOT",
			"AGENT_CLUSTER_TEST_HOLD_DIR",
			"AGENT_CLUSTER_TEST_CRASH_BEFORE_INVOCATION",
			"AGENT_CLUSTER_TEST_OUTPUT_UNSUPPORTED",
		}
	case RoleCLI:
		specific = []string{
			"AGENT_CLUSTER_CLI_SERVER_URL",
			"AGENT_CLUSTER_CLI_SERVER_TOKEN",
			"AGENT_CLUSTER_CLI_AUTH_MODE",
			"AGENT_CLUSTER_CLI_ENDPOINT_TOKENS",
			"AGENT_CLUSTER_CLI_HISTORY_FILE",
			"AGENT_CLUSTER_CLI_SERVER_PROFILE_STICKY_FILE",
			"AGENT_CLUSTER_TLS_CA_FILE",
			"AGENT_CLUSTER_TLS_CERTIFICATE_FILE",
			"AGENT_CLUSTER_TLS_KEY_FILE",
		}
	case RoleProvider:
		specific = []string{
			"AGENT_CLUSTER_TOPSAILAI_EXECUTABLE",
			"AGENT_CLUSTER_TOPSAILAI_CONTROL_ACTIONS",
			"AGENT_CLUSTER_ENDPOINT_PROJECT_ROOT",
		}
	case RoleTopsailai:
		specific = []string{
			"TOPSAILAI_HOME",
			"OPENAI_API_KEY",
			"OPENAI_MODEL",
			"OPENAI_API_BASE",
			"OPENAI_BASE_URL",
			"LLM_RESPONSE_STREAM",
			"TOPSAILAI_LLM_RESPONSE_EVENTS_ENABLED",
			"TOPSAILAI_LLM_FIRST_BYTE_TIMEOUT",
		}
	case RoleMockLLM:
		// The mock LLM server takes its behaviour from argv, not environment.
		specific = nil
	default:
		// Unknown role: allowedKeys still returns only the base whitelist, and
		// applyOverrides refuses every override below.
	}
	for _, key := range specific {
		allowed[key] = true
	}
	return allowed
}

// applyOverrides parses KEY=VALUE entries and refuses a key outside the role's
// whitelist.
func applyOverrides(role Role, allowed map[string]bool, values map[string]string, overrides []string) error {
	for _, entry := range overrides {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			return fmt.Errorf("invalid environment override %q: expected KEY=VALUE", entry)
		}
		if !allowed[key] {
			return fmt.Errorf("environment key %s is not whitelisted for role %s", key, role)
		}
		values[key] = value
	}
	return nil
}

// Redact renders a credential for preflight output without exposing its value.
// The length is printed so two different credentials can still be told apart
// when diagnosing a run, without the secret ever reaching a log.
func Redact(name, value string) string {
	if value == "" {
		return name + "=<unset>"
	}
	return fmt.Sprintf("%s=<redacted len=%d>", name, len(value))
}

// EnsureDirectory validates that path is inside root and is an existing
// directory, creating it when missing. Every writable path the harness hands to
// a child goes through this check.
func EnsureDirectory(root, path string) (string, error) {
	resolved, err := ResolveInside(root, path)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(resolved, 0o755); err != nil {
		return "", fmt.Errorf("create directory %s: %w", resolved, err)
	}
	return resolved, nil
}

// WriteFileInside writes data to path and refuses a destination outside root.
func WriteFileInside(root, path string, data []byte, mode os.FileMode) (string, error) {
	resolved, err := ResolveInside(root, path)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
		return "", fmt.Errorf("create parent of %s: %w", resolved, err)
	}
	if err := os.WriteFile(resolved, data, mode); err != nil {
		return "", fmt.Errorf("write %s: %w", resolved, err)
	}
	return resolved, nil
}
