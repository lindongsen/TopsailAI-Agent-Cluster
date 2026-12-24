package endpoint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"topsailai_agent_cluster/internal/channel"
	"topsailai_agent_cluster/internal/protocol"
)

// personalizationFrame answers one bounded Endpoint-scoped personalization read.
//
// The read is served by this Endpoint's own configuration rather than by a
// provider, so no adapter is consulted and no provider process is started. That
// is why the handler reads the filesystem directly: the configured list lives on
// the machine that owns it, and the Server holds no copy of it.
//
// The policy check runs before the filesystem is read, so a refused caller cannot
// infer whether this Endpoint has personalization configured at all.
func (s *Service) personalizationFrame(ctx context.Context, frame channel.Frame) {
	if err := s.permitOperation(frame, protocol.OperationPersonalizationRead); err != nil {
		result := protocol.Personalization{Files: []protocol.PersonalizationFile{}, ErrorCode: s.refuseFrame(ctx, frame, protocol.OperationPersonalizationRead, err)}
		if sendErr := s.channel.SendFrame(ctx, channel.Frame{Type: channel.FramePersonalizationResponse, ProtocolVersion: channel.ProtocolVersion, RequestID: frame.RequestID, Personalization: &result}); sendErr != nil {
			s.logError("publish personalization refusal", sendErr)
		}
		return
	}
	result, err := s.readPersonalization()
	if err != nil {
		s.logError("compose personalization document", err)
		result = protocol.Personalization{Files: []protocol.PersonalizationFile{}, ErrorCode: protocol.PersonalizationTooLarge}
	}
	if err := protocol.ValidatePersonalization(result); err != nil {
		s.logError("compose personalization document", err)
		result = protocol.Personalization{Files: []protocol.PersonalizationFile{}, ErrorCode: protocol.PersonalizationTooLarge}
	}
	if sendErr := s.channel.SendFrame(ctx, channel.Frame{Type: channel.FramePersonalizationResponse, ProtocolVersion: channel.ProtocolVersion, RequestID: frame.RequestID, Personalization: &result}); sendErr != nil {
		s.logError("publish personalization result", sendErr)
	}
}

// readPersonalization composes one bounded document from the configured files.
//
// An empty configured list is a real answer, not an error: it means this Endpoint
// injects no personalization, which is the normal state of a deployment that
// wrote none. A file that cannot be read is reported per entry rather than
// failing the whole document, because one unreadable file must not hide the rest
// of the configuration the operator is trying to inspect.
func (s *Service) readPersonalization() (protocol.Personalization, error) {
	document := protocol.Personalization{Files: []protocol.PersonalizationFile{}, ObservedAtMS: time.Now().UnixMilli()}
	for _, path := range s.personalizationFiles {
		entry := protocol.PersonalizationFile{Path: path, SizeBytes: -1}
		info, statErr := os.Stat(path)
		if statErr != nil {
			entry.ReadError = statErr.Error()
			document.Files = append(document.Files, entry)
			continue
		}
		entry.SizeBytes = info.Size()
		if !info.Mode().IsRegular() {
			entry.ReadError = "personalization file is not a regular file"
			document.Files = append(document.Files, entry)
			continue
		}
		body, readErr := os.ReadFile(path)
		if readErr != nil {
			entry.ReadError = readErr.Error()
			document.Files = append(document.Files, entry)
			continue
		}
		entry.Readable = true
		if len(body) > protocol.MaxPersonalizationContentBytes {
			body = body[:protocol.MaxPersonalizationContentBytes]
			entry.Truncated = true
		}
		entry.Content = string(body)
		document.Files = append(document.Files, entry)
	}
	if len(document.Files) > protocol.MaxPersonalizationFiles {
		return document, fmt.Errorf("personalization exceeds %d files", protocol.MaxPersonalizationFiles)
	}
	total := 0
	for _, file := range document.Files {
		total += len(file.Content)
	}
	if total > protocol.MaxPersonalizationBytes {
		return document, errors.New("personalization document exceeds the byte bound")
	}
	return document, nil
}
