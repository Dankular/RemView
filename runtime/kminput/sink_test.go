package kminput

import (
	"testing"

	"github.com/Dankular/RemView/runtime/session"
)

type mouseReport struct {
	buttons    uint8
	dx, dy     int16
	wheel, pan int8
}

type fake struct {
	mice []mouseReport
	kbd  []struct {
		mods uint8
		keys [15]byte
	}
}

func (f *fake) Mouse(b uint8, dx, dy int16, w, p int8) error {
	f.mice = append(f.mice, mouseReport{b, dx, dy, w, p})
	return nil
}

func (f *fake) Keyboard(m uint8, k [15]byte) error {
	f.kbd = append(f.kbd, struct {
		mods uint8
		keys [15]byte
	}{m, k})
	return nil
}

func (f *fake) Close() error { return nil }

func TestSinkMotionSplitAndWheelCarry(t *testing.T) {
	f := &fake{}
	s := NewSink(f)
	s.Handle(session.Event{Kind: session.EventKMState, KMDelta: session.KMDelta{X: 70000, Y: -5, Wheel: 60}})
	var x int32
	for _, m := range f.mice {
		x += int32(m.dx)
	}
	if x != 70000 || len(f.mice) != 3 {
		t.Fatalf("x total %d over %d reports", x, len(f.mice))
	}
	if f.mice[0].wheel != 0 {
		t.Fatal("half a notch must not scroll yet")
	}
	s.Handle(session.Event{Kind: session.EventKMState, KMDelta: session.KMDelta{Wheel: 60}})
	if f.mice[len(f.mice)-1].wheel != 1 {
		t.Fatal("carried wheel remainder did not complete a notch")
	}
}

func TestSinkEdgesAndRelease(t *testing.T) {
	f := &fake{}
	s := NewSink(f)
	s.Handle(session.Event{Kind: session.EventKMEdge, KMEdge: session.KMEdge{Kind: session.KMKey, Code: 0x04, Down: true}})
	s.Handle(session.Event{Kind: session.EventKMEdge, KMEdge: session.KMEdge{Kind: session.KMKey, Code: 0xE1, Down: true}})
	s.Handle(session.Event{Kind: session.EventKMEdge, KMEdge: session.KMEdge{Kind: session.KMButton, Code: 0, Down: true}})
	last := f.kbd[len(f.kbd)-1]
	if last.keys[0] != 0x10 || last.mods != 0x02 || f.mice[len(f.mice)-1].buttons != 1 {
		t.Fatalf("held state wrong: %+v %+v", last, f.mice)
	}
	s.Handle(session.Event{Kind: session.EventNeutral})
	last = f.kbd[len(f.kbd)-1]
	if last.keys != [15]byte{} || last.mods != 0 || f.mice[len(f.mice)-1].buttons != 0 {
		t.Fatal("neutral did not release everything")
	}
}

type fakeLink struct {
	edges  []session.KMEdge
	states []session.KMState
	failAt int // fail the nth edge (1-based), zero for never
}

func (l *fakeLink) SendKMEdge(e session.KMEdge) error {
	if l.failAt != 0 && len(l.edges)+1 == l.failAt {
		l.failAt = 0
		return session.ErrBackpressure
	}
	l.edges = append(l.edges, e)
	return nil
}

func (l *fakeLink) SendKMState(s session.KMState) error { l.states = append(l.states, s); return nil }

func TestSenderHealsDroppedEdge(t *testing.T) {
	l := &fakeLink{failAt: 2}
	s := NewSender(l)
	s.Key(0x04, true)  // edge 1 sent
	s.Key(0x04, true)  // auto-repeat, ignored
	s.Key(0x04, false) // edge rejected: the host still believes the key is down
	s.Move(5, -3)
	s.Flush()
	st := l.states[len(l.states)-1]
	if len(l.edges) != 1 || st.EdgeWatermark != 1 {
		t.Fatalf("edges %d watermark %d", len(l.edges), st.EdgeWatermark)
	}
	if st.Keys[0] != 0 || st.X != 5 || st.Y != -3 {
		t.Fatalf("the state must carry the real (released) key: %+v", st)
	}
}

func TestSenderReleaseAll(t *testing.T) {
	l := &fakeLink{}
	s := NewSender(l)
	s.Key(0xE1, true)
	s.Button(0, true)
	s.ReleaseAll()
	last := l.states[len(l.states)-1]
	if last.Modifiers != 0 || last.Buttons != 0 || len(l.edges) != 4 {
		t.Fatalf("not released: %+v edges %d", last, len(l.edges))
	}
}

func TestGateDropsUntilOpen(t *testing.T) {
	f := &fake{}
	open := false
	g := Gate{Injector: f, Open: func() bool { return open }}
	_ = g.Mouse(1, 5, 5, 0, 0)
	_ = g.Keyboard(0, [15]byte{1})
	if len(f.mice) != 0 || len(f.kbd) != 0 {
		t.Fatalf("gate leaked reports: %+v", f)
	}
	open = true
	_ = g.Mouse(1, 5, 5, 0, 0)
	if len(f.mice) != 1 {
		t.Fatal("gate did not pass reports once open")
	}
}
