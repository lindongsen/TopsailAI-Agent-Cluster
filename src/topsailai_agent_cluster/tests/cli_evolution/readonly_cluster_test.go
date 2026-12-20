//go:build clievolution

package clievolution

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// TestReadOnlyCommandsAgainstIsolatedCluster drives every standalone read
// command through the real CLI, Server, Endpoint and Mock Provider. The Mock
// record file separates persisted projections from live Provider reads.
func TestReadOnlyCommandsAgainstIsolatedCluster(t *testing.T) {
	run, err := CreateRunRoot(newRunID("s3-readonly"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	cluster, err := StartCluster(run, ClusterOptions{
		MockMode:    MockModeMixed,
		EndpointEnv: []string{"AGENT_CLUSTER_TEST_COLLECTION_DELAY_MS=600000"},
	})
	if err != nil {
		removeS3RunRoot(t, run)
		t.Fatalf("StartCluster: %v", err)
	}
	t.Cleanup(func() {
		if err := cluster.Stop(); err != nil {
			t.Errorf("Stop: %v", err)
		}
		removeS3RunRoot(t, run)
	})

	// The first collection is complete before StartCluster returns. With the
	// periodic delay frozen, every later discovery increment belongs to refresh.
	initialDiscoveries := mustDiscoveryCount(t, cluster)
	initialRecords := mustProviderRecords(t, cluster)

	listJSON := runReadPair(t, cluster, []string{"list"}, "Mock Session", true)
	var rows []struct {
		ClusterSessionID  string `json:"cluster_session_id"`
		ProviderSessionID string `json:"provider_session_id"`
	}
	if err := json.Unmarshal([]byte(listJSON.Stdout), &rows); err != nil {
		t.Fatalf("decode list JSON: %v\n%s", err, listJSON.Stdout)
	}
	if len(rows) != 2 {
		t.Fatalf("list JSON rows=%d want 2: %s", len(rows), listJSON.Stdout)
	}
	stableID := ""
	for _, row := range rows {
		if row.ProviderSessionID == "session:stable" {
			stableID = row.ClusterSessionID
		}
	}
	if stableID == "" {
		t.Fatalf("list JSON has no session:stable row: %s", listJSON.Stdout)
	}

	runReadPair(t, cluster, []string{"endpoints"}, cluster.EndpointID, true)
	runReadPair(t, cluster, []string{"show", cluster.EndpointID}, "capabilities", true)
	runReadPair(t, cluster, []string{"show", stableID}, stableID, true)
	assertProviderDelta(t, cluster, len(initialRecords), nil)
	if got := mustDiscoveryCount(t, cluster); got != initialDiscoveries {
		t.Fatalf("persisted projection reads changed discoveries: got %d want %d", got, initialDiscoveries)
	}

	before := len(mustProviderRecords(t, cluster))
	runReadPair(t, cluster, []string{"info", stableID}, "fixture task", true)
	assertProviderDelta(t, cluster, before, []string{"session.detail", "session.detail"})

	before = len(mustProviderRecords(t, cluster))
	runReadPair(t, cluster, []string{"history", cluster.EndpointID}, "Stopped Session", true)
	runReadPair(t, cluster, []string{"messages", cluster.EndpointID, "session:stable"}, "operator wrote this", true)
	assertProviderDelta(t, cluster, before, nil)

	before = len(mustProviderRecords(t, cluster))
	runReadPair(t, cluster, []string{"model", cluster.EndpointID, "session:stable"}, "fixture-model-a", true)
	assertProviderDelta(t, cluster, before, []string{"model.catalog", "model.catalog"})

	before = len(mustProviderRecords(t, cluster))
	runReadPair(t, cluster, []string{"model", "registry", cluster.EndpointID}, "fixture-model-a", true)
	assertProviderDelta(t, cluster, before, []string{"model.registry", "model.registry"})

	before = len(mustProviderRecords(t, cluster))
	runReadPair(t, cluster, []string{"profile", cluster.EndpointID}, "Mock", true)
	assertProviderDelta(t, cluster, before, nil)

	before = len(mustProviderRecords(t, cluster))
	runReadPair(t, cluster, []string{"project", cluster.EndpointID}, "mock", true)
	assertProviderDelta(t, cluster, before, []string{"project.catalog", "project.catalog"})

	before = len(mustProviderRecords(t, cluster))
	runReadPair(t, cluster, []string{"logs", cluster.EndpointID, stableID}, "provider output marker", true)
	assertProviderDelta(t, cluster, before, []string{"output.read", "output.read"})

	before = len(mustProviderRecords(t, cluster))
	runReadPair(t, cluster, []string{"events", cluster.EndpointID, stableID, "--max-events", "3", "--all"}, "fixture progress", false)
	assertProviderDelta(t, cluster, before, []string{"follow_events", "follow_events"})

	// A fresh cluster has no command record. Both output modes must preserve the
	// not_found failure and must not call the Provider.
	before = len(mustProviderRecords(t, cluster))
	runReadFailurePair(t, cluster, []string{"status", "cmd-missing"}, "not_found")
	assertProviderDelta(t, cluster, before, nil)

	beforeDiscoveries := mustDiscoveryCount(t, cluster)
	runReadPair(t, cluster, []string{"refresh", cluster.EndpointID}, "Mock Session", true)
	if got := mustDiscoveryCount(t, cluster); got != beforeDiscoveries+2 {
		t.Fatalf("two refresh forms changed discoveries from %d to %d, want %d", beforeDiscoveries, got, beforeDiscoveries+2)
	}
}

// TestReadOnlyPolicyDenialStopsBeforeProvider proves the CLI carries the
// run-owned Endpoint token and that a real restrictive policy refuses a live
// read before the Mock Provider is invoked.
func TestReadOnlyPolicyDenialStopsBeforeProvider(t *testing.T) {
	run, err := CreateRunRoot(newRunID("s3-policy"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	policyDir, err := EnsureDirectory(run.Root, run.Path("config", "access-policy"))
	if err != nil {
		removeS3RunRoot(t, run)
		t.Fatalf("EnsureDirectory: %v", err)
	}
	const endpointToken = "s3-policy-endpoint-token"
	if _, err := WriteFileInside(run.Root, run.Path("config", "access-policy", "deny.conf"), []byte("token "+endpointToken+"\ndeny-all\n"), 0o600); err != nil {
		removeS3RunRoot(t, run)
		t.Fatalf("WriteFileInside: %v", err)
	}
	cluster, err := StartCluster(run, ClusterOptions{
		MockMode:        MockModeOne,
		EndpointToken:   endpointToken,
		AccessPolicyDir: policyDir,
		EndpointEnv:     []string{"AGENT_CLUSTER_TEST_COLLECTION_DELAY_MS=600000"},
	})
	if err != nil {
		removeS3RunRoot(t, run)
		t.Fatalf("StartCluster: %v", err)
	}
	t.Cleanup(func() {
		if err := cluster.Stop(); err != nil {
			t.Errorf("Stop: %v", err)
		}
		removeS3RunRoot(t, run)
	})
	before := len(mustProviderRecords(t, cluster))
	runReadFailurePair(t, cluster, []string{"logs", cluster.EndpointID, "missing-session"}, "policy_denied")
	assertProviderDelta(t, cluster, before, nil)
}

// TestReadOnlyOfflineRefusalUsesPersistedState stops only the isolated Endpoint,
// then proves a live read is refused before Provider invocation while the Server
// stays available for persisted projections.
func TestReadOnlyOfflineRefusalUsesPersistedState(t *testing.T) {
	run, err := CreateRunRoot(newRunID("s3-offline"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	cluster, err := StartCluster(run, ClusterOptions{MockMode: MockModeOne, EndpointEnv: []string{"AGENT_CLUSTER_TEST_COLLECTION_DELAY_MS=600000"}})
	if err != nil {
		removeS3RunRoot(t, run)
		t.Fatalf("StartCluster: %v", err)
	}
	t.Cleanup(func() {
		if err := cluster.Stop(); err != nil {
			t.Errorf("Stop: %v", err)
		}
		removeS3RunRoot(t, run)
	})
	before := len(mustProviderRecords(t, cluster))
	if err := cluster.StopEndpoint(); err != nil {
		t.Fatalf("StopEndpoint: %v", err)
	}
	if err := cluster.WaitEndpointState("offline", 10*time.Second); err != nil {
		t.Fatalf("WaitEndpointState: %v", err)
	}
	runReadFailurePair(t, cluster, []string{"history", cluster.EndpointID}, "connection_state=offline")
	assertProviderDelta(t, cluster, before, nil)
	runReadPair(t, cluster, []string{"endpoints"}, "offline", true)
}

func runReadPair(t *testing.T, cluster *Cluster, args []string, want string, JSON bool) CLIResult {
	t.Helper()
	plain := runCLIExpect(t, cluster, args, 0, want)
	t.Logf("S3 output plain %s exit=%d stdout=%q stderr=%q", strings.Join(args, " "), plain.Code, plain.Stdout, plain.Stderr)
	jsonArgs := append([]string{"--json"}, args...)
	jsonResult := runCLIExpect(t, cluster, jsonArgs, 0, want)
	if JSON {
		assertSingleJSONDocument(t, jsonResult.Stdout)
	}
	t.Logf("S3 output json %s exit=%d stdout=%q stderr=%q", strings.Join(args, " "), jsonResult.Code, jsonResult.Stdout, jsonResult.Stderr)
	return jsonResult
}

func runReadFailurePair(t *testing.T, cluster *Cluster, args []string, want string) {
	t.Helper()
	for _, prefix := range [][]string{nil, {"--json"}} {
		actual := append(append([]string(nil), prefix...), args...)
		result := runCLIExpect(t, cluster, actual, 2, want)
		t.Logf("S3 output failure %s exit=%d stdout=%q stderr=%q", strings.Join(actual, " "), result.Code, result.Stdout, result.Stderr)
	}
}

func runCLIExpect(t *testing.T, cluster *Cluster, args []string, code int, want string) CLIResult {
	t.Helper()
	result, err := cluster.RunCLI("", args...)
	if err != nil {
		t.Fatalf("RunCLI %v: %v", args, err)
	}
	if result.Code != code {
		t.Fatalf("%v exit=%d want=%d stdout=%q stderr=%q", args, result.Code, code, result.Stdout, result.Stderr)
	}
	combined := result.Stdout + result.Stderr
	if want != "" && !strings.Contains(combined, want) {
		t.Fatalf("%v output lacks %q: stdout=%q stderr=%q", args, want, result.Stdout, result.Stderr)
	}
	return result
}

func mustProviderRecords(t *testing.T, cluster *Cluster) []ProviderRecord {
	t.Helper()
	records, err := cluster.ProviderRecords()
	if err != nil {
		t.Fatalf("ProviderRecords: %v", err)
	}
	return records
}

func assertProviderDelta(t *testing.T, cluster *Cluster, before int, want []string) {
	t.Helper()
	records := mustProviderRecords(t, cluster)
	if before > len(records) {
		t.Fatalf("Provider record count shrank from %d to %d", before, len(records))
	}
	got := make([]string, 0, len(records)-before)
	for _, record := range records[before:] {
		got = append(got, record.Kind)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("Provider record delta=%v want=%v", got, want)
	}
}

func mustDiscoveryCount(t *testing.T, cluster *Cluster) int {
	t.Helper()
	count, err := cluster.DiscoveryCount()
	if err != nil {
		t.Fatalf("DiscoveryCount: %v", err)
	}
	return count
}

func removeS3RunRoot(t *testing.T, run *RunRoot) {
	t.Helper()
	if run == nil || run.Root == "" {
		return
	}
	if err := removeRunRoot(run.Root, func(format string, args ...any) { t.Logf(format, args...) }); err != nil && !os.IsNotExist(err) {
		t.Errorf("remove run root: %v", err)
	}
}

// TestReadOnlyDegradedEndpointRefusesBeforeProvider drives the degraded state
// through the real Server expiry sweep: the Endpoint is stopped, the offline
// window elapses, and the Server degrades the record and drops its inventory.
// Every read that would need the machine is refused with the degraded message
// and no Provider invocation is recorded.
func TestReadOnlyDegradedEndpointRefusesBeforeProvider(t *testing.T) {
	run, err := CreateRunRoot(newRunID("s3-degraded"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	cluster, err := StartCluster(run, ClusterOptions{
		MockMode: MockModeOne,
		ServerEnv: []string{
			"AGENT_CLUSTER_SERVER_ENDPOINT_EXPIRY=2s",
			"AGENT_CLUSTER_SERVER_ENDPOINT_DEGRADED_RETENTION=1h",
		},
		EndpointEnv: []string{"AGENT_CLUSTER_TEST_COLLECTION_DELAY_MS=600000"},
	})
	if err != nil {
		removeS3RunRoot(t, run)
		t.Fatalf("StartCluster: %v", err)
	}
	t.Cleanup(func() {
		if err := cluster.Stop(); err != nil {
			t.Errorf("Stop: %v", err)
		}
		removeS3RunRoot(t, run)
	})
	before := len(mustProviderRecords(t, cluster))
	if err := cluster.StopEndpoint(); err != nil {
		t.Fatalf("StopEndpoint: %v", err)
	}
	if err := cluster.WaitEndpointState("degraded", 20*time.Second); err != nil {
		t.Fatalf("WaitEndpointState: %v", err)
	}
	runReadFailurePair(t, cluster, []string{"show", cluster.EndpointID}, "is degraded")
	runReadFailurePair(t, cluster, []string{"refresh", cluster.EndpointID}, "is degraded")
	runReadPair(t, cluster, []string{"endpoints"}, "degraded", true)
	// A degraded endpoint has no inventory, so the default list hides it and
	// prints the empty placeholder; --all keeps the placeholder row.
	runCLIExpect(t, cluster, []string{"list"}, 0, "no sessions")
	runCLIExpect(t, cluster, []string{"--json", "list"}, 0, "[]")
	runReadPair(t, cluster, []string{"list", "--all"}, "no sessions", true)
	assertProviderDelta(t, cluster, before, nil)
}

// TestReadOnlyFailedDiscoveryKeepsPersistedReadsWorking starts the Mock Provider
// in its failing discovery mode. The Endpoint still connects and publishes a
// report whose adapter data is unknown, so persisted projections keep answering
// while live reads report the Provider failure without a recorded invocation.
func TestReadOnlyFailedDiscoveryKeepsPersistedReadsWorking(t *testing.T) {
	run, err := CreateRunRoot(newRunID("s3-faildiscovery"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	cluster, err := StartCluster(run, ClusterOptions{
		MockMode:    MockModeFail,
		EndpointEnv: []string{"AGENT_CLUSTER_TEST_COLLECTION_DELAY_MS=600000"},
	})
	if err != nil {
		removeS3RunRoot(t, run)
		t.Fatalf("StartCluster: %v", err)
	}
	t.Cleanup(func() {
		if err := cluster.Stop(); err != nil {
			t.Errorf("Stop: %v", err)
		}
		removeS3RunRoot(t, run)
	})
	before := len(mustProviderRecords(t, cluster))
	runReadPair(t, cluster, []string{"list"}, "no sessions", false)
	runReadPair(t, cluster, []string{"endpoints"}, cluster.EndpointID, true)
	runReadFailurePair(t, cluster, []string{"logs", cluster.EndpointID, "missing-session"}, "unknown_resource")
	runReadFailurePair(t, cluster, []string{"model", cluster.EndpointID, "session:stable"}, "provider_error")
	// history is a live query whose Provider kind is not recorded, so it still
	// answers from the Mock Provider while the record file stays unchanged.
	runReadPair(t, cluster, []string{"history", cluster.EndpointID}, "Stopped Session", true)
	assertProviderDelta(t, cluster, before, nil)
}

// TestReadOnlyStaleInventoryAfterFailedRefresh proves a failed refresh keeps the
// previous sessions as stale rather than dropping them, and that a persisted
// projection reports the incomplete inventory instead of a live controller.
func TestReadOnlyStaleInventoryAfterFailedRefresh(t *testing.T) {
	run, err := CreateRunRoot(newRunID("s3-stale"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	cluster, err := StartCluster(run, ClusterOptions{
		MockMode:      MockModeOne,
		MockExtraArgs: []string{"--fail-after-n", "1"},
		EndpointEnv:   []string{"AGENT_CLUSTER_TEST_COLLECTION_DELAY_MS=600000"},
	})
	if err != nil {
		removeS3RunRoot(t, run)
		t.Fatalf("StartCluster: %v", err)
	}
	t.Cleanup(func() {
		if err := cluster.Stop(); err != nil {
			t.Errorf("Stop: %v", err)
		}
		removeS3RunRoot(t, run)
	})
	before := len(mustProviderRecords(t, cluster))
	// The first discovery succeeded; this refresh is the second discovery and
	// fails, so the report keeps the previous session marked stale.
	runReadPair(t, cluster, []string{"refresh", cluster.EndpointID}, "Mock Session", true)
	listJSON := runReadPair(t, cluster, []string{"list"}, "Mock Session", true)
	if !strings.Contains(listJSON.Stdout, `"stale": true`) {
		t.Fatalf("stale refresh did not mark the row stale: %s", listJSON.Stdout)
	}
	runReadFailurePair(t, cluster, []string{"drive", "status", cluster.EndpointID, "session:stable"}, "inventory is incomplete")
	assertProviderDelta(t, cluster, before, nil)
}

// TestReadOnlyMissingIdentifiersAndProjections covers the missing-endpoint and
// missing-session refusals, the persisted drive-status projection, the list
// variants and the unverified-generation events refusal.
func TestReadOnlyMissingIdentifiersAndProjections(t *testing.T) {
	run, err := CreateRunRoot(newRunID("s3-missing"))
	if err != nil {
		t.Fatalf("CreateRunRoot: %v", err)
	}
	cluster, err := StartCluster(run, ClusterOptions{
		MockMode:    MockModeMixed,
		EndpointEnv: []string{"AGENT_CLUSTER_TEST_COLLECTION_DELAY_MS=600000"},
	})
	if err != nil {
		removeS3RunRoot(t, run)
		t.Fatalf("StartCluster: %v", err)
	}
	t.Cleanup(func() {
		if err := cluster.Stop(); err != nil {
			t.Errorf("Stop: %v", err)
		}
		removeS3RunRoot(t, run)
	})
	before := len(mustProviderRecords(t, cluster))
	for _, args := range [][]string{
		{"history", "missing-endpoint"},
		{"profile", "missing-endpoint"},
		{"project", "missing-endpoint"},
		{"model", "registry", "missing-endpoint"},
	} {
		runReadFailurePair(t, cluster, args, `endpoint "missing-endpoint" was not found`)
	}
	runReadFailurePair(t, cluster, []string{"info", "missing-session"}, `session "missing-session" was not found on any endpoint`)
	runReadFailurePair(t, cluster, []string{"show", "missing-id"}, `endpoint or session "missing-id" was not found`)
	runReadFailurePair(t, cluster, []string{"logs", cluster.EndpointID, "missing-session"}, "unknown_resource")
	runReadFailurePair(t, cluster, []string{"messages", cluster.EndpointID, "missing-session"}, "session_not_found")
	runReadFailurePair(t, cluster, []string{"model", cluster.EndpointID, "missing-session"}, "provider_error")

	// drive status is a persisted projection: it reads the committed inventory
	// and reports the absent controller summary as not observed.
	runCLIExpect(t, cluster, []string{"drive", "status", cluster.EndpointID, "session:stable"}, 0, "drive_state: not_reported")
	driveJSON := runCLIExpect(t, cluster, []string{"--json", "drive", "status", cluster.EndpointID, "session:stable"}, 0, `"drive": null`)
	assertSingleJSONDocument(t, driveJSON.Stdout)

	runReadPair(t, cluster, []string{"list", "--all"}, "Mock Session", false)
	runReadPair(t, cluster, []string{"list", "--clean"}, "Mock Session", false)

	// The stopped row carries no verified generation, so an event stream is
	// refused locally before any Provider invocation.
	runReadFailurePair(t, cluster, []string{"events", cluster.EndpointID, "session:stopped"}, "has no verified generation")
	assertProviderDelta(t, cluster, before, nil)
}
