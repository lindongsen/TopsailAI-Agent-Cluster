package channel

import (
	"context"
	"crypto/tls"
	"net/http"
	"testing"
	"time"

	"topsailai_agent_cluster/internal/security"
)

// loadServerTLS builds the channel listener's mTLS configuration from the test
// material, the same way dialableServer does.
func loadServerTLS(material channelTLSMaterial) (*tls.Config, error) {
	return security.LoadMTLSConfig(security.MTLSConfig{CAFile: material.ca, CertificateFile: material.serverCert, KeyFile: material.serverKey}, true)
}

// failbackClient builds a client attached to the second of two addresses, with
// the first address answering health probes.
//
// The client is dialed to the second Server on purpose: failback is the
// behaviour that returns it to the first, so a client already on the first
// would prove nothing.
func failbackClient(t *testing.T, material channelTLSMaterial, first, second string) (*EndpointClient, func()) {
	t.Helper()
	client := dialClient(t, material)
	client.Addresses = []string{first, second}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := client.DialAll(ctx, []string{second}); err != nil {
		t.Fatalf("dial second server: %v", err)
	}
	return client, func() { _ = client.Close() }
}

// TestFailbackReturnsToThePreferredServer is the control test for the failback
// behaviour: it fails when the failback logic is removed.
//
// It asserts the observable effect rather than the call: the active link is
// closed and the callback names the preferred address. A failbackOnce that
// returns early, or a probe that never runs, leaves the link open and the test
// fails. The link being closed is what makes the existing reconnect walk the
// address list from the first entry, so this is the whole mechanism.
func TestFailbackReturnsToThePreferredServer(t *testing.T) {
	material := newChannelTLSMaterial(t)
	first, stopFirst := dialableServer(t, material, "server-first")
	defer stopFirst()
	second, stopSecond := dialableServer(t, material, "server-second")
	defer stopSecond()

	client, stopClient := failbackClient(t, material, first, second)
	defer stopClient()

	var returned string
	client.OnFailback = func(address string) { returned = address }

	client.failbackOnce(context.Background())

	if returned != first {
		t.Fatalf("failback callback address = %q, want the preferred address %q", returned, first)
	}
	// The link is closed, so the channel read fails and the reconnect walks the
	// ordered list from the first entry. A link left open here is the defect the
	// feature exists to remove, so the read is the assertion: it must fail
	// promptly instead of waiting for a frame that never arrives.
	readCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.Read(readCtx); err == nil {
		t.Fatal("the active link was not closed, so the Endpoint never returns to the preferred Server")
	}
	if client.Ready() {
		t.Fatal("the closed link is still reported ready, so the reconnect path never runs")
	}
}

// TestFailbackStaysWhenThePreferredServerDoesNotAnswer proves a probe that fails
// is not a reason to drop a working link: the Endpoint stays on the Server it is
// attached to.
func TestFailbackStaysWhenThePreferredServerDoesNotAnswer(t *testing.T) {
	material := newChannelTLSMaterial(t)
	second, stopSecond := dialableServer(t, material, "server-second")
	defer stopSecond()

	// The first address is a closed port, so the probe cannot succeed.
	client, stopClient := failbackClient(t, material, "wss://127.0.0.1:1/channel", second)
	defer stopClient()

	called := false
	client.OnFailback = func(string) { called = true }

	client.failbackOnce(context.Background())

	if called {
		t.Fatal("failback ran although the preferred Server did not answer")
	}
	if !client.Ready() {
		t.Fatal("the working link was closed although the preferred Server did not answer")
	}
}

// TestFailbackDoesNothingOnThePreferredServer proves the loop is inert when the
// Endpoint is already where it wants to be, so a healthy deployment pays no
// probe load.
func TestFailbackDoesNothingOnThePreferredServer(t *testing.T) {
	material := newChannelTLSMaterial(t)
	first, stopFirst := dialableServer(t, material, "server-first")
	defer stopFirst()
	second, stopSecond := dialableServer(t, material, "server-second")
	defer stopSecond()

	client := dialClient(t, material)
	client.Addresses = []string{first, second}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := client.DialAll(ctx, []string{first}); err != nil {
		t.Fatalf("dial first server: %v", err)
	}
	defer func() { _ = client.Close() }()

	called := false
	client.OnFailback = func(string) { called = true }

	client.failbackOnce(context.Background())

	if called {
		t.Fatal("failback ran although the Endpoint was already on the preferred Server")
	}
	if !client.Ready() {
		t.Fatal("the link was closed although the Endpoint was already on the preferred Server")
	}
}

// TestFailbackDoesNothingWithOneAddress proves a single-address deployment starts
// no failback: there is no other Server to return to.
func TestFailbackDoesNothingWithOneAddress(t *testing.T) {
	material := newChannelTLSMaterial(t)
	only, stopOnly := dialableServer(t, material, "server-only")
	defer stopOnly()

	client := dialClient(t, material)
	client.Addresses = []string{only}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := client.DialAll(ctx, []string{only}); err != nil {
		t.Fatalf("dial server: %v", err)
	}
	defer func() { _ = client.Close() }()

	called := false
	client.OnFailback = func(string) { called = true }

	client.failbackOnce(context.Background())

	if called {
		t.Fatal("failback ran with a single configured address")
	}
	if !client.Ready() {
		t.Fatal("the link was closed with a single configured address")
	}
}

// TestFailbackProbeCarriesTheClientCertificate proves the probe presents the
// same certificate the dial does. The channel listener requires mTLS, so a probe
// without it would be refused by a healthy Server and the Endpoint would never
// return to a Server that was in fact ready.
func TestFailbackProbeCarriesTheClientCertificate(t *testing.T) {
	material := newChannelTLSMaterial(t)
	first, stopFirst := dialableServer(t, material, "server-first")
	defer stopFirst()
	second, stopSecond := dialableServer(t, material, "server-second")
	defer stopSecond()

	client, stopClient := failbackClient(t, material, first, second)
	defer stopClient()

	if !client.probeHealth(context.Background(), first) {
		t.Fatal("the probe was refused by a healthy Server, so the client certificate was not presented")
	}
}

// TestRunFailbackRejectsANonPositiveInterval proves a zero or negative interval
// is refused instead of spinning a probe loop.
func TestRunFailbackRejectsANonPositiveInterval(t *testing.T) {
	material := newChannelTLSMaterial(t)
	client := dialClient(t, material)
	for _, interval := range []time.Duration{0, -time.Second} {
		if err := client.RunFailback(context.Background(), interval); err == nil {
			t.Fatalf("RunFailback accepted interval %s", interval)
		}
	}
}

// TestChannelListenerAnswersHealthzWithoutAnUpgrade proves the channel listener
// answers a plain GET on the health route. Without this route the only way to
// ask whether a preferred Server is back is to open a channel, which would
// install a link the Endpoint does not want yet.
func TestChannelListenerAnswersHealthzWithoutAnUpgrade(t *testing.T) {
	material := newChannelTLSMaterial(t)
	serverTLS, err := loadServerTLS(material)
	if err != nil {
		t.Fatalf("load server TLS: %v", err)
	}
	server := NewServer(serverTLS)
	httpServer := httpServerForChannel(t, server, serverTLS)
	defer httpServer.Close()

	client := dialClient(t, material)
	request, err := http.NewRequest(http.MethodGet, httpServer.URL+HealthPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := (&http.Client{Transport: &http.Transport{TLSClientConfig: client.TLSConfig}}).Do(request)
	if err != nil {
		t.Fatalf("health request: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d, want 200", response.StatusCode)
	}
}
