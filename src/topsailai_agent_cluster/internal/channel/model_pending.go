package channel

import (
	"context"
	"errors"
	"strconv"
	"time"

	"topsailai_agent_cluster/internal/protocol"
	"topsailai_agent_cluster/internal/security"
)

// maxPendingModelPending bounds concurrent pending-revert reads.
const maxPendingModelPending = 64

type pendingModelPendingRequest struct {
	peer     *Peer
	response chan protocol.ModelPendingResult
}

// RequestModelPending binds one state read to the exact authenticated peer and
// connection generation that accepted the request.
func (s *Server) RequestModelPending(parent context.Context, endpointID string, query protocol.ModelPendingQuery) (protocol.ModelPendingResult, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	peer, err := s.currentPeer(endpointID)
	if err != nil {
		return protocol.ModelPendingResult{}, err
	}
	id := security.NewRequestID()
	response := make(chan protocol.ModelPendingResult, 1)
	s.Mu.Lock()
	if len(s.pendingModelPending) >= maxPendingModelPending {
		s.Mu.Unlock()
		return protocol.ModelPendingResult{}, errors.New("model pending query capacity exceeded")
	}
	if s.pendingModelPending == nil {
		s.pendingModelPending = make(map[string]pendingModelPendingRequest)
	}
	s.pendingModelPending[id] = pendingModelPendingRequest{peer: peer, response: response}
	s.Mu.Unlock()
	defer func() {
		s.Mu.Lock()
		delete(s.pendingModelPending, id)
		s.Mu.Unlock()
	}()
	frame := Frame{Type: FrameModelPendingRequest, ProtocolVersion: ProtocolVersion, RequestID: id, ConnectionGeneration: strconv.FormatInt(peer.ConnectionGeneration, 10), ModelPendingQuery: &query, EndpointCredential: security.EndpointCredentialFor(parent), EndpointRequestDigest: security.EndpointRequestDigestFrom(parent)}
	if err := s.boundedPeerWrite(ctx, peer, frame); err != nil {
		return protocol.ModelPendingResult{}, err
	}
	select {
	case result := <-response:
		if err := ctx.Err(); err != nil {
			return protocol.ModelPendingResult{}, err
		}
		if s.Fence.Check(endpointID, peer.ConnectionGeneration) != nil {
			return protocol.ModelPendingResult{}, errors.New("model pending connection changed")
		}
		return result, nil
	case <-ctx.Done():
		return protocol.ModelPendingResult{}, ctx.Err()
	}
}

// deliverModelPending accepts only the exact peer that owns the request.
func (s *Server) deliverModelPending(peer *Peer, frame Frame) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	pending, ok := s.pendingModelPending[frame.RequestID]
	if !ok || pending.peer != peer || frame.ModelPendingResult == nil {
		return
	}
	delete(s.pendingModelPending, frame.RequestID)
	pending.response <- *frame.ModelPendingResult
}

// failPendingModelPending immediately releases reads owned by a disconnected Endpoint.
func (s *Server) failPendingModelPending(endpointID string) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	for id, pending := range s.pendingModelPending {
		if pending.peer.EndpointID != endpointID {
			continue
		}
		delete(s.pendingModelPending, id)
		pending.response <- protocol.ModelPendingResult{ErrorCode: "endpoint_unavailable"}
	}
}
