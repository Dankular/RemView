package session

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestPacketSample(t *testing.T) {
	wire, err := hex.DecodeString("52560100010000000000000900000010000000000000000500fa0000")
	if err != nil {
		t.Fatal(err)
	}
	packet, err := parsePacket(wire, 16)
	if err != nil {
		t.Fatal(err)
	}
	if packet.number != 9 || packet.ackLargest != 16 || packet.ackMask != 5 || packet.ackDelay != 250 {
		t.Fatalf("decoded sample as %+v", packet)
	}
	if encoded := packet.marshal(); !bytes.Equal(wire, encoded) {
		t.Fatalf("encoded %x, want %x", encoded, wire)
	}
	for _, size := range []int{0, 2, 27} {
		if _, err := parsePacket(wire[:size], 16); err == nil {
			t.Errorf("accepted truncated header of %d bytes", size)
		}
	}
	if _, err := parsePacket(wire, 15); err == nil {
		t.Fatal("accepted ACK for unsent packet")
	}
	bad := bytes.Clone(wire)
	bad[18] = 1
	bad[15] = 2
	if _, err := parsePacket(bad, 16); err == nil {
		t.Fatal("accepted ACK mask with bits before packet 1")
	}
}

func TestPairedUDP(t *testing.T) {
	host, viewer := pairedSessions(t, nil)
	waitEvent(t, host, EventReady)
	waitEvent(t, viewer, EventReady)
	format := Format{Generation: 1, Width: 1280, Height: 720, FPSNum: 60, FPSDen: 1}
	if err := host.SendFormat(format); err != nil {
		t.Fatal(err)
	}
	if got := waitEvent(t, viewer, EventFormat).Format; got != format {
		t.Fatalf("format = %+v, want %+v", got, format)
	}
	if !waitEvent(t, host, EventFormatAck).Accepted {
		t.Fatal("format rejected")
	}
	accessUnit := bytes.Repeat([]byte{0, 0, 1, 0x28, 0x90, 0x91}, 3000)
	if err := host.SendFrame(Frame{Generation: 1, Number: 1, IDR: true, Parameters: true, Data: accessUnit}); err != nil {
		t.Fatal(err)
	}
	if got := waitEvent(t, viewer, EventFrame).Frame; !bytes.Equal(got.Data, accessUnit) || !got.IDR || !got.Parameters {
		t.Fatalf("received access unit with %d bytes, IDR %t, parameters %t", len(got.Data), got.IDR, got.Parameters)
	}
	if err := viewer.RequestIDR(1); err != nil {
		t.Fatal(err)
	}
	if got := waitEvent(t, host, EventRequestIDR).Generation; got != 1 {
		t.Fatalf("IDR request generation = %d, want 1", got)
	}
	record := []byte("native controller state")
	for _, endpoints := range [][2]*Session{{viewer, host}, {host, viewer}} {
		if err := endpoints[0].SendNativeGamepad(record); err != nil {
			t.Fatal(err)
		}
		if got := waitEvent(t, endpoints[1], EventNativeGamepad).Data; !bytes.Equal(got, record) {
			t.Fatalf("native gamepad event = %q, want %q", got, record)
		}
	}
}

func TestGenerationRecoveryRequiresIDR(t *testing.T) {
	host, viewer := pairedSessions(t, nil)
	waitEvent(t, host, EventReady)
	waitEvent(t, viewer, EventReady)
	format := Format{Width: 640, Height: 480, FPSNum: 60, FPSDen: 1}
	for generation := uint32(1); generation <= 2; generation++ {
		format.Generation = generation
		if err := host.SendFormat(format); err != nil {
			t.Fatal(err)
		}
		waitEvent(t, viewer, EventFormat)
		waitEvent(t, host, EventFormatAck)
		frame := Frame{Generation: generation, Data: []byte{0, 0, 1, 0x26}, IDR: false}
		if err := host.SendFrame(frame); !errors.Is(err, ErrNeedIDR) {
			t.Fatalf("generation %d accepted a dependent first frame: %v", generation, err)
		}
		frame.IDR, frame.Parameters = true, true
		if err := host.SendFrame(frame); err != nil {
			t.Fatal(err)
		}
		if got := waitEvent(t, viewer, EventFrame).Frame; got.Generation != generation || got.Number != 1 {
			t.Fatalf("generation %d presented %+v", generation, got)
		}
	}
}

