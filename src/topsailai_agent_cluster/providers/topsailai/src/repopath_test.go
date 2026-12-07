package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// clusterModulePath is the module path of the Agent Cluster project this
// workspace belongs to.
const clusterModulePath = "topsailai_agent_cluster"

// clusterProjectRoot returns the Agent Cluster project directory.
//
// The guards in this workspace read files that belong to the cluster project,
// such as the shipped control action catalog and the protocol schema. Those
// files are not part of this workspace, so their location has to be discovered
// rather than counted.
//
// Counting directory levels is what this function replaces. The previous guards
// used a literal "../../conf/..." style path, which silently pointed at a
// different directory the moment this workspace gained a source directory. A
// guard that cannot read its file fails, but a guard that reads the wrong file
// and finds nothing to complain about passes, and the two are indistinguishable
// from the test result alone.
//
// The root is found by module identity: walk up from the working directory until
// a go.mod declares the cluster module. Identity is used instead of a fixed depth
// because this workspace may be nested at any depth below the project, and a
// depth is a position rather than an identity.
func clusterProjectRoot(t *testing.T) string {
	t.Helper()
	directory, err := os.Getwd()
	if err != nil {
		t.Fatalf("resolve the working directory: %v", err)
	}
	for {
		if moduleName(t, filepath.Join(directory, "go.mod")) == clusterModulePath {
			return directory
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatalf("no go.mod declaring module %q was found above %s, so this guard cannot locate the cluster project", clusterModulePath, mustWorkingDirectory(t))
		}
		directory = parent
	}
}

// clusterPath joins parts onto the cluster project root.
func clusterPath(t *testing.T, parts ...string) string {
	t.Helper()
	return filepath.Join(append([]string{clusterProjectRoot(t)}, parts...)...)
}

// topsailaiSourceRootEnv names the TopsailAI project source root when it cannot
// be discovered from the cluster project's own location. It has no default,
// because a personal checkout path must never be committed.
const topsailaiSourceRootEnv = "AGENT_CLUSTER_TEST_PROVIDER_TOPSAILAI_SOURCE_ROOT"

// topsailaiSourceCandidates lists the roots searched for the TopsailAI project
// when the environment names none.
//
// The empty entry is the sibling layout, where both projects are checked out
// under one parent. The remaining entries are the layout this repository is
// developed on, where the TopsailAI project sits at the filesystem root and
// nests its sources under src/. A candidate is only a place to look: the project
// is identified by the provider CLI it contains, never by the candidate's own
// name, so a wrong candidate is skipped rather than trusted.
var topsailaiSourceCandidates = []string{
	"",
	"/TopsailAI/src",
}

// siblingProjectRoot returns the source root of the TopsailAI project that this
// provider drives.
//
// The provider's own guards read the business CLI it wraps, so they need that
// project's location. Three sources are tried in order, and each is verified by
// the provider CLI it must contain rather than by its own name:
//
//  1. AGENT_CLUSTER_TEST_PROVIDER_TOPSAILAI_SOURCE_ROOT, when set. A configured value that does
//     not hold the provider CLI is a hard failure, because a wrong configuration
//     must never degrade into a silent skip.
//  2. Each candidate root, and each candidate's immediate children. Searching a
//     child is what lets a candidate name a source directory such as
//     /TopsailAI/src while the project itself is one level below it.
//  3. Nothing found: skip, naming the environment variable, so the guard is
//     visibly not running instead of failing for a reason unrelated to the code
//     it checks.
func siblingProjectRoot(t *testing.T) string {
	t.Helper()
	if configured := os.Getenv(topsailaiSourceRootEnv); configured != "" {
		root, err := filepath.Abs(configured)
		if err != nil {
			t.Fatalf("%s=%q is not a usable path: %v", topsailaiSourceRootEnv, configured, err)
		}
		if !containsProviderCLI(root) {
			t.Fatalf("%s=%q does not contain cli/cli_topsailai, so it is not the TopsailAI project",
				topsailaiSourceRootEnv, configured)
		}
		return root
	}
	for _, candidate := range topsailaiSourceCandidates {
		root := candidate
		if root == "" {
			root = filepath.Join(filepath.Dir(clusterProjectRoot(t)), "topsailai")
		}
		if found, ok := findProviderCLI(root); ok {
			return found
		}
	}
	t.Skipf("the TopsailAI project was not found under %v and %s is unset, so this guard cannot read the provider source",
		topsailaiSourceCandidates, topsailaiSourceRootEnv)
	return ""
}

// findProviderCLI returns the directory holding the provider business CLI,
// checking root itself and then its immediate children.
//
// The child level exists because a candidate may name a source directory rather
// than the project: /TopsailAI/src holds the project at /TopsailAI/src/topsailai.
// Only immediate children are searched, so the cost stays bounded and a deep
// unrelated tree cannot be mistaken for the project.
func findProviderCLI(root string) (string, bool) {
	if containsProviderCLI(root) {
		return root, true
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", false
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		child := filepath.Join(root, entry.Name())
		if containsProviderCLI(child) {
			return child, true
		}
	}
	return "", false
}

// containsProviderCLI reports whether root holds the provider business CLI.
func containsProviderCLI(root string) bool {
	info, err := os.Stat(filepath.Join(root, "cli", "cli_topsailai"))
	return err == nil && info.IsDir()
}

// siblingPath joins parts onto the TopsailAI project root.
func siblingPath(t *testing.T, parts ...string) string {
	t.Helper()
	return filepath.Join(append([]string{siblingProjectRoot(t)}, parts...)...)
}

// moduleName returns the module path declared by one go.mod file, or an empty
// string when the file is absent or declares no module.
func moduleName(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(content), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, "module "))
		}
	}
	return ""
}

// mustWorkingDirectory returns the working directory for a failure message.
func mustWorkingDirectory(t *testing.T) string {
	t.Helper()
	directory, err := os.Getwd()
	if err != nil {
		return "(unknown)"
	}
	return directory
}
