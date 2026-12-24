package tui

import (
	"bytes"
	"strings"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
)

// TestNewPersonalizationViewKeepsOrderAndNumbers proves the view is a pure
// function of the document: it neither sorts nor renumbers, because the
// configured order is the injection order.
func TestNewPersonalizationViewKeepsOrderAndNumbers(t *testing.T) {
	document := protocol.Personalization{
		Files: []protocol.PersonalizationFile{
			{Path: "/p/c.md", SizeBytes: 3, Readable: true, Content: "ccc"},
			{Path: "/p/a.md", SizeBytes: -1, ReadError: "no such file"},
			{Path: "/p/b.md", SizeBytes: 3, Readable: true, Content: "bbb"},
		},
		ObservedAtMS: 1794470400000,
	}
	view := NewPersonalizationView("ac-test", document)
	if view.EndpointID != "ac-test" {
		t.Fatalf("EndpointID is %q, want the endpoint the read was for", view.EndpointID)
	}
	if len(view.Rows) != 3 {
		t.Fatalf("got %d rows, want 3", len(view.Rows))
	}
	for index, row := range view.Rows {
		if row.No != index+1 {
			t.Fatalf("row %d has No=%d, want %d", index, row.No, index+1)
		}
	}
	if view.Rows[0].Path != "/p/c.md" || view.Rows[1].Path != "/p/a.md" || view.Rows[2].Path != "/p/b.md" {
		t.Fatalf("paths are out of order: %v", view.Rows)
	}
	if view.ObservedAtMS != 1794470400000 {
		t.Fatalf("ObservedAtMS is %d, want the document value", view.ObservedAtMS)
	}
}

// TestRenderPersonalizationPrintsTableAndBodies proves the rendered bytes carry
// both halves of the answer: the configured files and the body of each readable
// one. A table alone would not answer what the machine injects.
func TestRenderPersonalizationPrintsTableAndBodies(t *testing.T) {
	view := NewPersonalizationView("ac-test", protocol.Personalization{
		Files: []protocol.PersonalizationFile{
			{Path: "/p/ac-test.md", SizeBytes: 11, Readable: true, Content: "# personalization\n"},
			{Path: "/p/absent.md", SizeBytes: -1, ReadError: "no such file"},
		},
	})
	var out bytes.Buffer
	if err := RenderPersonalization(&out, view, TableOptions{Color: ColorPolicy{Enabled: false}}); err != nil {
		t.Fatalf("RenderPersonalization: %v", err)
	}
	text := out.String()
	for _, want := range []string{"PATH", "SIZE", "READABLE", "/p/ac-test.md", "/p/absent.md", "# personalization"} {
		if !strings.Contains(text, want) {
			t.Fatalf("rendered output omits %q:\n%s", want, text)
		}
	}
	if !strings.Contains(text, "--- /p/ac-test.md ---") {
		t.Fatalf("rendered output has no body section:\n%s", text)
	}
	if strings.Contains(text, "--- /p/absent.md ---") {
		t.Fatalf("an unreadable file printed a body section:\n%s", text)
	}
}

// TestRenderPersonalizationWithoutRowsStatesTheEmptyAnswer proves an unconfigured
// endpoint renders a header with no rows rather than a body that looks like a
// rendering fault.
func TestRenderPersonalizationWithoutRowsStatesTheEmptyAnswer(t *testing.T) {
	view := NewPersonalizationView("ac-test", protocol.Personalization{Files: []protocol.PersonalizationFile{}})
	var out bytes.Buffer
	if err := RenderPersonalization(&out, view, TableOptions{Color: ColorPolicy{Enabled: false}}); err != nil {
		t.Fatalf("RenderPersonalization: %v", err)
	}
	text := out.String()
	if !strings.Contains(text, "PATH") {
		t.Fatalf("empty view rendered no header:\n%s", text)
	}
	if strings.Contains(text, "---") {
		t.Fatalf("empty view rendered a body section:\n%s", text)
	}
}

// TestPersonalizationReadableLabelDistinguishesEveryState proves the three states
// are distinguishable in the rendered cell, because an operator reads that column
// before any other.
func TestPersonalizationReadableLabelDistinguishesEveryState(t *testing.T) {
	cases := []struct {
		row  PersonalizationViewRow
		want string
	}{
		{PersonalizationViewRow{Readable: true}, "yes"},
		{PersonalizationViewRow{Readable: true, Truncated: true}, "yes"},
		{PersonalizationViewRow{Readable: false, Truncated: true}, "partial"},
		{PersonalizationViewRow{Readable: false}, "no"},
	}
	for _, testCase := range cases {
		if got := personalizationReadableLabel(testCase.row); got != testCase.want {
			t.Fatalf("label for %+v is %q, want %q", testCase.row, got, testCase.want)
		}
	}
}

// TestFormatPersonalizationSizeNeverInventsZero proves an unreadable size renders
// as unknown rather than as a measurement nobody made.
func TestFormatPersonalizationSizeNeverInventsZero(t *testing.T) {
	if got := formatPersonalizationSize(-1); got != "-" {
		t.Fatalf("unknown size renders as %q, want -", got)
	}
	if got := formatPersonalizationSize(0); got != "0" {
		t.Fatalf("empty file renders as %q, want 0", got)
	}
	if got := formatPersonalizationSize(2048); got != "2048" {
		t.Fatalf("size renders as %q, want 2048", got)
	}
}

// TestPersonalizationErrorNamesTheRealCause proves each reported code maps onto
// text that names the condition, because the operator quotes that text back.
func TestPersonalizationErrorNamesTheRealCause(t *testing.T) {
	cases := []struct {
		code string
		want string
	}{
		{protocol.PersonalizationTooLarge, "exceeded the configured bound"},
		{"endpoint_unavailable", "not connected"},
		{protocol.CredentialRejected, "rejected the caller credential"},
		{protocol.PolicyDenied, "personalization.read is not permitted"},
		{"something_else", "something_else"},
	}
	for _, testCase := range cases {
		err := PersonalizationError("ac-test", testCase.code)
		if err == nil {
			t.Fatalf("code %q produced no error", testCase.code)
		}
		if !strings.Contains(err.Error(), testCase.want) {
			t.Fatalf("code %q produced %q, want it to contain %q", testCase.code, err.Error(), testCase.want)
		}
	}
}
