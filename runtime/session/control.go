package session

import (
	"bytes"
	"errors"
	"time"
)

type orderedReceive struct {
	next    uint32
	waiting map[uint32][]byte
}

func (r *orderedReceive) accept(payload []byte, apply func([]byte) error) error {
	number := wireOrder.Uint32(payload)
	if number < r.next {
		return nil
	}
	if number-r.next >= reliableWindow {
		return errProtocol
	}
	if number > r.next {
		if r.waiting == nil {
			r.waiting = make(map[uint32][]byte)
		}
		if buffered, ok := r.waiting[number]; ok && !bytes.Equal(buffered, payload) {
			return errProtocol
		}
		r.waiting[number] = bytes.Clone(payload)
		return nil
	}
	for payload != nil {
		if err := apply(payload); err != nil {
			return err
		}
		r.next++
		payload = r.waiting[r.next]
		delete(r.waiting, r.next)
	}
	return nil
}

func (t *transport) helloBytes() []byte {
	data := make([]byte, 8)
	wireOrder.PutUint16(data, t.options.MaxWidth)
	wireOrder.PutUint16(data[2:], t.options.MaxHeight)
	wireOrder.PutUint16(data[4:], t.options.MaxFPS)
	wireOrder.PutUint16(data[6:], t.options.Capabilities)
	return data
}

func (t *transport) queueControl(opcode byte, data []byte, now time.Time) error {
	if t.controlNo >= counterLimit {
		return errors.New("control counter requires a new DTLS association")
	}
	number := t.controlNo + 1
	for n := range t.controlSent {
		if number-n >= reliableWindow {
			return ErrBackpressure
		}
	}
	t.controlNo = number
	payload := make([]byte, 5+len(data))
	wireOrder.PutUint32(payload, number)
	payload[4] = opcode
	copy(payload[5:], data)
	item := &outbound{kind: packetControl, payload: payload, deadline: now.Add(controlLifetime), number: number}
	t.controlSent[number] = item
	t.priority = append(t.priority, item)
	return nil
}

func (t *transport) receiveControl(message []byte, now time.Time) error {
	opcode, data := message[4], message[5:]
	if (!t.ready && opcode != controlHello) || (t.ready && opcode == controlHello) {
		return errProtocol
	}
	switch opcode {
	case controlHello:
		if len(data) != 8 {
			return errProtocol
		}
		t.peer = Options{
			MaxWidth: wireOrder.Uint16(data), MaxHeight: wireOrder.Uint16(data[2:]),
			MaxFPS: wireOrder.Uint16(data[4:]), Capabilities: wireOrder.Uint16(data[6:]),
		}
		if t.peer.MaxWidth == 0 || t.peer.MaxHeight == 0 || t.peer.MaxFPS == 0 ||
			t.peer.Capabilities&^(CapabilityVideo|CapabilityGamepad|CapabilityAudio|CapabilityNativeGamepad|CapabilityKeyboardMouse) != 0 {
			return errProtocol
		}
		t.capabilities = t.peer.Capabilities & t.options.Capabilities
		t.ready = true
		t.lastInput = now
		if t.options.Role == Viewer && t.capabilities&CapabilityGamepad != 0 {
			t.nextSnapshot = &Snapshot{Number: 1}
		}
		if t.options.Role == Viewer && t.capabilities&CapabilityKeyboardMouse != 0 {
			t.nextKM = &KMState{Number: 1}
		}
		if !t.session.emit(Event{Kind: EventReady, Capabilities: t.capabilities}) {
			return ErrBackpressure
		}
	case controlFormat:
		return t.receiveFormat(data, now)
	case controlFormatAck:
		if t.options.Role != Host || !t.has(CapabilityVideo) || len(data) != 5 ||
			wireOrder.Uint32(data) == 0 || wireOrder.Uint32(data) != t.format.Generation || data[4] > 1 || t.formatAccepted {
			return errProtocol
		}
		t.formatAccepted = data[4] == 0
		if !t.session.emit(Event{Kind: EventFormatAck, Generation: t.format.Generation, Accepted: t.formatAccepted}) {
			return ErrBackpressure
		}
		if !t.formatAccepted {
			return t.closeUnavailableMedia(now)
		}
	case controlIDR:
		if t.options.Role != Host || !t.has(CapabilityVideo) || len(data) != 4 {
			return errProtocol
		}
		generation := wireOrder.Uint32(data)
		if generation == 0 || generation > t.format.Generation {
			return errProtocol
		}
		if generation == t.format.Generation && t.formatAccepted && now.Sub(t.lastPeerIDR) >= idrInterval {
			t.lastPeerIDR = now
			t.txIDR = true
			if !t.session.emit(Event{Kind: EventRequestIDR, Generation: generation}) {
				return ErrBackpressure
			}
		}
	case controlClose:
		if len(data) != 1 || data[0] > 3 {
			return errProtocol
		}
		t.neutralize()
		if t.acksPending != 0 {
			if err := t.transmit(packetAck, nil, nil, now); err != nil {
				return err
			}
		}
		t.ended = true
	case controlNativeGamepad:
		if !t.has(CapabilityNativeGamepad) || len(data) == 0 || len(data) > MaxNativeGamepadPayload {
			return errProtocol
		}
		if !t.session.emit(Event{Kind: EventNativeGamepad, Data: data}) {
			return ErrBackpressure
		}
	default:
		return errProtocol
	}
	return nil
}

