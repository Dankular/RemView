package session

import (
	"bytes"
	"errors"
	"math/bits"
	"time"
)

var ErrNeedIDR = errors.New("video needs an IDR with VPS, SPS and PPS")

const (
	frameIDR        = 1
	frameParameters = 2
	maxVideoFrames  = 3
	maxReassembly   = 12 << 20
)

type outFrame struct {
	frame       Frame
	deadline    time.Time
	ackDeadline time.Time
	offset      int
	outstanding int
	failed      bool
	complete    bool
}

type inFrame struct {
	frame    Frame
	received []uint64
	left     int
	deadline time.Time
}

func (t *transport) sendFrame(frame Frame, now time.Time) error {
	if t.options.Role != Host || !t.formatAccepted || frame.Generation != t.format.Generation {
		return ErrNotReady
	}
	if len(frame.Data) == 0 || len(frame.Data) > maxFrameBytes {
		return errors.New("encoded frame size is outside the RemoteView limit")
	}
	if frame.Number == 0 {
		frame.Number = t.lastFrameNo + 1
	}
	if frame.Number <= t.lastFrameNo || frame.Number > counterLimit {
		return errors.New("invalid frame number")
	}
	gap := frame.Number != t.lastFrameNo+1
	if frame.CapturedAt.IsZero() {
		frame.CapturedAt = now
	}
	if frame.CapturedAt.After(now) {
		return errors.New("capture time is in the future")
	}
	deadline := frame.CapturedAt.Add(frameLifetime)
	if !deadline.After(now) {
		t.stats.FrameExpirations++
		t.requireLocalIDR(now)
		return ErrExpired
	}
	if (t.txIDR || gap) && !(frame.IDR && frame.Parameters) {
		t.requireLocalIDR(now)
		return ErrNeedIDR
	}
	// A fully transmitted picture has no unsent payload in the pacer.
	// Bound ACK bookkeeping separately while preserving the send queue limit.
	queued := 0
	for _, work := range t.video {
		if !work.failed && !work.complete && work.ackDeadline.IsZero() {
			queued++
		}
	}
	if queued >= maxVideoFrames || t.videoFrames >= 2*maxVideoFrames {
		return ErrBackpressure
	}
	frame.CaptureUS = uint64(max(0, frame.CapturedAt.Sub(t.start).Microseconds()))
	frame.Data = bytes.Clone(frame.Data)
	t.lastFrameNo, t.txIDR = frame.Number, false
	t.videoFrames++
	t.video = append(t.video, &outFrame{frame: frame, deadline: deadline})
	return nil
}

func (t *transport) nextVideo(now time.Time) *outbound {
	for _, work := range t.video {
		if work.failed || !work.ackDeadline.IsZero() {
			continue
		}
		if now.Sub(t.lastAck) >= peerTimeout {
			return nil
		}
		frame := work.frame
		size := min(videoChunk-t.options.relayOverhead(), len(frame.Data)-work.offset)
		if !t.maySend(videoPrefix + size) {
			return nil
		}
		wire := make([]byte, headerBytes+videoPrefix+size)
		payload := wire[headerBytes:]
		wireOrder.PutUint32(payload, frame.Generation)
		wireOrder.PutUint32(payload[4:], frame.Number)
		wireOrder.PutUint64(payload[8:], frame.CaptureUS)
		wireOrder.PutUint32(payload[16:], uint32(len(frame.Data)))
		wireOrder.PutUint32(payload[20:], uint32(work.offset))
		if frame.IDR {
			payload[24] |= frameIDR
		}
		if frame.Parameters {
			payload[24] |= frameParameters
		}
		copy(payload[videoPrefix:], frame.Data[work.offset:work.offset+size])
		work.offset += size
		work.outstanding++
		if work.offset == len(frame.Data) {
			ackWait := min(frameLifetime, max(20*time.Millisecond, t.stats.SmoothedRTT+4*t.stats.RTTVariation))
			work.ackDeadline = now.Add(ackWait)
			work.frame.Data = nil // Outstanding packets retain their own retry payload.
		}
		return &outbound{kind: packetVideo, payload: payload, videoWire: wire, deadline: work.deadline, video: work}
	}
	return nil
}

func (t *transport) finishVideo(frame *outFrame) {
	if !frame.failed && !frame.complete && !frame.ackDeadline.IsZero() && frame.outstanding == 0 {
		frame.complete = true
		t.videoFrames--
		t.stats.FramesSent++
	}
}

func (t *transport) failVideo(frame *outFrame) {
	if frame.failed || frame.complete {
		return
	}
	frame.failed = true
	frame.frame.Data = nil
	t.videoFrames--
	t.stats.FrameExpirations++
}

func (t *transport) breakVideo(frame *outFrame, now time.Time) {
	if frame.failed || frame.complete {
		return
	}
	t.failVideo(frame)
	for _, next := range t.video {
		if next.frame.Number <= frame.frame.Number || next.failed {
			continue
		}
		if next.frame.IDR && next.frame.Parameters {
			return
		}
		t.failVideo(next)
	}
	t.requireLocalIDR(now)
}

func (t *transport) requireLocalIDR(now time.Time) {
	if !t.txIDR || now.Sub(t.lastPeerIDR) >= idrInterval {
		t.txIDR = true
		if now.Sub(t.lastPeerIDR) >= idrInterval {
			t.lastPeerIDR = now
			t.session.emit(Event{Kind: EventRequestIDR, Generation: t.format.Generation})
		}
	}
}

