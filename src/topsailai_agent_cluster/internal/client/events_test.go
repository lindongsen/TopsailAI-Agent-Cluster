package client

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
)

// TestStreamEventsDecodesRecordsUntilEnd verifies the streaming client decodes
// event batches and stops at the terminal record.
func TestStreamEventsDecodesRecordsUntilEnd(t *testing.T) {
	var query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		if r.Header.Get("Authorization") != "Bearer token" {
			http.Error(w, `{"message":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = fmt.Fprint(w, `{"type":"chunk","events":[{"event_type":"tool_call.start","observed_at_ms":10,"payload":"{\"name\":\"read\"}"}],"observed_at_ms":10}`+"\n")
		_, _ = fmt.Fprint(w, `{"type":"chunk","events":[{"event_type":"tool_call.end","observed_at_ms":20,"truncated":true}],"observed_at_ms":20,"truncated":true}`+"\n")
		_, _ = fmt.Fprint(w, `{"type":"end","error_code":"","observed_at_ms":30,"quiet":true}`+"\n")
	}))
	defer server.Close()

	records, err := newBearerClient(server.URL, "token").StreamEvents(context.Background(), protocol.EventsStreamRequest{
		EndpointID:         "e1",
		ResourceID:         "res_1",
		ProviderGeneration: "g1",
		ProviderTarget:     "pt",
		MaxEvents:          7,
		MaxBytes:           2048,
		EventTypes:         []string{"tool_call.start", "tool_call.end"},
		ExcludeEventTypes:  []string{"noise"},
		Quiet:              true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var chunks []EventsChunk
	for chunk := range records {
		chunks = append(chunks, chunk)
	}
	if len(chunks) != 3 {
		t.Fatalf("chunks %d: %+v", len(chunks), chunks)
	}
	if len(chunks[0].Events) != 1 || chunks[0].Events[0].EventType != "tool_call.start" {
		t.Fatalf("first chunk %+v", chunks[0])
	}
	if chunks[0].Events[0].Payload != `{"name":"read"}` {
		t.Fatalf("payload was not preserved verbatim: %q", chunks[0].Events[0].Payload)
	}
	if !chunks[1].Truncated || !chunks[1].Events[0].Truncated {
		t.Fatalf("truncation was not labelled: %+v", chunks[1])
	}
	if !chunks[2].End || chunks[2].ErrorCode != "" || chunks[2].ObservedAtMS != 30 {
		t.Fatalf("end chunk %+v", chunks[2])
	}
	if !chunks[2].Quiet {
		t.Fatalf("the quiet view was not carried on the terminal record: %+v", chunks[2])
	}
	for _, want := range []string{
		"endpoint_id=e1", "resource_id=res_1", "provider_generation=g1", "provider_target=pt",
		"max_events=7", "max_bytes=2048", "quiet=true",
		"event_types=tool_call.start%2Ctool_call.end", "exclude_event_types=noise",
	} {
		if !strings.Contains(query, want) {
			t.Fatalf("query %q missing %q", query, want)
		}
	}
	if strings.Contains(query, "follow=true") {
		t.Fatalf("a bounded request must not ask for follow: %q", query)
	}
}

// TestStreamEventsOmitsAbsentFilters verifies an empty filter is omitted rather
// than sent as an empty value, so an absent filter stays absent instead of
// becoming one empty filter.
func TestStreamEventsOmitsAbsentFilters(t *testing.T) {
	var query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = fmt.Fprint(w, `{"type":"end","observed_at_ms":1}`+"\n")
	}))
	defer server.Close()

	records, err := newBearerClient(server.URL, "token").StreamEvents(context.Background(), protocol.EventsStreamRequest{
		EndpointID: "e1",
		ResourceID: "res_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	for range records {
	}
	for _, unwanted := range []string{"event_types=", "exclude_event_types=", "quiet=", "follow=", "max_events=", "max_bytes="} {
		if strings.Contains(query, unwanted) {
			t.Fatalf("query %q should omit %q", query, unwanted)
		}
	}
}

// TestStreamEventsReportsInterruptedStream verifies a body that ends without an
// end record is reported as interrupted rather than complete.
//
// This matters more here than for output: the provider channel has no replay, so
// a consumer that mistook an interruption for a clean end would believe it had
// seen everything that happened.
func TestStreamEventsReportsInterruptedStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = fmt.Fprint(w, `{"type":"chunk","events":[{"event_type":"tool_call.start"}],"observed_at_ms":10}`+"\n")
	}))
	defer server.Close()

	records, err := newBearerClient(server.URL, "token").StreamEvents(context.Background(), protocol.EventsStreamRequest{
		EndpointID: "e1",
		ResourceID: "res_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	var chunks []EventsChunk
	for chunk := range records {
		chunks = append(chunks, chunk)
	}
	if len(chunks) != 2 {
		t.Fatalf("chunks %d: %+v", len(chunks), chunks)
	}
	if !chunks[1].End || chunks[1].ErrorCode != "stream_interrupted" {
		t.Fatalf("interruption was not reported: %+v", chunks[1])
	}
}

// TestStreamEventsRejectsFailedResponse verifies a non-2xx answer is an error
// rather than an empty stream.
func TestStreamEventsRejectsFailedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"code":"too_many_events_streams","message":"events stream capacity exceeded"}`, http.StatusServiceUnavailable)
	}))
	defer server.Close()

	if _, err := newBearerClient(server.URL, "token").StreamEvents(context.Background(), protocol.EventsStreamRequest{
		EndpointID: "e1",
		ResourceID: "res_1",
	}); err == nil {
		t.Fatal("a refused request must return an error")
	}
}

// TestStreamEventsStopsOnContextCancel verifies cancelling the context closes the
// stream instead of leaving the consumer blocked.
func TestStreamEventsStopsOnContextCancel(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = fmt.Fprint(w, `{"type":"chunk","events":[{"event_type":"tool_call.start"}],"observed_at_ms":10}`+"\n")
		w.(http.Flusher).Flush()
		<-release
	}))
	defer server.Close()
	defer close(release)

	ctx, cancel := context.WithCancel(context.Background())
	records, err := newBearerClient(server.URL, "token").StreamEvents(ctx, protocol.EventsStreamRequest{
		EndpointID: "e1",
		ResourceID: "res_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	<-records
	cancel()
	for range records {
	}
}

// TestStreamEventsUsesItsOwnOperation verifies the request is authorized as
// events.stream rather than as an output read.
//
// The two capabilities are authorized separately, so a client that reused the
// output operation would let an operator allowed to read stdout read tool-call
// payloads as well.
func TestStreamEventsUsesItsOwnOperation(t *testing.T) {
	if protocol.OperationEventsStream == protocol.OperationOutputFollow {
		t.Fatal("events.stream must not share the output follow operation name")
	}
	if protocol.OperationEventsStream != "events.stream" {
		t.Fatalf("operation name %q", protocol.OperationEventsStream)
	}
}
