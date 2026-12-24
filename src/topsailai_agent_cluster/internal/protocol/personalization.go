package protocol

import (
	"fmt"
	"strings"
)

// PersonalizationQuery is intentionally empty: personalization addresses one
// Endpoint, not one resource, and the frame already names that Endpoint.
//
// It is a separate read from ModelRegistryQuery rather than a field on another
// Endpoint-scoped document, because the two answer different questions about
// different subjects. A registry answers "which models does this machine offer",
// and personalization answers "what does this machine add to an agent's prompt".
// Merging them would make one read fail whenever the other was unconfigured.
type PersonalizationQuery struct{}

// PersonalizationFile is one personalization markdown file an Endpoint injects
// into the agents it starts.
//
// The path is reported because it is the only thing that makes the entry
// actionable: an operator who sees that a file is configured but unreadable has
// to know which file to open. It is descriptive evidence about the Endpoint's own
// configuration, never Cluster authority, and a caller can never use it to name a
// path: the configured list is Endpoint-local configuration read at startup.
type PersonalizationFile struct {
	// Path is the absolute path of the configured markdown file.
	Path string `json:"path"`
	// SizeBytes is the file size in bytes, so an operator can tell an empty file
	// from a substantial one without opening it. A negative value means the size
	// could not be read, which is reported rather than shown as zero, because zero
	// is a measurement nobody made.
	SizeBytes int64 `json:"size_bytes"`
	// Readable reports whether the file could be read when this document was
	// composed. A false value is a fact the operator must see: the file is
	// configured, so it is injected at launch, and an unreadable file would fail
	// the launch rather than being skipped.
	Readable bool `json:"readable"`
	// ReadError is a bounded reason when Readable is false. It is diagnostic text
	// about the Endpoint's own filesystem, never a provider document.
	ReadError string `json:"read_error,omitempty"`
	// Content is the file body when the read succeeded and the caller asked for
	// it. It is empty when the caller asked only for the inventory, and it is
	// empty for an unreadable file, because a partial body presented as the whole
	// file would be a claim nobody made.
	Content string `json:"content,omitempty"`
	// Truncated reports that Content is a capped window rather than the whole
	// file, so a bounded window is never presented as a complete document.
	Truncated bool `json:"truncated,omitempty"`
}

// Personalization is one bounded read of the personalization an Endpoint injects.
//
// An empty Files list is a real answer meaning "this Endpoint injects no
// personalization". It is deliberately not an error and not an unsupported code:
// an Endpoint with no configured list is a healthy node whose operator wrote no
// personalization, which is the normal state rather than a gap.
type Personalization struct {
	// Files is the configured list in injection order. The order is preserved
	// rather than sorted, because it is the order the files are injected in.
	Files []PersonalizationFile `json:"files"`
	// ObservedAtMS is when the Endpoint composed this document, in UTC epoch
	// milliseconds. Personalization is a live read of the Endpoint's own
	// configuration, so it is never a stored projection.
	ObservedAtMS int64 `json:"observed_at_ms"`
	// ErrorCode is a bounded standard error code when the read could not answer.
	ErrorCode string `json:"error_code,omitempty"`
}

// Standard personalization error codes. They are provider-neutral: the read is
// served by the Endpoint's own configuration, so no provider vocabulary reaches
// this document.
const (
	// PersonalizationTooLarge means the assembled document exceeded a bound.
	PersonalizationTooLarge = "personalization_too_large"
)

// Bounds for one personalization read. They are deliberately small: this is an
// operator-facing view of a configuration list, not a bulk export.
const (
	// MaxPersonalizationFiles bounds the accepted file count.
	MaxPersonalizationFiles = 64
	// MaxPersonalizationPathBytes bounds one reported path.
	MaxPersonalizationPathBytes = 4096
	// MaxPersonalizationContentBytes bounds one file body. A personalization file
	// is a prompt fragment, so a body far larger than this is a misconfigured
	// path rather than a personalization document.
	MaxPersonalizationContentBytes = 256 << 10
	// MaxPersonalizationBytes bounds the whole assembled document.
	MaxPersonalizationBytes = 1 << 20
)

// ValidatePersonalization checks one personalization document against the
// contract.
//
// It is called by the Endpoint before the document is published, so a malformed
// answer is refused at the boundary that produced it instead of reaching a
// renderer that would have to guess. The checks are the ones a renderer depends
// on: a non-empty path, a bounded path, and a bounded body.
func ValidatePersonalization(document Personalization) error {
	if len(document.Files) > MaxPersonalizationFiles {
		return fmt.Errorf("personalization exceeds %d files", MaxPersonalizationFiles)
	}
	total := 0
	for _, file := range document.Files {
		if strings.TrimSpace(file.Path) == "" {
			return fmt.Errorf("personalization file has no path")
		}
		if len(file.Path) > MaxPersonalizationPathBytes {
			return fmt.Errorf("personalization file path exceeds %d bytes", MaxPersonalizationPathBytes)
		}
		if len(file.Content) > MaxPersonalizationContentBytes {
			return fmt.Errorf("personalization file content exceeds %d bytes", MaxPersonalizationContentBytes)
		}
		total += len(file.Content)
	}
	if total > MaxPersonalizationBytes {
		return fmt.Errorf("personalization document exceeds %d bytes", MaxPersonalizationBytes)
	}
	return nil
}