func TestMutualFingerprintMismatch(t *testing.T) {
	for _, role := range []Role{Host, Viewer} {
		t.Run(role.String(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			hostSocket, viewerSocket, hostIdentity, viewerIdentity := endpoints(t)
			hostAddr, viewerAddr := hostSocket.LocalAddr().String(), viewerSocket.LocalAddr().String()
			hostPin, viewerPin := hostIdentity.Fingerprint(), viewerIdentity.Fingerprint()
			unpaired, err := NewIdentity()
			if err != nil {
				t.Fatal(err)
			}
			if role == Host {
				viewerPin = unpaired.Fingerprint()
			} else {
				hostPin = unpaired.Fingerprint()
			}
			hostErr := make(chan error, 1)
			go func() {
				_, err := Open(ctx, hostSocket, viewerAddr, hostIdentity, viewerPin, Options{Role: Host})
				hostErr <- err
			}()
			_, viewerErr := Open(ctx, viewerSocket, hostAddr, viewerIdentity, hostPin, Options{Role: Viewer})
			if err := <-hostErr; err == nil || viewerErr == nil || !(errors.Is(err, ErrPeerIdentity) || errors.Is(viewerErr, ErrPeerIdentity)) {
				t.Fatalf("mismatched certificate permitted or incorrect error: host %v viewer %v", err, viewerErr)
			}
		})
	}
}

func TestOrderlyCloseDrainsReliableNativeRecord(t *testing.T) {
	host, viewer := pairedSessions(t, nil)
	waitEvent(t, host, EventReady)
	waitEvent(t, viewer, EventReady)
	if err := host.SendNativeGamepad([]byte("final report")); err != nil {
		t.Fatal(err)
	}
	if err := host.Close(); err != nil {
		t.Fatal(err)
	}
	if got := waitEvent(t, viewer, EventNativeGamepad).Data; string(got) != "final report" {
		t.Fatalf("received final native report %q", got)
	}
	waitEvent(t, viewer, EventClosed)
	if err := viewer.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestVideoRecoversOneLostFragment(t *testing.T) {
	var dropped atomic.Bool
	host, viewer := pairedSessions(t, func(hostToViewer bool, datagram []byte) bool {
		return hostToViewer && len(datagram) == 1189 && datagram[0] == 23 && dropped.CompareAndSwap(false, true)
	})
	waitEvent(t, host, EventReady)
	waitEvent(t, viewer, EventReady)
	if err := host.SendFormat(Format{Generation: 1, Width: 640, Height: 480, FPSNum: 60, FPSDen: 1}); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, viewer, EventFormat)
	waitEvent(t, host, EventFormatAck)
	frame := bytes.Repeat([]byte{0, 0, 1, 0x28, 0x90, 0x91}, 460)
	if err := host.SendFrame(Frame{Generation: 1, Number: 1, IDR: true, Parameters: true, Data: frame}); err != nil {
		t.Fatal(err)
	}
	if got := waitEvent(t, viewer, EventFrame).Frame.Data; !bytes.Equal(frame, got) || !dropped.Load() {
		t.Fatalf("recovered %d bytes, controlled loss %t", len(got), dropped.Load())
	}
}

func TestButtonTapSurvivesLoss(t *testing.T) {
	var dropped atomic.Bool
	host, viewer := pairedSessions(t, func(hostToViewer bool, datagram []byte) bool {
		return !hostToViewer && len(datagram) == 71 && datagram[0] == 23 && dropped.CompareAndSwap(false, true)
	})
	waitEvent(t, viewer, EventReady)
	waitEvent(t, host, EventReady)
	waitEvent(t, host, EventSnapshot)
	if err := viewer.SendEdge(Edge{Button: 0, Down: true}); err != nil {
		t.Fatal(err)
	}
	if err := viewer.SendEdge(Edge{Button: 0, Down: false}); err != nil {
		t.Fatal(err)
	}
	if err := viewer.SendSnapshot(Snapshot{EdgeWatermark: 2, LeftY: 120}); err != nil {
		t.Fatal(err)
	}
	snapshot := waitEvent(t, host, EventSnapshot).Snapshot
	if snapshot.Buttons != 0 || snapshot.LeftY != 120 {
		t.Fatalf("ahead-of-edge analog and button values changed: %+v", snapshot)
	}
	for i, down := range []bool{true, false} {
		if edge := waitEvent(t, host, EventEdge).Edge; edge.Number != uint32(i+1) || edge.Down != down {
			t.Fatalf("incorrect button edge %d: %+v", i+1, edge)
		}
	}
	if !dropped.Load() {
		t.Fatal("controlled loss did not take effect")
	}
	if err := viewer.Close(); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, host, EventNeutral)
}

