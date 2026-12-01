package session

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pion/turn/v5"
)

func TestNominatedICECarriesDTLSAndReliableControl(t *testing.T) {
	host, viewer := iceEndpoints(t, ICEOptions{BindIP: "127.0.0.1", IncludeLoopback: true}, "host")
	// Run past the consent deadline to verify that ICE responses renew the
	// selected path while BUD keepalives are running independently.
	timer := time.NewTimer(5500 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-host.Done():
		t.Fatalf("host lost consent on a live ICE pair: %v", host.Err())
	case <-viewer.Done():
		t.Fatalf("viewer lost consent on a live ICE pair: %v", viewer.Err())
	}
}

func TestSTUNGathersServerReflexiveCandidate(t *testing.T) {
	address := testTURNSocket(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	path, candidates, err := GatherICE(ctx, ICEOptions{
		BindIP: "127.0.0.1", IncludeLoopback: true, Servers: []ICEServer{{URL: "stun:" + address}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer path.Close()
	for _, candidate := range candidates.Candidates {
		if strings.Contains(candidate, " typ srflx ") {
			return
		}
	}
	t.Fatalf("server-reflexive address absent from %v", candidates.Candidates)
}

func TestTURNNominatedPathCarriesFragmentedVideo(t *testing.T) {
	address := testTURNSocket(t)
	host, viewer := iceEndpoints(t, ICEOptions{
		BindIP: "127.0.0.1", IncludeLoopback: true, RelayOnly: true,
		Servers: []ICEServer{{URL: "turn:" + address, Username: "session-test", Password: "turn-test-password"}},
	}, "relay")
	if err := host.SendFormat(Format{Generation: 1, Width: 640, Height: 480, FPSNum: 60, FPSDen: 1}); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, viewer, EventFormat)
	waitEvent(t, host, EventFormatAck)
	frame := bytes.Repeat([]byte{0, 0, 1, 0x28, 0x90, 0x91}, 460)
	if err := host.SendFrame(Frame{Generation: 1, IDR: true, Parameters: true, Data: frame}); err != nil {
		t.Fatal(err)
	}
	if got := waitEvent(t, viewer, EventFrame).Frame.Data; !bytes.Equal(got, frame) {
		t.Fatalf("received %d frame bytes, want %d", len(got), len(frame))
	}
}

func testTURNSocket(t *testing.T) string {
	t.Helper()
	socket, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	const realm = "remview.test"
	const user = "session-test"
	key := turn.GenerateAuthKey(user, realm, "turn-test-password")
	server, err := turn.NewServer(turn.ServerConfig{
		Realm: realm,
		AuthHandler: func(request *turn.RequestAttributes) (string, []byte, bool) {
			return user, key, request.Username == user && request.Realm == realm
		},
		PacketConnConfigs: []turn.PacketConnConfig{{
			PacketConn: socket,
			RelayAddressGenerator: &turn.RelayAddressGeneratorStatic{
				RelayAddress: net.IPv4(127, 0, 0, 1), Address: "127.0.0.1",
			},
		}},
	})
	if err != nil {
		socket.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	return socket.LocalAddr().String()
}

func iceEndpoints(t *testing.T, options ICEOptions, selected string) (*Session, *Session) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	gather := func() (*ICEPath, ICECandidates, *Identity) {
		t.Helper()
		path, candidates, err := GatherICE(ctx, options)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { path.Close() })
		identity, err := NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		return path, candidates, identity
	}
	hostPath, hostCandidates, hostID := gather()
	viewerPath, viewerCandidates, viewerID := gather()
	hostCh := make(chan *Session, 1)
	hostErr := make(chan error, 1)
	go func() {
		host, err := hostPath.Open(ctx, viewerCandidates, hostID, viewerID.Fingerprint(), Options{Role: Host, Capabilities: CapabilityVideo | CapabilityNativeGamepad})
		hostCh <- host
		hostErr <- err
	}()
	viewer, err := viewerPath.Open(ctx, hostCandidates, viewerID, hostID.Fingerprint(), Options{Role: Viewer, Capabilities: CapabilityVideo | CapabilityNativeGamepad})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { viewer.Close() })
	if err := <-hostErr; err != nil {
		t.Fatal(err)
	}
	host := <-hostCh
	t.Cleanup(func() { host.Close() })
	if local, remote := viewerPath.SelectedPath(); local != selected || remote != selected {
		t.Fatalf("nominated candidates %q and %q", local, remote)
	}
	waitEvent(t, host, EventReady)
	waitEvent(t, viewer, EventReady)
	if err := viewer.SendNativeGamepad([]byte("ICE negotiated")); err != nil {
		t.Fatal(err)
	}
	if got := waitEvent(t, host, EventNativeGamepad).Data; string(got) != "ICE negotiated" {
		t.Fatalf("received native report %q", got)
	}
	return host, viewer
}
