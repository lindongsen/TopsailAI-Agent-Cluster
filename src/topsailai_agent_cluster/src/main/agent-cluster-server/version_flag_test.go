package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// TestVersionRequestedIgnoresAnOptionValue guards the daemon's own option set.
//
// The daemon answers a version request before configuration is loaded, so the scan
// that detects the request runs on raw arguments. It must know which options consume
// the following argument, because "--tls-certificate-file -v" names a file called
// "-v". Passing no option set would answer a version request the operator never
// made, and the operator would see a version banner instead of the error their
// command should have produced.
//
// This is asserted through the daemon's own helper rather than through the shared
// scanner, because the defect is in what the daemon passes to the scanner. A test of
// the scanner alone passes with an empty set, which is exactly the state this guards
// against.
func TestVersionRequestedIgnoresAnOptionValue(t *testing.T) {
	if versionRequested([]string{"--tls-certificate-file", "-v"}) {
		t.Fatalf("a -v used as the value of --tls-certificate-file must not be read as a version request")
	}
	if versionRequested([]string{"--database-path", "-v"}) {
		t.Fatalf("a -v used as the value of --database-path must not be read as a version request")
	}
	if versionRequested([]string{"--auth-token", "-v"}) {
		t.Fatalf("a -v used as the value of --auth-token must not be read as a version request")
	}
}

// TestVersionRequestedAnswersTheFlag guards the other direction, so the test above
// cannot pass by rejecting every argument.
func TestVersionRequestedAnswersTheFlag(t *testing.T) {
	for _, args := range [][]string{
		{"-v"},
		{"--version"},
		{"--database-path", "/tmp/server.sqlite", "-v"},
		{"--tls-shared-certificate", "-v"},
	} {
		if !versionRequested(args) {
			t.Fatalf("versionRequested(%q) did not answer the version request", args)
		}
	}
}

// TestVersionRequestedStopsAtTheTerminator guards the boundary that keeps a
// command's own arguments intact. The daemons take no positional command, so this
// is a contract check rather than a live path: a "--" must end the scan so a future
// positional form cannot have its arguments reinterpreted as this flag.
func TestVersionRequestedStopsAtTheTerminator(t *testing.T) {
	if versionRequested([]string{"--", "-v"}) {
		t.Fatalf("a -v after -- is data and must not be read as a version request")
	}
}

// TestVersionJSONRequestedGuardsTheStructuredForm proves the daemon answers the
// structured request through the same option-aware scan as the human form.
//
// The two scanners must agree about which arguments are data, because a "--json"
// used as an option's value is a filename, not a request. Asserting only the human
// form would leave the structured path free to answer a request the operator never
// made, and the operator would receive a JSON document instead of the error their
// command should have produced.
func TestVersionJSONRequestedGuardsTheStructuredForm(t *testing.T) {
	for _, args := range [][]string{
		{"--version", "--json"},
		{"--json", "--version"},
		{"--database-path", "/tmp/server.sqlite", "--version", "--json"},
	} {
		if !versionJSONRequested(args) {
			t.Fatalf("versionJSONRequested(%q) did not answer the structured request", args)
		}
	}
	for _, args := range [][]string{
		{"--version"},
		{"--tls-certificate-file", "--json", "--version"},
		{"--", "--version", "--json"},
	} {
		if versionJSONRequested(args) {
			t.Fatalf("versionJSONRequested(%q) answered a structured request that was not made", args)
		}
	}
}

// TestWriteVersionEmitsOneDocumentPerForm proves the two forms are exclusive.
//
// A structured caller must not have to strip a banner before parsing, so the JSON
// form replaces the human form rather than following it. The assertion counts
// lines and checks the first byte, which is enough to distinguish one document
// from two without restating the field set the shared package already asserts.
func TestWriteVersionEmitsOneDocumentPerForm(t *testing.T) {
	human := captureVersionOutput(t, []string{"--version"})
	if !strings.HasPrefix(human, "agent-cluster-server ") {
		t.Fatalf("human form does not start with the component name: %q", human)
	}
	if strings.Count(human, "\n") != 6 {
		t.Fatalf("human form is not six lines: %q", human)
	}

	structured := captureVersionOutput(t, []string{"--version", "--json"})
	if !strings.HasPrefix(structured, "{") {
		t.Fatalf("structured form does not start with an object: %q", structured)
	}
	if strings.Count(structured, "\n") != 1 {
		t.Fatalf("structured form is not one line: %q", structured)
	}
	if strings.Contains(structured, "agent-cluster-server 0") {
		t.Fatalf("structured form also emitted the human banner: %q", structured)
	}
}

// captureVersionOutput runs writeVersion against a pipe and returns what it wrote.
func captureVersionOutput(t *testing.T, args []string) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("create pipe: %v", err)
	}
	original := os.Stdout
	os.Stdout = writer
	writeErr := writeVersion(args)
	os.Stdout = original
	if closeErr := writer.Close(); closeErr != nil {
		t.Fatalf("close writer: %v", closeErr)
	}
	if writeErr != nil {
		t.Fatalf("writeVersion(%q): %v", args, writeErr)
	}
	data, readErr := io.ReadAll(reader)
	if readErr != nil {
		t.Fatalf("read captured output: %v", readErr)
	}
	if closeErr := reader.Close(); closeErr != nil {
		t.Fatalf("close reader: %v", closeErr)
	}
	return string(data)
}
