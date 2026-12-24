package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestValidatePersonalizationFilesAcceptsEmptyAndExistingFiles proves the two
// accepted shapes: an unset list, which disables the feature, and absolute paths
// to markdown files that exist.
func TestValidatePersonalizationFilesAcceptsEmptyAndExistingFiles(t *testing.T) {
	if err := validatePersonalizationFiles(nil); err != nil {
		t.Fatalf("empty personalization list must be accepted, got %v", err)
	}
	if err := validatePersonalizationFiles([]string{}); err != nil {
		t.Fatalf("empty personalization list must be accepted, got %v", err)
	}
	first := filepath.Join(t.TempDir(), "ac.topsail.md")
	second := filepath.Join(t.TempDir(), "shared.md")
	for _, file := range []string{first, second} {
		if err := os.WriteFile(file, []byte("# personalization\n"), 0o600); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
	}
	if err := validatePersonalizationFiles([]string{first, second}); err != nil {
		t.Fatalf("existing absolute files must be accepted, got %v", err)
	}
}

// TestValidatePersonalizationFilesRejectsUnusableValues proves every rejection
// names the setting. A relative path is rejected because the core prompt seam
// opens it from the agent process working directory; a missing path is rejected
// because the seam raises FileNotFoundError while the agent is starting, which
// names neither this setting nor the file.
func TestValidatePersonalizationFilesRejectsUnusableValues(t *testing.T) {
	directory := t.TempDir()
	missing := filepath.Join(directory, "absent.md")
	relative := "relative/path.md"
	dir := filepath.Join(directory, "a-directory")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("mkdir fixture: %v", err)
	}
	cases := []struct {
		name  string
		files []string
	}{
		{name: "relative", files: []string{relative}},
		{name: "missing", files: []string{missing}},
		{name: "not a regular file", files: []string{dir}},
		{name: "empty entry", files: []string{""}},
		{name: "second entry rejected", files: []string{filepath.Join(directory, "ok.md"), missing}},
	}
	ok := filepath.Join(directory, "ok.md")
	if err := os.WriteFile(ok, []byte("# ok\n"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	cases[4].files[0] = ok
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := validatePersonalizationFiles(testCase.files)
			if err == nil {
				t.Fatalf("validatePersonalizationFiles accepted %v", testCase.files)
			}
			if !strings.Contains(err.Error(), "personalization file") {
				t.Fatalf("error must name the setting, got %v", err)
			}
		})
	}
}

// TestValidateRejectsConfiguredPersonalizationFiles proves the setting is
// validated through the startup path, not only through the helper. A guard that
// exists but is never called is indistinguishable from no guard.
func TestValidateRejectsConfiguredPersonalizationFiles(t *testing.T) {
	cfg := Defaults("agent-cluster-endpoint")
	cfg.PersonalizationFiles = []string{"relative/path.md"}
	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate accepted a relative personalization file")
	}
	file := filepath.Join(t.TempDir(), "ac.topsail.md")
	if err := os.WriteFile(file, []byte("# personalization\n"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	cfg.PersonalizationFiles = []string{file}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate rejected an existing personalization file: %v", err)
	}
}

// TestPersonalizationFilesFromFlagAndEnvironment proves both spellings reach the
// configuration and that the order survives. A registered flag that is never
// parsed would look correct in the source and silently do nothing at runtime,
// and a sorted list would silently change which file the agent reads first.
func TestPersonalizationFilesFromFlagAndEnvironment(t *testing.T) {
	first := filepath.Join(t.TempDir(), "first.md")
	second := filepath.Join(t.TempDir(), "second.md")
	for _, file := range []string{first, second} {
		if err := os.WriteFile(file, []byte("# personalization\n"), 0o600); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
	}
	t.Setenv("AGENT_CLUSTER_ENDPOINT_PERSONALIZATION_FILES", first+","+second)
	cfg, err := Load([]string{"--endpoint-id", "e1"}, "endpoint")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cfg.PersonalizationFiles) != 2 || cfg.PersonalizationFiles[0] != first || cfg.PersonalizationFiles[1] != second {
		t.Fatalf("environment list = %v, want [%s %s]", cfg.PersonalizationFiles, first, second)
	}

	third := filepath.Join(t.TempDir(), "third.md")
	if err := os.WriteFile(third, []byte("# personalization\n"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	cfg, err = Load([]string{"--endpoint-id", "e1", "--personalization-files", third}, "endpoint")
	if err != nil {
		t.Fatalf("load with flag: %v", err)
	}
	if len(cfg.PersonalizationFiles) != 1 || cfg.PersonalizationFiles[0] != third {
		t.Fatalf("flag list = %v, want [%s]", cfg.PersonalizationFiles, third)
	}
}

// TestPersonalizationFilesDefaultIsEmpty proves the fail-closed default: a node
// whose operator configured nothing injects nothing.
func TestPersonalizationFilesDefaultIsEmpty(t *testing.T) {
	cfg, err := Load([]string{"--endpoint-id", "e1"}, "endpoint")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cfg.PersonalizationFiles) != 0 {
		t.Fatalf("default personalization list = %v, want empty", cfg.PersonalizationFiles)
	}
}