func relayPath(t *testing.T, host, viewer *net.UDPAddr, drop func(bool, []byte) bool) (string, string) {
	t.Helper()
	relaySocket := func() *net.UDPConn {
		socket, err := Listen("127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { socket.Close() })
		return socket
	}
	hostSide, viewerSide := relaySocket(), relaySocket()
	pump := func(from, to *net.UDPConn, peer *net.UDPAddr, hostToViewer bool) {
		var datagram [1500]byte
		for {
			n, _, err := from.ReadFromUDP(datagram[:])
			if err != nil {
				return
			}
			if !drop(hostToViewer, datagram[:n]) {
				if _, err := to.WriteToUDP(datagram[:n], peer); err != nil {
					return
				}
			}
		}
	}
	go pump(hostSide, viewerSide, viewer, true)
	go pump(viewerSide, hostSide, host, false)
	return viewerSide.LocalAddr().String(), hostSide.LocalAddr().String()
}

func pairedSessions(t *testing.T, drop func(bool, []byte) bool) (*Session, *Session) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	hostSocket, viewerSocket, hostIdentity, viewerIdentity := endpoints(t)
	hostAddr, viewerAddr := hostSocket.LocalAddr().String(), viewerSocket.LocalAddr().String()
	if drop != nil {
		hostAddr, viewerAddr = relayPath(t, hostSocket.LocalAddr().(*net.UDPAddr), viewerSocket.LocalAddr().(*net.UDPAddr), drop)
	}
	hostCh := make(chan *Session, 1)
	hostErr := make(chan error, 1)
	options := Options{Role: Host, Capabilities: CapabilityVideo | CapabilityGamepad | CapabilityNativeGamepad | CapabilityKeyboardMouse}
	go func() {
		host, err := Open(ctx, hostSocket, viewerAddr, hostIdentity, viewerIdentity.Fingerprint(), options)
		hostErr <- err
		hostCh <- host
	}()
	viewerOptions := options
	viewerOptions.Role = Viewer
	viewer, err := Open(ctx, viewerSocket, hostAddr, viewerIdentity, hostIdentity.Fingerprint(), viewerOptions)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { viewer.Close() })
	if err := <-hostErr; err != nil {
		t.Fatal(err)
	}
	host := <-hostCh
	t.Cleanup(func() { host.Close() })
	return host, viewer
}

func endpoints(t *testing.T) (*net.UDPConn, *net.UDPConn, *Identity, *Identity) {
	t.Helper()
	udp := func() *net.UDPConn {
		bind := os.Getenv("REMVIEW_TEST_BIND")
		if bind == "" {
			bind = "127.0.0.1"
		}
		socket, err := Listen(net.JoinHostPort(bind, "0"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { socket.Close() })
		return socket
	}
	identity := func() *Identity {
		id, err := NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		pemData, err := id.MarshalPEM()
		if err != nil {
			t.Fatal(err)
		}
		restored, err := ParseIdentityPEM(pemData)
		if err != nil {
			t.Fatal(err)
		}
		if restored.Fingerprint() != id.Fingerprint() {
			t.Fatal("restored identity fingerprint changed")
		}
		return restored
	}
	return udp(), udp(), identity(), identity()
}

func waitEvent(t *testing.T, endpoint *Session, kind EventKind) Event {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case event, ok := <-endpoint.Events():
			if !ok {
				t.Fatalf("session closed waiting for event %d: %v", kind, endpoint.Err())
			}
			if event.Kind == kind {
				return event
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for event %d, stats %+v", kind, endpoint.Stats())
		}
	}
}