func (t *transport) closeUnavailableMedia(now time.Time) error {
	t.neutralize()
	if err := t.queueControl(controlClose, []byte{3}, now); err != nil {
		return err
	}
	t.closing = t.controlSent[t.controlNo]
	t.closing.deadline = now.Add(max(time.Millisecond, t.stats.SmoothedRTT))
	return nil
}

func (t *transport) has(cap uint16) bool {
	return t.ready && t.capabilities&cap == cap
}

func (t *transport) supports(format Format) bool {
	return format.Width > 0 && format.Width <= min(t.options.MaxWidth, t.peer.MaxWidth) &&
		format.Height > 0 && format.Height <= min(t.options.MaxHeight, t.peer.MaxHeight) &&
		format.FPSNum > 0 && format.FPSDen > 0 &&
		uint64(format.FPSNum) <= uint64(min(t.options.MaxFPS, t.peer.MaxFPS))*uint64(format.FPSDen)
}

func (t *transport) sendFormat(format Format, now time.Time) error {
	if t.options.Role != Host || !t.has(CapabilityVideo) || (t.format.Generation != 0 && !t.formatAccepted) {
		return ErrNotReady
	}
	if format.Generation == 0 {
		format.Generation = t.format.Generation + 1
	}
	if format.Generation != t.format.Generation+1 || format.Generation > counterLimit || !t.supports(format) {
		return errors.New("video format violates the negotiated profile or generation sequence")
	}
	data := make([]byte, 20)
	wireOrder.PutUint32(data, format.Generation)
	wireOrder.PutUint16(data[4:], format.Width)
	wireOrder.PutUint16(data[6:], format.Height)
	wireOrder.PutUint32(data[8:], format.FPSNum)
	wireOrder.PutUint32(data[12:], format.FPSDen)
	copy(data[16:], []byte{1, 3, 8, 1})
	if err := t.queueControl(controlFormat, data, now); err != nil {
		return err
	}
	for _, frame := range t.video {
		t.failVideo(frame)
	}
	t.video = t.video[:0]
	t.format, t.formatAccepted, t.lastFrameNo, t.txIDR = format, false, 0, true
	return nil
}

func (t *transport) receiveFormat(data []byte, now time.Time) error {
	if t.options.Role != Viewer || !t.has(CapabilityVideo) || len(data) != 20 {
		return errProtocol
	}
	format := Format{
		Generation: wireOrder.Uint32(data), Width: wireOrder.Uint16(data[4:]), Height: wireOrder.Uint16(data[6:]),
		FPSNum: wireOrder.Uint32(data[8:]), FPSDen: wireOrder.Uint32(data[12:]),
	}
	if format.Generation != t.format.Generation+1 || format.Generation > counterLimit {
		return errProtocol
	}
	supported := t.supports(format) && bytes.Equal(data[16:], []byte{1, 3, 8, 1})
	status := make([]byte, 5)
	wireOrder.PutUint32(status, format.Generation)
	if !supported {
		status[4] = 1
	}
	if err := t.queueControl(controlFormatAck, status, now); err != nil {
		return err
	}
	for number := range t.partials {
		t.releasePartial(number)
	}
	t.format, t.formatAccepted, t.deliveredFrame = format, supported, 0
	t.rxIDR, t.lastRequestedIDR = true, time.Time{}
	if supported && !t.session.emit(Event{Kind: EventFormat, Format: format}) {
		return ErrBackpressure
	}
	if !supported {
		return t.closeUnavailableMedia(now)
	}
	return nil
}

func (t *transport) requestIDR(generation uint32, now time.Time, automatic bool) error {
	if t.options.Role != Viewer || !t.formatAccepted || generation != t.format.Generation {
		return ErrNotReady
	}
	if now.Sub(t.lastRequestedIDR) < idrInterval {
		return nil
	}
	if automatic {
		t.rxIDR = true
	}
	data := make([]byte, 4)
	wireOrder.PutUint32(data, generation)
	if err := t.queueControl(controlIDR, data, now); err != nil {
		return err
	}
	t.lastRequestedIDR = now
	return nil
}
