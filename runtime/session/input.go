package session

import (
	"errors"
	"time"
)

func (t *transport) sendSnapshot(snapshot Snapshot) error {
	if t.options.Role != Viewer || !t.has(CapabilityGamepad) || t.inputSuspended {
		return ErrNotReady
	}
	// The initial neutral report must precede application state.
	if t.lastSnapshot.Number == 0 {
		return ErrBackpressure
	}
	if snapshot.Number == 0 {
		snapshot.Number = t.lastSnapshot.Number + 1
	}
	if snapshot.Number <= t.lastSnapshot.Number || snapshot.Number > counterLimit ||
		snapshot.EdgeWatermark > t.edgeNo || snapshot.Buttons&0x8000 != 0 {
		return errors.New("invalid normalized gamepad snapshot")
	}
	if t.nextSnapshot == nil || snapshot.Number >= t.nextSnapshot.Number {
		t.nextSnapshot = &snapshot
	}
	return nil
}

func (t *transport) sendEdge(edge Edge, now time.Time) error {
	if t.options.Role != Viewer || !t.has(CapabilityGamepad) || t.inputSuspended {
		return ErrNotReady
	}
	if t.lastSnapshot.Number == 0 {
		return ErrBackpressure
	}
	if edge.Number == 0 {
		edge.Number = t.edgeNo + 1
	}
	if edge.Number != t.edgeNo+1 || edge.Number > counterLimit || edge.Button >= 15 {
		return errors.New("invalid normalized gamepad edge")
	}
	for n := range t.edgeSent {
		if edge.Number-n >= reliableWindow {
			return ErrBackpressure
		}
	}
	data := make([]byte, 6)
	wireOrder.PutUint32(data, edge.Number)
	data[4] = edge.Button
	if edge.Down {
		data[5] = 1
	}
	t.edgeNo = edge.Number
	item := &outbound{kind: packetEdge, payload: data, deadline: now.Add(inputLifetime), number: edge.Number}
	t.edgeSent[edge.Number] = item
	t.priority = append(t.priority, item)
	return nil
}

func snapshotBytes(snapshot Snapshot) []byte {
	data := make([]byte, 22)
	wireOrder.PutUint32(data, snapshot.Number)
	wireOrder.PutUint32(data[4:], snapshot.EdgeWatermark)
	wireOrder.PutUint16(data[8:], snapshot.Buttons)
	wireOrder.PutUint16(data[10:], uint16(snapshot.LeftX))
	wireOrder.PutUint16(data[12:], uint16(snapshot.LeftY))
	wireOrder.PutUint16(data[14:], uint16(snapshot.RightX))
	wireOrder.PutUint16(data[16:], uint16(snapshot.RightY))
	wireOrder.PutUint16(data[18:], snapshot.LeftTrigger)
	wireOrder.PutUint16(data[20:], snapshot.RightTrigger)
	return data
}

func (t *transport) receiveSnapshot(data []byte, now time.Time) error {
	number := wireOrder.Uint32(data)
	if t.inputSuspended || number <= t.appliedSnapshot {
		return nil
	}
	snapshot := Snapshot{
		Number: number, EdgeWatermark: wireOrder.Uint32(data[4:]), Buttons: wireOrder.Uint16(data[8:]),
		LeftX: int16(wireOrder.Uint16(data[10:])), LeftY: int16(wireOrder.Uint16(data[12:])),
		RightX: int16(wireOrder.Uint16(data[14:])), RightY: int16(wireOrder.Uint16(data[16:])),
		LeftTrigger: wireOrder.Uint16(data[18:]), RightTrigger: wireOrder.Uint16(data[20:]),
	}
	if snapshot.EdgeWatermark == t.appliedEdge {
		t.buttons = snapshot.Buttons
	} else {
		snapshot.Buttons = t.buttons
	}
	t.appliedSnapshot, t.lastInput = number, now
	t.stats.InputEvents++
	if !t.session.emit(Event{Kind: EventSnapshot, Snapshot: snapshot}) {
		return ErrBackpressure
	}
	return nil
}

func (t *transport) receiveEdge(data []byte, now time.Time) error {
	if t.inputSuspended {
		return nil
	}
	edge := Edge{Number: wireOrder.Uint32(data), Button: data[4], Down: data[5] == 1}
	mask := uint16(1) << edge.Button
	if edge.Down {
		t.buttons |= mask
	} else {
		t.buttons &^= mask
	}
	t.appliedEdge, t.lastInput = edge.Number, now
	t.stats.InputEvents++
	if !t.session.emit(Event{Kind: EventEdge, Edge: edge}) {
		return ErrBackpressure
	}
	return nil
}

func (t *transport) ensureInput(now time.Time) {
	if !t.hasInput() || t.inputSuspended {
		return
	}
	if t.options.Role == Host && now.Sub(t.lastInput) >= inputLifetime {
		t.neutralize()
		return
	}
	if t.options.Role == Viewer && t.has(CapabilityKeyboardMouse) && t.nextKM == nil && t.lastKM.Number != 0 &&
		now.Sub(t.kmSentAt) >= 95*time.Millisecond {
		if t.lastKM.Number >= counterLimit {
			t.neutralize()
			return
		}
		next := t.lastKM
		next.Number++
		t.nextKM = &next
	}
	if t.options.Role == Viewer && t.has(CapabilityGamepad) && t.nextSnapshot == nil && now.Sub(t.snapshotSentAt) >= 95*time.Millisecond {
		if t.lastSnapshot.Number >= counterLimit {
			t.neutralize()
			return
		}
		next := t.lastSnapshot
		next.Number++
		t.nextSnapshot = &next
	}
}

func (t *transport) neutralize() {
	if t.inputSuspended || !t.ready || t.capabilities&(CapabilityGamepad|CapabilityNativeGamepad|CapabilityKeyboardMouse) == 0 {
		return
	}
	t.inputSuspended = true
	t.nextSnapshot, t.nextKM = nil, nil
	t.buttons = 0
	t.kmHeld = KMState{}
	t.session.events <- Event{Kind: EventNeutral}
}
