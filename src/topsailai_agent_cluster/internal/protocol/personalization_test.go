package protocol

import (
	"strings"
	"testing"
)

// TestValidatePersonalizationAcceptsRealShapes proves the validator accepts the
// two shapes the Endpoint actually produces: an empty configured list and a
// normal document. A validator that rejected either would refuse a healthy read.
func TestValidatePersonalizationAcceptsRealShapes(t *testing.T) {
	empty := Personalization{Files: []PersonalizationFile{}, ObservedAtMS: 1794470400000}
	if err := ValidatePersonalization(empty); err != nil {
		t.Fatalf("empty document rejected: %v", err)
	}
	normal := Personalization{Files: []PersonalizationFile{
		{Path: "/etc/personalization/ac-test.md", SizeBytes: 128, Readable: true, Content: "# personalization"},
	}, ObservedAtMS: 1794470400000}
	if err := ValidatePersonalization(normal); err != nil {
		t.Fatalf("normal document rejected: %v", err)
	}
}

// TestValidatePersonalizationRejectsEachBound gives every bound its own fixture,
// so one bound cannot silently satisfy another and hide the rest.
func TestValidatePersonalizationRejectsEachBound(t *testing.T) {
	many := make([]PersonalizationFile, 0, MaxPersonalizationFiles+1)
	for index := 0; index <= MaxPersonalizationFiles; index++ {
		many = append(many, PersonalizationFile{Path: "/etc/personalization/a.md", Readable: true})
	}
	longPath := Personalization{Files: []PersonalizationFile{
		{Path: "/" + strings.Repeat("a", MaxPersonalizationPathBytes), Readable: true},
	}}
	longContent := Personalization{Files: []PersonalizationFile{
		{Path: "/etc/personalization/a.md", Readable: true, Content: strings.Repeat("a", MaxPersonalizationContentBytes+1)},
	}}
	longTotal := Personalization{Files: []PersonalizationFile{
		{Path: "/etc/personalization/a.md", Readable: true, Content: strings.Repeat("a", MaxPersonalizationContentBytes)},
		{Path: "/etc/personalization/b.md", Readable: true, Content: strings.Repeat("a", MaxPersonalizationContentBytes)},
		{Path: "/etc/personalization/c.md", Readable: true, Content: strings.Repeat("a", MaxPersonalizationContentBytes)},
		{Path: "/etc/personalization/d.md", Readable: true, Content: strings.Repeat("a", MaxPersonalizationContentBytes)},
		{Path: "/etc/personalization/e.md", Readable: true, Content: strings.Repeat("a", MaxPersonalizationContentBytes)},
	}}

	cases := []struct {
		name     string
		document Personalization
		want     string
	}{
		{"too many files", Personalization{Files: many}, "files"},
		{"blank path", Personalization{Files: []PersonalizationFile{{Path: "   "}}}, "no path"},
		{"path too long", longPath, "path exceeds"},
		{"content too long", longContent, "content exceeds"},
		{"document too long", longTotal, "document exceeds"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := ValidatePersonalization(testCase.document)
			if err == nil {
				t.Fatalf("accepted a document the contract bounds")
			}
			if !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("error %q does not name %q", err.Error(), testCase.want)
			}
		})
	}
}

// TestPersonalizationBoundsAreOrdered proves the per-file body bound is smaller
// than the document bound. If it were larger, the document bound could never be
// reached through ordinary files and the per-file bound would be the only real
// limit, which would make the document bound decorative.
func TestPersonalizationBoundsAreOrdered(t *testing.T) {
	if MaxPersonalizationContentBytes >= MaxPersonalizationBytes {
		t.Fatalf("content bound %d is not below the document bound %d",
			MaxPersonalizationContentBytes, MaxPersonalizationBytes)
	}
	if MaxPersonalizationFiles < 1 {
		t.Fatalf("file bound %d admits nothing", MaxPersonalizationFiles)
	}
}
