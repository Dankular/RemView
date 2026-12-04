package signaling

import (
	"context"
	"crypto/sha256"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Dankular/RemView/runtime/session"
)

func TestSecurePairExchange(t *testing.T) {
	hostToken := strings.Repeat("H", 32)
	viewerToken := strings.Repeat("V", 32)
	handler, err := NewServer(ServerConfig{
		HostDevice: "host", ViewerDevice: "viewer",
		HostTokenHash: sha256.Sum256([]byte(hostToken)), ViewerTokenHash: sha256.Sum256([]byte(viewerToken)),
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	url := strings.Replace(server.URL, "https://", "wss://", 1)
	hostPin, viewerPin := strings.Repeat("12", 32), strings.Repeat("34", 32)
	hostICE := session.ICECandidates{Ufrag: "host", Password: strings.Repeat("h", 22), Candidates: []string{
		"1 1 udp 2122260223 192.168.10.2 17600 typ host",
	}}
	viewerICE := session.ICECandidates{Ufrag: "view", Password: strings.Repeat("v", 22), Candidates: []string{
		"1 1 udp 2122260223 192.168.10.3 17601 typ host",
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	hostOpts := ClientOptions{URL: url, Device: "host", Peer: "viewer", Token: hostToken, Role: session.Host,
		Fingerprint: hostPin, Candidates: hostICE, Capabilities: session.CapabilityVideo | session.CapabilityNativeGamepad, HTTPClient: server.Client()}
	viewerOpts := ClientOptions{URL: url, Device: "viewer", Peer: "host", Token: viewerToken, Role: session.Viewer,
		Fingerprint: viewerPin, Candidates: viewerICE, Capabilities: session.CapabilityVideo, HTTPClient: server.Client()}
	type result struct {
		remote Peer
		err    error
	}
	host := make(chan result, 1)
	go func() { p, e := Exchange(ctx, hostOpts); host <- result{p, e} }()
	gotViewer, err := Exchange(ctx, viewerOpts)
	gotHost := <-host
	if err != nil || gotHost.err != nil {
		t.Fatalf("viewer err = %v, host err = %v", err, gotHost.err)
	}
	if gotViewer.Fingerprint != hostPin || gotHost.remote.Fingerprint != viewerPin ||
		gotViewer.Candidates.Ufrag != hostICE.Ufrag || gotHost.remote.Candidates.Ufrag != viewerICE.Ufrag ||
		gotViewer.SessionID != gotHost.remote.SessionID || len(gotViewer.SessionID) != 32 ||
		gotViewer.Capabilities != session.CapabilityVideo || gotHost.remote.Capabilities != session.CapabilityVideo {
		t.Fatalf("bad exchange: viewer: %+v; host: %+v", gotViewer, gotHost.remote)
	}

	viewerOpts.Token = strings.Repeat("X", 32)
	if _, err := Exchange(ctx, viewerOpts); err == nil {
		t.Fatal("bad authentication accepted")
	}
}

func TestRejectsDuplicateKeys(t *testing.T) {
	if err := uniqueFields([]byte(`{"v":1,"candidates":{"ufrag":"a","ufrag":"b"}}`)); err == nil {
		t.Fatal("ambiguous offer was accepted")
	}
}

// A host that disappears while waiting must not stay registered: a restarted host has to be able to replace
// it, and a viewer must never be matched with the dead one.
func TestDeadHostIsReleased(t *testing.T) {
	hostToken, viewerToken := strings.Repeat("H", 32), strings.Repeat("V", 32)
	handler, err := NewServer(ServerConfig{
		HostDevice: "host", ViewerDevice: "viewer",
		HostTokenHash: sha256.Sum256([]byte(hostToken)), ViewerTokenHash: sha256.Sum256([]byte(viewerToken)),
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	url := strings.Replace(server.URL, "https://", "wss://", 1)
	ice := func(u string) session.ICECandidates {
		return session.ICECandidates{Ufrag: u, Password: strings.Repeat("p", 22), Candidates: []string{"1 1 udp 2122260223 192.168.10.2 17600 typ host"}}
	}
	hostOpts := ClientOptions{URL: url, Device: "host", Peer: "viewer", Token: hostToken, Role: session.Host,
		Fingerprint: strings.Repeat("12", 32), Candidates: ice("host"), Capabilities: session.CapabilityVideo, HTTPClient: server.Client()}
	viewerOpts := ClientOptions{URL: url, Device: "viewer", Peer: "host", Token: viewerToken, Role: session.Viewer,
		Fingerprint: strings.Repeat("34", 32), Candidates: ice("view"), Capabilities: session.CapabilityVideo, HTTPClient: server.Client()}

	first, kill := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { Exchange(first, hostOpts); close(done) }()
	time.Sleep(300 * time.Millisecond) // registered and waiting
	kill()
	<-done
	time.Sleep(200 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	host := make(chan error, 1)
	go func() { _, e := Exchange(ctx, hostOpts); host <- e }()
	time.Sleep(200 * time.Millisecond)
	if _, err := Exchange(ctx, viewerOpts); err != nil {
		t.Fatalf("viewer: %v", err)
	}
	if err := <-host; err != nil {
		t.Fatalf("replacement host: %v", err)
	}
}
