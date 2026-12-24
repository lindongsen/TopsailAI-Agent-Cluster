package endpoint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
)

// writePersonalizationFile creates one file under a temporary directory and
// returns its absolute path.
func writePersonalizationFile(t *testing.T, name string, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write fixture %s: %v", path, err)
	}
	return path
}

// TestReadPersonalizationReportsEveryConfiguredShape proves one read answers for
// a readable file, a missing file and a directory together. One unreadable entry
// must not hide the rest of the configuration the operator is inspecting.
func TestReadPersonalizationReportsEveryConfiguredShape(t *testing.T) {
	readable := writePersonalizationFile(t, "ac-test.md", "# personalization\nbe concise\n")
	missing := filepath.Join(t.TempDir(), "absent.md")
	directory := t.TempDir()

	service := &Service{personalizationFiles: []string{readable, missing, directory}}
	document, err := service.readPersonalization()
	if err != nil {
		t.Fatalf("readPersonalization: %v", err)
	}
	if len(document.Files) != 3 {
		t.Fatalf("got %d entries, want 3", len(document.Files))
	}
	if document.Files[0].Path != readable || !document.Files[0].Readable {
		t.Fatalf("first entry is %+v, want the readable file", document.Files[0])
	}
	if document.Files[0].Content != "# personalization\nbe concise\n" {
		t.Fatalf("first body is %q, want the file body", document.Files[0].Content)
	}
	if document.Files[0].SizeBytes != int64(len("# personalization\nbe concise\n")) {
		t.Fatalf("first size is %d, want the real size", document.Files[0].SizeBytes)
	}
	if document.Files[1].Readable || document.Files[1].ReadError == "" {
		t.Fatalf("missing entry is %+v, want unreadable with a reason", document.Files[1])
	}
	if document.Files[1].SizeBytes != -1 {
		t.Fatalf("missing size is %d, want -1 rather than a fabricated zero", document.Files[1].SizeBytes)
	}
	if !strings.Contains(document.Files[2].ReadError, "not a regular file") {
		t.Fatalf("directory reason is %q, want the not-a-regular-file text", document.Files[2].ReadError)
	}
	if err := protocol.ValidatePersonalization(document); err != nil {
		t.Fatalf("composed document violates the contract: %v", err)
	}
}

// TestReadPersonalizationPreservesConfiguredOrder proves the read does not sort
// or reorder, because the configured order is the injection order.
func TestReadPersonalizationPreservesConfiguredOrder(t *testing.T) {
	first := writePersonalizationFile(t, "a.md", "first")
	second := writePersonalizationFile(t, "b.md", "second")
	third := writePersonalizationFile(t, "c.md", "third")

	service := &Service{personalizationFiles: []string{third, first, second}}
	document, err := service.readPersonalization()
	if err != nil {
		t.Fatalf("readPersonalization: %v", err)
	}
	got := []string{document.Files[0].Path, document.Files[1].Path, document.Files[2].Path}
	want := []string{third, first, second}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("order is %v, want the configured order %v", got, want)
		}
	}
}

// TestReadPersonalizationWithoutConfigurationIsARealAnswer proves an unconfigured
// Endpoint reports an empty list rather than an error. An empty list is the normal
// state of a deployment that wrote no personalization, so refusing it would make a
// healthy node look broken.
func TestReadPersonalizationWithoutConfigurationIsARealAnswer(t *testing.T) {
	service := &Service{}
	document, err := service.readPersonalization()
	if err != nil {
		t.Fatalf("readPersonalization: %v", err)
	}
	if document.Files == nil {
		t.Fatal("Files is nil, want an empty slice so the surface renders none rather than absent")
	}
	if len(document.Files) != 0 {
		t.Fatalf("got %d entries, want none", len(document.Files))
	}
	if document.ObservedAtMS <= 0 {
		t.Fatalf("ObservedAtMS is %d, want a real observation time", document.ObservedAtMS)
	}
}

// TestReadPersonalizationTruncatesAnOversizedFile proves a body above the bound is
// capped and labelled, never presented as the whole file.
func TestReadPersonalizationTruncatesAnOversizedFile(t *testing.T) {
	path := writePersonalizationFile(t, "huge.md", strings.Repeat("a", protocol.MaxPersonalizationContentBytes+1024))

	service := &Service{personalizationFiles: []string{path}}
	document, err := service.readPersonalization()
	if err != nil {
		t.Fatalf("readPersonalization: %v", err)
	}
	if !document.Files[0].Truncated {
		t.Fatal("oversized file is not labelled truncated")
	}
	if len(document.Files[0].Content) != protocol.MaxPersonalizationContentBytes {
		t.Fatalf("body is %d bytes, want the bound %d", len(document.Files[0].Content), protocol.MaxPersonalizationContentBytes)
	}
	if document.Files[0].SizeBytes != int64(protocol.MaxPersonalizationContentBytes+1024) {
		t.Fatalf("size is %d, want the real file size rather than the capped body size", document.Files[0].SizeBytes)
	}
}
