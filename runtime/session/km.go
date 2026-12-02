package session

import (
	"errors"
	"time"
)

// Keyboard and mouse input.
//
// Two packet kinds carry it. A KMEdge is one reliable, ordered key or button transition. A KMState is the
// latest-wins picture of the keyboard and mouse: held keys, held buttons, and cumulative pointer totals.
// Pointer motion travels as running totals, so a lost or reordered state packet never loses movement; the
// host applies the difference from the previous total it saw. The host reconciles held keys from a state
// only when the state's edge watermark equals the last edge it applied, so a state in flight cannot undo a
// short tap whose edge it has not yet seen.

const (
	KMKey    uint8 = 0 // Code is a HID keyboard usage (0x04-0x77, or 0xE0-0xE7 for modifiers)
	KMButton uint8 = 1 // Code is a mouse button index 0-4: left, right, middle, back, forward

	kmEdgeLen  = 7
	kmStateLen = 41
	kmKeyBytes = 15 // usages 0x00-0x77 as a bitmap
)

// KMState is the keyboard and mouse state. X, Y, Wheel and Pan are running totals since session start;
// wheel and pan use 120 units per notch.
type KMState struct {
	Number, EdgeWatermark uint32
	Modifiers             uint8 // bit n = usage 0xE0+n
	Keys                  [kmKeyBytes]byte
	Buttons               uint8
	X, Y, Wheel, Pan      int32
}

// KMDelta is the pointer movement since the previous state the host applied.
type KMDelta struct{ X, Y, Wheel, Pan int32 }

type KMEdge struct {
	Number     uint32
	Kind, Code uint8
	Down       bool
}

func validKMCode(kind, code uint8) bool {
	switch kind {
	case KMKey:
		return (code >= 0x04 && code <= 0x77) || (code >= 0xE0 && code <= 0xE7)
	case KMButton:
		return code < 5
	}
	return false
}

func (t *transport) hasInput() bool {
	return t.has(CapabilityGamepad) || t.has(CapabilityKeyboardMouse)
}

func (t *transport) sendKMState(state KMState) error {
	if t.options.Role != Viewer || !t.has(CapabilityKeyboardMouse) || t.inputSuspended {
		return ErrNotReady
	}
	if t.lastKM.Number == 0 {
		return ErrBackpressure // the initial neutral state must precede application state
	}
	if state.Number == 0 {
		state.Number = t.lastKM.Number + 1
	}
	if state.Number <= t.lastKM.Number || state.Number > counterLimit || state.EdgeWatermark > t.kmEdgeNo ||
		state.Buttons&^0x1F != 0 || state.Keys[0]&0x0F != 0 {
		return errors.New("invalid keyboard and mouse state")
	}
	if t.nextKM == nil || state.Number >= t.nextKM.Number {
		t.nextKM = &state
	}
	return nil
}

func (t *transport) sendKMEdge(edge KMEdge, now time.Time) error {
	if t.options.Role != Viewer || !t.has(CapabilityKeyboardMouse) || t.inputSuspended {
		return ErrNotReady
	}
	if t.lastKM.Number == 0 {
		return ErrBackpressure
	}
	if edge.Number == 0 {
		edge.Number = t.kmEdgeNo + 1
	}
	if edge.Number != t.kmEdgeNo+1 || edge.Number > counterLimit || !validKMCode(edge.Kind, edge.Code) {
		return errors.New("invalid keyboard and mouse edge")
	}
	for n := range t.kmEdgeSent {
		if edge.Number-n >= reliableWindow {
			return ErrBackpressure
		}
	}
	data := make([]byte, kmEdgeLen)
	wireOrder.PutUint32(data, edge.Number)
	data[4], data[5] = edge.Kind, edge.Code
	if edge.Down {
		data[6] = 1
	}
	t.kmEdgeNo = edge.Number
	item := &outbound{kind: packetKMEdge, payload: data, deadline: now.Add(inputLifetime), number: edge.Number}
	t.kmEdgeSent[edge.Number] = item
	t.priority = append(t.priority, item)
	return nil
}

func kmStateBytes(s KMState) []byte {
	data := make([]byte, kmStateLen)
	wireOrder.PutUint32(data, s.Number)
	wireOrder.PutUint32(data[4:], s.EdgeWatermark)
	data[8] = s.Modifiers
	copy(data[9:], s.Keys[:])
	data[24] = s.Buttons
	wireOrder.PutUint32(data[25:], uint32(s.X))
	wireOrder.PutUint32(data[29:], uint32(s.Y))
	wireOrder.PutUint32(data[33:], uint32(s.Wheel))
	wireOrder.PutUint32(data[37:], uint32(s.Pan))
	return data
}

func (t *transport) receiveKMState(data []byte, now time.Time) error {
	number := wireOrder.Uint32(data)
	if t.inputSuspended || number <= t.appliedKM {
		return nil
	}
	s := KMState{
		Number: number, EdgeWatermark: wireOrder.Uint32(data[4:]), Modifiers: data[8], Buttons: data[24],
		X: int32(wireOrder.Uint32(data[25:])), Y: int32(wireOrder.Uint32(data[29:])),
		Wheel: int32(wireOrder.Uint32(data[33:])), Pan: int32(wireOrder.Uint32(data[37:])),
	}
	copy(s.Keys[:], data[9:24])
	delta := KMDelta{X: s.X - t.kmTotals.X, Y: s.Y - t.kmTotals.Y, Wheel: s.Wheel - t.kmTotals.Wheel, Pan: s.Pan - t.kmTotals.Pan}
	t.kmTotals = s
	if s.EdgeWatermark == t.appliedKMEdge {
		t.kmHeld = s
	} else {
		s.Modifiers, s.Keys, s.Buttons = t.kmHeld.Modifiers, t.kmHeld.Keys, t.kmHeld.Buttons
	}
	t.appliedKM, t.lastInput = number, now
	t.stats.InputEvents++
	if !t.session.emit(Event{Kind: EventKMState, KM: s, KMDelta: delta}) {
		return ErrBackpressure
	}
	return nil
}

func (t *transport) receiveKMEdge(data []byte, now time.Time) error {
	if t.inputSuspended {
		return nil
	}
	e := KMEdge{Number: wireOrder.Uint32(data), Kind: data[4], Code: data[5], Down: data[6] == 1}
	switch {
	case e.Kind == KMButton:
		setBit(&t.kmHeld.Buttons, e.Code, e.Down)
	case e.Code >= 0xE0:
		setBit(&t.kmHeld.Modifiers, e.Code-0xE0, e.Down)
	default:
		setBit(&t.kmHeld.Keys[e.Code/8], e.Code%8, e.Down)
	}
	t.appliedKMEdge, t.lastInput = e.Number, now
	t.stats.InputEvents++
	if !t.session.emit(Event{Kind: EventKMEdge, KMEdge: e}) {
		return ErrBackpressure
	}
	return nil
}

func setBit(b *byte, bit uint8, on bool) {
	if on {
		*b |= 1 << bit
	} else {
		*b &^= 1 << bit
	}
}

func validKMStatePayload(data []byte) bool {
	if len(data) != kmStateLen {
		return false
	}
	number, watermark := wireOrder.Uint32(data), wireOrder.Uint32(data[4:])
	return number > 0 && number <= counterLimit && watermark <= counterLimit && data[24]&^0x1F == 0 && data[9]&0x0F == 0
}

func validKMEdgePayload(data []byte) bool {
	if len(data) != kmEdgeLen || data[6] > 1 || !validKMCode(data[4], data[5]) {
		return false
	}
	n := wireOrder.Uint32(data)
	return n > 0 && n <= counterLimit
}
