package channel

import (
	"context"
	"errors"
	"strconv"
	"time"

	"topsailai_agent_cluster/internal/protocol"
	"topsailai_agent_cluster/internal/security"
)

// maxPendingPersonalization bounds concurrent personalization reads so one
// operator cannot exhaust the channel. The bound matches the model-registry
// bound, because both are bounded Endpoint-scoped reads on the same channel.
const maxPendingPersonalization = 64

type pendingPersonalizationRequest struct {
	peer     *Peer
	response chan protocol.Personalization
}

// RequestPersonalization binds a bounded personalization read to one
// authenticated connection generation.
//
// The read is served by the Endpoint's own configuration rather than by a
// provider, but it still travels the channel, because the configured list lives
// on the machine that owns the filesystem and the Server holds no copy of it.
func (s *Server) RequestPersonalization(parent context.Context, endpointID string, query protocol.PersonalizationQuery) (protocol.Personalization, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	peer, err := s.currentPeer(endpointID)
	if err != nil {
		return protocol.Personalization{}, err
	}
	id := security.NewRequestID()
	response := make(chan protocol.Personalization, 1)
	s.Mu.Lock()
	if len(s.pendingPersonalization) >= maxPendingPersonalization {
		s.Mu.Unlock()
		return protocol.Personalization{}, errors.New("personalization query capacity exceeded")
	}
	if s.pendingPersonalization == nil {
		s.pendingPersonalization = make(map[string]pendingPersonalizationRequest)
	}
	s.pendingPersonalization[id] = pendingPersonalizationRequest{peer: peer, response: response}
	s.Mu.Unlock()
	defer func() { s.Mu.Lock(); delete(s.pendingPersonalization, id); s.Mu.Unlock() }()
	frame := Frame{Type: FramePersonalizationRequest, ProtocolVersion: ProtocolVersion, RequestID: id, ConnectionGeneration: strconv.FormatInt(peer.ConnectionGeneration, 10), PersonalizationQuery: &query, EndpointCredential: security.EndpointCredentialFor(parent), EndpointRequestDigest: security.EndpointRequestDigestFrom(parent)}
	if err := s.boundedPeerWrite(ctx, peer, frame); err != nil {
		return protocol.Personalization{}, err
	}
	select {
	case result := <-response:
		if err := ctx.Err(); err != nil {
			return protocol.Personalization{}, err
		}
		if s.Fence.Check(endpointID, peer.ConnectionGeneration) != nil {
			return protocol.Personalization{}, errors.New("personalization connection changed")
		}
		return result, nil
	case <-ctx.Done():
		return protocol.Personalization{}, ctx.Err()
	}
}

// deliverPersonalization accepts only the exact pending peer, never another
// endpoint or reconnect.
func (s *Server) deliverPersonalization(peer *Peer, frame Frame) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	pending, ok := s.pendingPersonalization[frame.RequestID]
	if !ok || pending.peer != peer || frame.Personalization == nil {
		return
	}
	delete(s.pendingPersonalization, frame.RequestID)
	pending.response <- *frame.Personalization
}

// failPendingPersonalization releases every waiter for one endpoint. A
// disconnected Endpoint can never answer, so waiting for the deadline would only
// delay an error the caller must see immediately.
func (s *Server) failPendingPersonalization(endpointID string) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	for requestID, pending := range s.pendingPersonalization {
		if pending.peer.EndpointID != endpointID {
			continue
		}
		delete(s.pendingPersonalization, requestID)
		pending.response <- protocol.Personalization{ErrorCode: "endpoint_unavailable"}
	}
}