func TestCongestionUsesEnoughPacketObservations(t *testing.T) {
	start := time.Now()
	tr := newTransport(nil, Options{MaxBitrate: 12_000_000}, start)
	tr.intervalSent, tr.intervalLost = 5, 1
	tr.adjustRate(start.Add(100 * time.Millisecond))
	if tr.stats.BitrateTarget != 12_000_000 {
		t.Fatal("one sparse loss immediately reduced the rate")
	}
	tr.intervalSent = 45
	tr.adjustRate(start.Add(200 * time.Millisecond))
	if tr.stats.BitrateTarget != 9_600_000 {
		t.Fatal("loss across the combined sample did not reduce the rate")
	}
}

func TestVideoReassemblyOverlappingFragments(t *testing.T) {
	data := make([]byte, 192)
	for i := range data {
		data[i] = byte(i)
	}
	f := inFrame{frame: Frame{Data: make([]byte, len(data))}, received: make([]uint64, 3), left: len(data)}
	for _, bounds := range [][2]int{{63, 131}, {5, 77}, {0, 192}, {63, 131}} {
		if !f.insert(bounds[0], data[bounds[0]:bounds[1]]) {
			t.Fatal("rejected matching overlap")
		}
	}
	if f.left != 0 || !bytes.Equal(data, f.frame.Data) || f.insert(64, []byte{0xff}) {
		t.Fatal("invalid bytes, coverage, or overlap detection")
	}
}

func BenchmarkVideoFragmentInsert(b *testing.B) {
	data := make([]byte, 1120)
	f := inFrame{frame: Frame{Data: make([]byte, len(data)+1)}, received: make([]uint64, 18)}
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		clear(f.received)
		f.left = len(data) + 1
		f.insert(1, data)
	}
}

func TestVideoAckAfterSendDeadline(t *testing.T) {
	now := time.Now()
	tr := newTransport(&Session{events: make(chan Event, 16)}, Options{Role: Host, MaxBitrate: 12_000_000}, now)
	tr.formatAccepted, tr.format.Generation = true, 1
	frame := Frame{Generation: 1, Data: []byte{1}, IDR: true, Parameters: true}
	if err := tr.sendFrame(frame, now); err != nil {
		t.Fatal(err)
	}
	item := tr.nextVideo(now.Add(49 * time.Millisecond))
	if item == nil {
		t.Fatal("missing final fragment")
	}
	tr.expireVideo(now.Add(51 * time.Millisecond))
	if tr.stats.FrameExpirations != 0 || tr.txIDR {
		t.Fatal("expired fully submitted picture before its final ACK")
	}
	tr.finish(item)
	if tr.stats.FramesSent != 1 || tr.videoFrames != 0 {
		t.Fatal("late ACK did not drain the picture")
	}
}

func TestPacingLimitedVideoRecoversAfterCongestion(t *testing.T) {
	start := time.Now()
	tr := newTransport(nil, Options{MaxBitrate: 12_000_000}, start)
	tr.stats.BitrateTarget = 307_200
	tr.stats.SmoothedRTT = time.Millisecond
	tr.credit = 0
	tr.video = []*outFrame{{frame: Frame{Data: make([]byte, videoChunk)}, deadline: start.Add(frameLifetime)}}
	if tr.nextVideo(start) != nil {
		t.Fatal("pacer sent a fragment without credit")
	}
	tr.intervalSent = 3
	tr.lastAck = start.Add(90 * time.Millisecond)
	tr.adjustRate(start.Add(100 * time.Millisecond))
	if tr.stats.BitrateTarget != 557_200 {
		t.Fatalf("clean, pacing-limited interval ended at %d bps", tr.stats.BitrateTarget)
	}
	// Idle or stale feedback must never drive another increase.
	for i := 2; i <= 3; i++ {
		tr.intervalSent = 3
		if i == 2 {
			tr.lastAck = start.Add(190 * time.Millisecond)
		} else {
			tr.nextVideo(start.Add(210 * time.Millisecond))
		}
		tr.adjustRate(start.Add(time.Duration(i) * 100 * time.Millisecond))
		if tr.stats.BitrateTarget != 557_200 {
			t.Fatal("increased without current demand and feedback")
		}
	}
}