func (t *transport) expireVideo(now time.Time) {
	work := t.video[:0]
	for _, frame := range t.video {
		if !now.Before(frame.deadline) && !now.Before(frame.ackDeadline) {
			t.breakVideo(frame, now)
		}
		if !frame.failed && !frame.complete {
			work = append(work, frame)
		}
	}
	clear(t.video[len(work):])
	t.video = work
	needRecovery := false
	for number, partial := range t.partials {
		if !now.Before(partial.deadline) {
			t.releasePartial(number)
			t.stats.FrameExpirations++
			needRecovery = true
		}
	}
	if needRecovery {
		t.rxIDR = true
		_ = t.requestIDR(t.format.Generation, now, true)
		t.deliverFrames(now)
	}
	if t.rxIDR && t.formatAccepted && !t.lastRequestedIDR.IsZero() {
		_ = t.requestIDR(t.format.Generation, now, true)
	}
}

func (t *transport) receiveVideo(data []byte, now time.Time) {
	generation, number := wireOrder.Uint32(data), wireOrder.Uint32(data[4:])
	if !t.formatAccepted || generation != t.format.Generation || number <= t.deliveredFrame {
		return
	}
	size, offset := int(wireOrder.Uint32(data[16:])), int(wireOrder.Uint32(data[20:]))
	captured, flags := wireOrder.Uint64(data[8:]), data[24]
	partial := t.partials[number]
	if partial == nil {
		if t.rxIDR && flags&(frameIDR|frameParameters) != frameIDR|frameParameters {
			_ = t.requestIDR(generation, now, true)
			return
		}
		words := (size + 63) / 64
		for len(t.partials) >= maxVideoFrames || t.reassemblyBytes+size+words*8 > maxReassembly {
			oldestNo := number
			for current := range t.partials {
				oldestNo = min(oldestNo, current)
			}
			if oldestNo == number {
				return
			}
			t.releasePartial(oldestNo)
			t.stats.FrameExpirations++
			t.rxIDR = true
			_ = t.requestIDR(generation, now, true)
		}
		partial = &inFrame{
			frame: Frame{Generation: generation, Number: number, CaptureUS: captured,
				IDR: flags&frameIDR != 0, Parameters: flags&frameParameters != 0, Data: make([]byte, size)},
			received: make([]uint64, words), left: size, deadline: now.Add(frameLifetime),
		}
		t.partials[number] = partial
		t.reassemblyBytes += size + words*8
	}
	frame := &partial.frame
	if size != len(frame.Data) || captured != frame.CaptureUS || (flags&frameIDR != 0) != frame.IDR ||
		(flags&frameParameters != 0) != frame.Parameters || !partial.insert(offset, data[videoPrefix:]) {
		t.releasePartial(number)
		t.stats.InvalidPackets++
		t.rxIDR = true
		_ = t.requestIDR(generation, now, true)
		return
	}
	t.deliverFrames(now)
}

func (f *inFrame) insert(offset int, data []byte) bool {
	end := offset + len(data)
	for pos := offset; pos < end; {
		shift := uint(pos % 64)
		n := min(64-int(shift), end-pos)
		mask := (uint64(1)<<uint(n) - 1) << shift
		word := &f.received[pos/64]
		overlap := *word & mask
		if overlap == mask {
			if !bytes.Equal(f.frame.Data[pos:pos+n], data[pos-offset:pos-offset+n]) {
				return false
			}
		} else {
			for seen := overlap; seen != 0; seen &= seen - 1 {
				i := pos - int(shift) + bits.TrailingZeros64(seen)
				if f.frame.Data[i] != data[i-offset] {
					return false
				}
			}
			f.left -= n - bits.OnesCount64(overlap)
			*word |= mask
		}
		pos += n
	}
	copy(f.frame.Data[offset:end], data)
	return true
}

func (t *transport) releasePartial(number uint32) {
	partial := t.partials[number]
	if partial != nil {
		delete(t.partials, number)
		t.reassemblyBytes -= len(partial.frame.Data) + len(partial.received)*8
	}
}

func (t *transport) deliverFrames(now time.Time) {
	for {
		number := t.deliveredFrame + 1
		candidate := t.partials[number]
		if t.rxIDR || candidate == nil || candidate.left != 0 {
			candidate = nil
			for n, possible := range t.partials {
				if possible.left == 0 && possible.frame.IDR && possible.frame.Parameters && (candidate == nil || n < number) {
					candidate, number = possible, n
				}
			}
		}
		if candidate == nil || candidate.left != 0 {
			return
		}
		if len(t.session.events) >= maxVideoFrames || !t.session.emit(Event{Kind: EventFrame, Frame: candidate.frame, Generation: candidate.frame.Generation}) {
			t.rxIDR = true
			_ = t.requestIDR(t.format.Generation, now, true)
			t.stats.FrameExpirations++
			t.releasePartial(number)
			return
		}
		for n := range t.partials {
			if n <= number {
				t.releasePartial(n)
			}
		}
		t.deliveredFrame, t.rxIDR = number, false
		t.lastRequestedIDR = time.Time{}
		t.stats.FramesReceived++
	}
}
