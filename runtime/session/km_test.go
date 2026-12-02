package session

import (
	"sync/atomic"
	"testing"
	"time"
)

const (
	kmEdgeDatagram  = kmEdgeLen + 65  // payload plus packet header, record and DTLS overhead
	kmStateDatagram = kmStateLen + 65 // as above
)

func kmPair(t *testing.T, drop func(hostToViewer bool, datagram []byte) bool) (*Session, *Session) {
	t.Helper()
	host, viewer := pairedSessions(t, drop)
	waitEvent(t, viewer, EventReady)
	waitEvent(t, host, EventReady)
	waitEvent(t, host, EventKMState) // the initial neutral state
	return host, viewer
}

func TestKMTapSurvivesLoss(t *testing.T) {
	var dropped atomic.Bool
	host, viewer := kmPair(t, func(hostToViewer bool, d []byte) bool {
		return !hostToViewer && len(d) == kmEdgeDatagram && d[0] == 23 && dropped.CompareAndSwap(false, true)
	})
	if err := viewer.SendKMEdge(KMEdge{Kind: KMKey, Code: 0x04, Down: true}); err != nil {
		t.Fatal(err)
	}
	if err := viewer.SendKMEdge(KMEdge{Kind: KMKey, Code: 0x04, Down: false}); err != nil {
		t.Fatal(err)
	}
	// A state that already includes both edges, with the first edge's packet lost.
	if err := viewer.SendKMState(KMState{EdgeWatermark: 2, X: 50}); err != nil {
		t.Fatal(err)
	}
	state := waitEvent(t, host, EventKMState)
	if state.KM.Keys[0] != 0 {
		t.Fatalf("a state ahead of the edges re-applied or erased a key: %+v", state.KM)
	}
	for i, down := range []bool{true, false} {
		if e := waitEvent(t, host, EventKMEdge).KMEdge; e.Number != uint32(i+1) || e.Down != down || e.Code != 0x04 {
			t.Fatalf("edge %d wrong or out of order: %+v", i+1, e)
		}
	}
	if !dropped.Load() {
		t.Fatal("controlled loss did not take effect")
	}
}

func TestKMMotionSurvivesLostState(t *testing.T) {
	var seen atomic.Int32
	host, viewer := kmPair(t, func(hostToViewer bool, d []byte) bool {
		// Drop the first state packet after the initial neutral one.
		return !hostToViewer && len(d) == kmStateDatagram && d[0] == 23 && seen.Add(1) == 1
	})
	if err := viewer.SendKMState(KMState{X: 100, Y: -40, Wheel: 120}); err != nil { // lost
		t.Fatal(err)
	}
	waitSent := func() {
		for i := 0; i < 200 && seen.Load() < 1; i++ {
			waitTick()
		}
	}
	waitSent()
	if err := viewer.SendKMState(KMState{X: 250, Y: -90, Wheel: 120}); err != nil {
		t.Fatal(err)
	}
	var got KMDelta
	for {
		e := waitEvent(t, host, EventKMState)
		got.X += e.KMDelta.X
		got.Y += e.KMDelta.Y
		got.Wheel += e.KMDelta.Wheel
		if e.KM.X == 250 {
			break
		}
	}
	if got != (KMDelta{X: 250, Y: -90, Wheel: 120}) {
		t.Fatalf("motion lost with the dropped state packet: %+v", got)
	}
}

func TestKMNeutralOnClose(t *testing.T) {
	host, viewer := kmPair(t, nil)
	if err := viewer.SendKMEdge(KMEdge{Kind: KMKey, Code: 0xE1, Down: true}); err != nil { // left shift
		t.Fatal(err)
	}
	if e := waitEvent(t, host, EventKMEdge).KMEdge; e.Code != 0xE1 || !e.Down {
		t.Fatalf("unexpected edge %+v", e)
	}
	if err := viewer.Close(); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, host, EventNeutral)
}

func TestKMRejectsInvalid(t *testing.T) {
	_, viewer := kmPair(t, nil)
	for _, e := range []KMEdge{{Kind: KMKey, Code: 0x01}, {Kind: KMKey, Code: 0x78}, {Kind: KMButton, Code: 5}, {Kind: 2, Code: 4}} {
		if err := viewer.SendKMEdge(e); err == nil {
			t.Errorf("accepted invalid edge %+v", e)
		}
	}
	if err := viewer.SendKMState(KMState{EdgeWatermark: 9}); err == nil {
		t.Error("accepted a watermark ahead of the sent edges")
	}
	if err := viewer.SendKMState(KMState{Buttons: 0x20}); err == nil {
		t.Error("accepted reserved button bits")
	}
}

func TestKMPayloadValidation(t *testing.T) {
	good := kmStateBytes(KMState{Number: 1})
	if !validKMStatePayload(good) {
		t.Fatal("rejected a valid state")
	}
	bad := append([]byte(nil), good...)
	bad[9] = 0x0F // usages 0-3 are reserved
	if validKMStatePayload(bad) {
		t.Error("accepted reserved usages")
	}
	if validKMStatePayload(good[:kmStateLen-1]) || validKMEdgePayload([]byte{0, 0, 0, 1, 0, 4, 2}) {
		t.Error("accepted a malformed payload")
	}
}

func waitTick() { time.Sleep(5 * time.Millisecond) }
