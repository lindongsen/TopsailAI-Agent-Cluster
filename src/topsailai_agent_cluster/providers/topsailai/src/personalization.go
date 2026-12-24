package main

import (
	"os"
	"path/filepath"
	"strings"
)

// personalizationEnvironment names the Endpoint-local personalization markdown the
// Provider injects into every agent it starts.
//
// The value is a comma-separated list of absolute markdown paths and is read once
// at the process boundary and passed down, exactly like the task directory and the
// project root. An empty value injects nothing: a node whose operator has written
// no personalization must not receive content nobody chose.
const personalizationEnvironment = "AGENT_CLUSTER_ENDPOINT_PERSONALIZATION_FILES"

// systemPromptExtraFilesEnvironment is the TopsailAI core variable that splices
// prompt files into the system prompt's extra section.
//
// This is provider vocabulary and stays inside this project. The Cluster never
// names it, because the Cluster defines its own contract and an adapter maps that
// contract onto whatever the provider offers.
const systemPromptExtraFilesEnvironment = "SYSTEM_PROMPT_EXTRA_FILES"

// resolvePersonalization reads the configured personalization files once at startup.
//
// Order is preserved, because the operator wrote the list in the order the files
// should be read. A path that is not an absolute existing regular file is dropped
// rather than passed through: the core reads these files at import time and raises
// FileNotFoundError for a missing one, so forwarding a stale path would fail the
// agent launch instead of degrading to no personalization.
//
// The Endpoint validates the same list at its own startup, so this is a second
// check rather than the only one. It exists because the Provider is an independent
// executable that can be started with an environment the Endpoint did not build.
func resolvePersonalization(environment []string) []string {
	configured := strings.TrimSpace(environmentValue(environment, personalizationEnvironment))
	if configured == "" {
		return nil
	}
	files := make([]string, 0, len(strings.Split(configured, ",")))
	for _, entry := range strings.Split(configured, ",") {
		path := strings.TrimSpace(entry)
		if path == "" || !filepath.IsAbs(path) {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			continue
		}
		files = append(files, path)
	}
	if len(files) == 0 {
		return nil
	}
	return files
}

// personalizationEnvArg builds the launch option that injects the personalization.
//
// The core applies --env last, so this wins over any value the agent process would
// otherwise inherit. An empty list produces no argument at all, because passing an
// empty value would clear a personalization the deployment configured elsewhere.
func personalizationEnvArg(files []string) []string {
	if len(files) == 0 {
		return nil
	}
	return []string{"--env", systemPromptExtraFilesEnvironment + "=" + strings.Join(files, ",")}
}
