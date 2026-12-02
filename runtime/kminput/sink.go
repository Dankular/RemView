// Package kminput turns RemView keyboard and mouse session events into virtual HID reports.
package kminput

import (
	"context"

	"github.com/Dankular/RemView/runtime/session"
)

// Injector delivers HID input to the machine. The Windows implementation is the remview-hid driver.
type Injector interface {
	// Mouse sends a relative mouse report: held buttons (bit 0 left ... bit 4 forward), movement in
	// pixels, and wheel and pan in notches.
	Mouse(buttons uint8, dx, dy int16, wheel, pan int8) error
	// Keyboard sends the full keyboard state: the modifier byte and a bitmap of HID usages 0x00-0x77.
	Keyboard(modifiers uint8, keys [15]byte) error
	Close() error
}

// Sink applies session events to an Injector, tracking what is held so it can release everything.
type Sink struct {
	out        Injector
	mods       uint8
	keys       [15]byte
	buttons    uint8
	wheelCarry int32 // wheel and pan remainders below one notch (120 units)
	panCarry   int32
}

func NewSink(out Injector) *Sink { return &Sink{out: out} }

// Run applies events until ctx ends or the session closes, then releases everything.
func (s *Sink) Run(ctx context.Context, sess *session.Session) error {
	defer s.ReleaseAll()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event, ok := <-sess.Events():
			if !ok {
				return sess.Err()
			}
			if err := s.Handle(event); err != nil {
				return err
			}
		}
	}
}

// Handle applies one session event; events that are not keyboard or mouse input are ignored.
func (s *Sink) Handle(event session.Event) error {
	switch event.Kind {
	case session.EventKMEdge:
		e := event.KMEdge
		switch {
		case e.Kind == session.KMButton:
			setBit(&s.buttons, e.Code, e.Down)
			return s.out.Mouse(s.buttons, 0, 0, 0, 0)
		case e.Code >= 0xE0:
			setBit(&s.mods, e.Code-0xE0, e.Down)
		default:
			setBit(&s.keys[e.Code/8], e.Code%8, e.Down)
		}
		return s.out.Keyboard(s.mods, s.keys)
	case session.EventKMState:
		return s.applyState(event.KM, event.KMDelta)
	case session.EventNeutral, session.EventClosed:
		return s.ReleaseAll()
	}
	return nil
}

func (s *Sink) applyState(state session.KMState, delta session.KMDelta) error {
	if state.Modifiers != s.mods || state.Keys != s.keys {
		s.mods, s.keys = state.Modifiers, state.Keys
		if err := s.out.Keyboard(s.mods, s.keys); err != nil {
			return err
		}
	}
	s.buttons = state.Buttons
	wheel := s.take(&s.wheelCarry, delta.Wheel)
	pan := s.take(&s.panCarry, delta.Pan)
	dx, dy := delta.X, delta.Y
	// One report carries at most 16-bit movement; large jumps are split so none is truncated.
	for first := true; first || dx != 0 || dy != 0 || wheel != 0 || pan != 0; first = false {
		cx, cy := clamp16(dx), clamp16(dy)
		cw, cp := clamp8(wheel), clamp8(pan)
		if err := s.out.Mouse(s.buttons, cx, cy, cw, cp); err != nil {
			return err
		}
		dx, dy, wheel, pan = dx-int32(cx), dy-int32(cy), wheel-int32(cw), pan-int32(cp)
	}
	return nil
}

// ReleaseAll lifts every key and button.
func (s *Sink) ReleaseAll() error {
	s.mods, s.keys, s.buttons, s.wheelCarry, s.panCarry = 0, [15]byte{}, 0, 0, 0
	err := s.out.Keyboard(0, [15]byte{})
	if err2 := s.out.Mouse(0, 0, 0, 0, 0); err == nil {
		err = err2
	}
	return err
}

// take adds units to a carry and returns the whole notches now available.
func (s *Sink) take(carry *int32, units int32) int32 {
	*carry += units
	notches := *carry / 120
	*carry -= notches * 120
	return notches
}

func setBit(b *byte, bit uint8, on bool) {
	if on {
		*b |= 1 << bit
	} else {
		*b &^= 1 << bit
	}
}

func clamp16(v int32) int16 {
	if v > 32767 {
		return 32767
	}
	if v < -32767 {
		return -32767
	}
	return int16(v)
}

func clamp8(v int32) int8 {
	if v > 127 {
		return 127
	}
	if v < -127 {
		return -127
	}
	return int8(v)
}

// Gate wraps an Injector and discards reports while open() returns false, so the sink keeps its edge and
// state bookkeeping in step with the viewer even before the person at the host has agreed.
type Gate struct {
	Injector
	Open func() bool
}

func (g Gate) Mouse(buttons uint8, dx, dy int16, wheel, pan int8) error {
	if !g.Open() {
		return nil
	}
	return g.Injector.Mouse(buttons, dx, dy, wheel, pan)
}

func (g Gate) Keyboard(modifiers uint8, keys [15]byte) error {
	if !g.Open() {
		return nil
	}
	return g.Injector.Keyboard(modifiers, keys)
}
