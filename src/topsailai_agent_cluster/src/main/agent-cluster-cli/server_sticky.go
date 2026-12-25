package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// stickyProfileRelativePath is the default file that remembers the last Server
// that answered.
//
// It sits beside the per-user configuration and history files, so one directory
// holds this operator's CLI state. The name is a profile name, never a URL or a
// token: a URL would be a second spelling of a Server the operator already named,
// and a token in a state file would be a credential copy nobody rotates.
const stickyProfileRelativePath = ".topsailai/.topsailai_agent_cluster.server-profile"

// stickyProfilePath returns the configured file, or the per-user default.
//
// An empty result means no path could be resolved, which is not an error: the
// sticky preference is a convenience, and a CLI that refused to start because it
// could not name a file would be unusable for the reason it is least needed.
func stickyProfilePath(lookup func(string) string, home string) string {
	if configured := cliEnvironmentValue(lookup, cliServerProfileStickyFileEnv); configured != "" {
		return configured
	}
	if strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, filepath.FromSlash(stickyProfileRelativePath))
}

// readStickyProfile returns the remembered profile name, or an empty string.
//
// Every failure yields an empty string rather than an error, because the file is
// advisory. A missing file is the normal first run, an unreadable file is a
// permissions problem the operator will notice elsewhere, and a stale name is
// handled by preferStickyAfterHead. Turning any of those into a startup failure would make
// a convenience able to break the CLI.
func readStickyProfile(path string) string {
	if path == "" {
		return ""
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(content))
}

// writeStickyProfile records the profile that answered.
//
// The write is best effort and its error is returned so the caller can report it
// as a diagnostic. A failed write must not fail the invocation: the request
// already succeeded, and refusing to report that because a preference file could
// not be written would turn a working command into a failure.
//
// The file is created with 0600 because it records which Server this operator
// uses, which is operational information rather than a secret, but a per-user
// state file has no reason to be readable by anyone else.
func writeStickyProfile(path, name string) error {
	if path == "" || name == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("remember Server profile: %w", err)
	}
	if err := os.WriteFile(path, []byte(name+"\n"), 0o600); err != nil {
		return fmt.Errorf("remember Server profile: %w", err)
	}
	return nil
}

// preferStickyAfterHead orders the candidates so the configured head is probed
// first and the remembered profile is tried next.
//
// The head keeps its place because the CLI mirrors the Endpoint's failback: an
// Endpoint returns to the first configured Server once that Server answers again,
// so a CLI that let a remembered secondary displace the head would read the
// secondary while the fleet had already returned to the primary, and the empty
// inventory would look like a total outage. Probing the head first is what keeps
// the CLI in the same world as the fleet.
//
// The remembered profile is tried next, before the remaining candidates, so the
// operator's last working Server is still the first fallback. Everything after it
// keeps the configured order, so the preference is a rotation of the tail rather
// than a reordering.
//
// A remembered name that is not in the list is ignored. That happens when the
// operator edits the group, and honouring it would mean probing a Server that is
// no longer configured.
//
// A group of one is returned unchanged, because there is nothing to prefer.
func preferStickyAfterHead(candidates []ServerTarget, sticky string) []ServerTarget {
	if len(candidates) < 2 || sticky == "" || candidates[0].Profile == sticky {
		return candidates
	}
	remembered := -1
	for index := 1; index < len(candidates); index++ {
		if candidates[index].Profile == sticky {
			remembered = index
			break
		}
	}
	if remembered < 0 {
		return candidates
	}
	ordered := make([]ServerTarget, 0, len(candidates))
	ordered = append(ordered, candidates[0], candidates[remembered])
	for index := 1; index < len(candidates); index++ {
		if index == remembered {
			continue
		}
		ordered = append(ordered, candidates[index])
	}
	return ordered
}

// stickyProfilePathFromProcess is the shipped entry point. It reads the real
// environment and the real home directory once, so the resolution rules above stay
// testable while the binary still configures itself from its own process.
//
// An unresolvable home directory only means the default path is absent, which is
// not an error: the preference is advisory and its absence is the normal first
// run.
func stickyProfilePathFromProcess() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	return stickyProfilePath(os.Getenv, home)
}
