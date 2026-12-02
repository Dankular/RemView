package session

import (
	"errors"
	"fmt"
	"math/bits"
	"time"
)

const (
	frameLifetime    = 50 * time.Millisecond
	controlLifetime  = 2 * time.Second
	inputLifetime    = 250 * time.Millisecond
	idrInterval      = 250 * time.Millisecond
	peerTimeout      = 5 * time.Second
	datagramOverhead = 37 // DTLS header, explicit AES-GCM nonce and authentication tag.
)

type outbound struct {
	kind      byte
	payload   []byte
	videoWire []byte // Includes the reserved header and aliases payload after it.
	deadline  time.Time
	number    uint32
	attempts  int
	done      bool
	video     *outFrame
}

type sentRecord struct {
	item     *outbound
	at       time.Time
	bytes    int
	inFlight bool
}

type transport struct {
	session *Session
	options Options
	start   time.Time

	stats                    Stats
	lastSent, lastRecv       time.Time
	lastAck, lastAckCut      time.Time
	nextAck                  time.Time
	acksPending              int
	highestAcked             [3]uint32
	recent                   packetHistory
	sent                     map[uint32]*sentRecord
	packetNo                 uint32
	controlNo, edgeNo        uint32
	controlSent, edgeSent    map[uint32]*outbound
	controlOrder, edgeOrder  orderedReceive
	kmEdgeNo                 uint32
	kmEdgeSent               map[uint32]*outbound
	kmEdgeOrder              orderedReceive
	nextKM                   *KMState
	lastKM, kmHeld, kmTotals KMState
	kmSentAt                 time.Time
	appliedKM, appliedKMEdge uint32
	priority                 []*outbound
	videoRetry               []*outbound
	video                    []*outFrame
	videoFrames              int
	drains                   []chan error
	closing                  *outbound
	ended                    bool

	peer             Options
	ready            bool
	capabilities     uint16
	format           Format
	formatAccepted   bool
	lastFrameNo      uint32
	txIDR            bool
	partials         map[uint32]*inFrame
	reassemblyBytes  int
	deliveredFrame   uint32
	rxIDR            bool
	lastRequestedIDR time.Time
	lastPeerIDR      time.Time

	nextSnapshot    *Snapshot
	lastSnapshot    Snapshot
	snapshotSentAt  time.Time
	lastInput       time.Time
	inputSuspended  bool
	appliedSnapshot uint32
	appliedEdge     uint32
	buttons         uint16

	credit                         float64
	creditAt                       time.Time
	sampledRTT                     bool
	rttHistory                     []rttSample
	intervalRTT                    time.Duration
	intervalSent, intervalLost     uint64
	intervalBytes                  uint64
	intervalStart                  time.Time
	lossSampleStart                time.Time
	lossSampleSent, lossSampleLost uint64
	sendLimited, silenceCut        bool
	inflatedWindows                int
}

type rttSample struct {
	at  time.Time
	rtt time.Duration
}

func newTransport(s *Session, opts Options, now time.Time) *transport {
	return &transport{
		session: s, options: opts, start: now, lastSent: now, lastRecv: now, lastAck: now, lastAckCut: now,
		sent: make(map[uint32]*sentRecord), controlSent: make(map[uint32]*outbound),
		edgeSent: make(map[uint32]*outbound), kmEdgeSent: make(map[uint32]*outbound), partials: make(map[uint32]*inFrame),
		controlOrder: orderedReceive{next: 1}, edgeOrder: orderedReceive{next: 1}, kmEdgeOrder: orderedReceive{next: 1},
		credit: 2 * maxDatagram, creditAt: now, intervalStart: now, lossSampleStart: now, txIDR: true, rxIDR: true,
		stats: Stats{SmoothedRTT: 50 * time.Millisecond, RTTVariation: 25 * time.Millisecond,
			BitrateTarget: min(12_000_000, opts.MaxBitrate)},
	}
}

func (t *transport) command(cmd command, now time.Time) {
	if t.closing != nil {
		cmd.reply <- ErrClosed
		return
	}
	var err error
	e := cmd.event
	switch e.Kind {
	case 0:
		if len(t.drains) >= reliableWindow {
			err = ErrBackpressure
			break
		}
		t.drains = append(t.drains, cmd.reply)
		return
	case EventFormat:
		err = t.sendFormat(e.Format, now)
	case EventFrame:
		err = t.sendFrame(e.Frame, now)
	case EventSnapshot:
		err = t.sendSnapshot(e.Snapshot)
	case EventEdge:
		err = t.sendEdge(e.Edge, now)
	case EventKMState:
		err = t.sendKMState(e.KM)
	case EventKMEdge:
		err = t.sendKMEdge(e.KMEdge, now)
	case EventRequestIDR:
		err = t.requestIDR(e.Generation, now, false)
	case EventNativeGamepad:
		if !t.ready || t.capabilities&CapabilityNativeGamepad == 0 {
			err = ErrNotReady
		} else if len(e.Data) == 0 || len(e.Data) > MaxNativeGamepadPayload-t.options.relayOverhead() {
			err = errors.New("native gamepad record is outside the payload size")
		} else {
			err = t.queueControl(controlNativeGamepad, e.Data, now)
		}
	case EventClosed:
		t.neutralize()
		err = t.queueControl(controlClose, []byte{0}, now)
		if err != nil {
			t.ended = true
		} else {
			t.closing = t.controlSent[t.controlNo]
			t.closing.deadline = now.Add(max(time.Millisecond, t.stats.SmoothedRTT))
		}
	}
	cmd.reply <- err
}

func (t *transport) receive(data []byte, now time.Time) error {
	p, err := parsePacket(data, t.packetNo)
	if err != nil || len(data) > maxRecord-t.options.relayOverhead() || !t.validPayload(p) {
		t.stats.InvalidPackets++
		return nil
	}
	if !t.recent.add(p.number, now) {
		t.stats.DuplicatePackets++
		return nil
	}
	t.stats.PacketsReceived++
	t.lastRecv = now
	if p.kind != packetAck {
		if t.acksPending == 0 {
			t.nextAck = now.Add(time.Millisecond)
		}
		t.acksPending++
	}
	t.acceptAck(p, now)
	var processErr error
	switch p.kind {
	case packetControl:
		processErr = t.controlOrder.accept(p.payload, func(message []byte) error { return t.receiveControl(message, now) })
	case packetVideo:
		t.receiveVideo(p.payload, now)
	case packetSnapshot:
		processErr = t.receiveSnapshot(p.payload, now)
	case packetEdge:
		processErr = t.edgeOrder.accept(p.payload, func(edge []byte) error { return t.receiveEdge(edge, now) })
	case packetKMState:
		processErr = t.receiveKMState(p.payload, now)
	case packetKMEdge:
		processErr = t.kmEdgeOrder.accept(p.payload, func(edge []byte) error { return t.receiveKMEdge(edge, now) })
	}
	if processErr != nil {
		t.stats.InvalidPackets++
	}
	return processErr
}

func (t *transport) validPayload(p packet) bool {
	data := p.payload
	switch p.kind {
	case packetAck:
		return len(data) == 0 && p.ackLargest != 0
	case packetKeepalive:
		return len(data) == 0
	case packetControl:
		if len(data) < 5 {
			return false
		}
		number := wireOrder.Uint32(data)
		if number == 0 || number > counterLimit {
			return false
		}
		switch data[4] {
		case controlHello:
			return len(data) == 13
		case controlFormat:
			return t.options.Role == Viewer && len(data) == 25
		case controlFormatAck:
			return t.options.Role == Host && len(data) == 10 && data[9] <= 1
		case controlIDR:
			return t.options.Role == Host && len(data) == 9
		case controlClose:
			return len(data) == 6 && data[5] <= 3
		case controlNativeGamepad:
			return len(data) > 5
		default:
			return false
		}
	case packetVideo:
		if t.options.Role != Viewer || len(data) <= videoPrefix ||
			data[24]&^3 != 0 || data[25] != 0 || wireOrder.Uint16(data[26:]) != 0 {
			return false
		}
		generation, frame := wireOrder.Uint32(data), wireOrder.Uint32(data[4:])
		size, offset := wireOrder.Uint32(data[16:]), wireOrder.Uint32(data[20:])
		return generation > 0 && generation <= counterLimit && frame > 0 && frame <= counterLimit &&
			size > 0 && size <= maxFrameBytes && offset < size && uint32(len(data)-videoPrefix) <= size-offset
	case packetSnapshot:
		if t.options.Role != Host || !t.ready || t.capabilities&CapabilityGamepad == 0 || len(data) != 22 {
			return false
		}
		number, watermark := wireOrder.Uint32(data), wireOrder.Uint32(data[4:])
		return number > 0 && number <= counterLimit && watermark <= counterLimit && wireOrder.Uint16(data[8:])&0x8000 == 0
	case packetEdge:
		if t.options.Role != Host || !t.ready || t.capabilities&CapabilityGamepad == 0 || len(data) != 6 || data[4] >= 15 || data[5] > 1 {
			return false
		}
		number := wireOrder.Uint32(data)
		return number > 0 && number <= counterLimit
	case packetKMState:
		return t.options.Role == Host && t.ready && t.capabilities&CapabilityKeyboardMouse != 0 && validKMStatePayload(data)
	case packetKMEdge:
		return t.options.Role == Host && t.ready && t.capabilities&CapabilityKeyboardMouse != 0 && validKMEdgePayload(data)
	default:
		return false
	}
}

func (t *transport) acceptAck(p packet, now time.Time) {
	if p.ackLargest == 0 {
		return
	}
	ack := func(n uint32) *sentRecord {
		for i, seen := range t.highestAcked {
			if n == seen {
				break
			}
			if n > seen {
				copy(t.highestAcked[i+1:], t.highestAcked[i:])
				t.highestAcked[i] = n
				break
			}
		}
		r := t.sent[n]
		if r == nil {
			return nil
		}
		t.lastAck, t.lastAckCut = now, now
		delete(t.sent, n)
		if r.inFlight {
			t.stats.InFlightBytes -= r.bytes
		}
		if r.item != nil {
			t.finish(r.item)
			if r.item.kind == packetEdge || r.item.kind == packetSnapshot || r.item.kind == packetKMEdge || r.item.kind == packetKMState {
				t.stats.InputAckRTT = now.Sub(r.at)
			}
		}
		return r
	}
	if r := ack(p.ackLargest); r != nil {
		t.observeRTT(now.Sub(r.at) - min(time.Duration(p.ackDelay)*time.Microsecond, 2*time.Millisecond))
	}
	for remaining := p.ackMask; remaining != 0; remaining &= remaining - 1 {
		i := uint32(bits.TrailingZeros64(remaining))
		ack(p.ackLargest - 1 - i)
	}
	for n, sent := range t.sent {
		if sent.inFlight && n < t.highestAcked[2] {
			t.lose(sent, now, true)
		}
	}
}

func (t *transport) observeRTT(sample time.Duration) {
	sample = max(100*time.Microsecond, sample)
	if t.intervalRTT == 0 || sample < t.intervalRTT {
		t.intervalRTT = sample
	}
	if !t.sampledRTT {
		t.sampledRTT = true
		t.stats.SmoothedRTT = sample
		t.stats.RTTVariation = sample / 2
		return
	}
	delta := t.stats.SmoothedRTT - sample
	if delta < 0 {
		delta = -delta
	}
	t.stats.RTTVariation = (3*t.stats.RTTVariation + delta) / 4
	t.stats.SmoothedRTT = (7*t.stats.SmoothedRTT + sample) / 8
}

func (t *transport) lose(sent *sentRecord, now time.Time, fast bool) {
	sent.inFlight = false
	t.stats.InFlightBytes -= sent.bytes
	t.stats.LostPackets++
	t.intervalLost++
	item := sent.item
	if item == nil || item.done || item.kind == packetSnapshot || item.kind == packetKMState {
		return
	}
	switch item.kind {
	case packetControl, packetEdge, packetKMEdge:
		if now.Add(t.stats.SmoothedRTT / 2).After(item.deadline) {
			return
		}
		t.priority = append(t.priority, item)
	case packetVideo:
		if item.attempts > 1 || item.video.failed || !item.deadline.After(now.Add(t.stats.SmoothedRTT/2+2*time.Millisecond)) {
			t.breakVideo(item.video, now)
			return
		}
		t.videoRetry = append(t.videoRetry, item)
	}
	if fast {
		t.stats.FastRetries++
	} else {
		t.stats.TimerRetries++
	}
}

func (t *transport) finish(item *outbound) {
	if item.done {
		return
	}
	item.done = true
	switch item.kind {
	case packetControl:
		delete(t.controlSent, item.number)
	case packetEdge:
		delete(t.edgeSent, item.number)
	case packetKMEdge:
		delete(t.kmEdgeSent, item.number)
	case packetVideo:
		item.video.outstanding--
		t.finishVideo(item.video)
	}
}

func (t *transport) advance(now time.Time) error {
	if t.closing != nil && (t.closing.done || !now.Before(t.closing.deadline)) {
		t.ended = true
		return nil
	}
	if now.Sub(t.lastRecv) >= peerTimeout {
		return errors.New("paired peer stopped responding")
	}
	t.ensureInput(now)
	t.expireVideo(now)
	for _, item := range t.controlSent {
		if !now.Before(item.deadline) {
			return errors.New("reliable control window expired")
		}
	}
	for _, item := range t.edgeSent {
		if !now.Before(item.deadline) {
			t.neutralize()
			for _, pending := range t.edgeSent {
				t.finish(pending)
			}
			break
		}
	}
	for _, item := range t.kmEdgeSent {
		if !now.Before(item.deadline) {
			t.neutralize()
			for _, pending := range t.kmEdgeSent {
				t.finish(pending)
			}
			break
		}
	}
	rto := max(20*time.Millisecond, t.stats.SmoothedRTT+4*t.stats.RTTVariation)
	for number, sent := range t.sent {
		backoff := rto
		if sent.item != nil && sent.item.attempts > 1 {
			backoff *= time.Duration(1 << min(sent.item.attempts-1, 5))
		}
		if sent.inFlight && now.Sub(sent.at) >= min(backoff, 500*time.Millisecond) {
			t.lose(sent, now, false)
		}
		if !sent.inFlight && (t.packetNo-number >= receiveHistory || now.Sub(sent.at) > peerTimeout) {
			delete(t.sent, number)
		}
	}
	t.adjustRate(now)
	// Carry up to four milliseconds of pacing credit across scheduler jitter.
	// Bound bursts even at the highest negotiated rate.
	burst := min(8*maxDatagram, max(2*maxDatagram, float64(t.stats.BitrateTarget)/8*0.004))
	t.credit = min(burst, t.credit+now.Sub(t.creditAt).Seconds()*float64(t.stats.BitrateTarget)/8)
	t.creditAt = now
	if err := t.flush(now); err != nil {
		return err
	}
	t.stats.QueueDepth = len(t.controlSent) + len(t.edgeSent) + len(t.kmEdgeSent) + t.videoFrames
	if t.stats.QueueDepth == 0 {
		for _, waiter := range t.drains {
			waiter <- nil
		}
		t.drains = t.drains[:0]
	}
	return nil
}

func (t *transport) flush(now time.Time) error {
	for range 8 {
		item := t.nextOutbound(now)
		if item == nil {
			break
		}
		if err := t.transmit(item.kind, item.payload, item, now); err != nil {
			return err
		}
	}
	if t.acksPending > 0 && (t.acksPending >= 8 || !now.Before(t.nextAck)) {
		if err := t.transmit(packetAck, nil, nil, now); err != nil {
			return err
		}
	}
	if now.Sub(t.lastSent) >= 500*time.Millisecond && t.maySend(0) {
		return t.transmit(packetKeepalive, nil, nil, now)
	}
	return nil
}

func (t *transport) maySend(payload int) bool {
	bytes := payload + headerBytes + datagramOverhead + t.options.relayOverhead()
	// The receiver can batch eight datagrams per ACK on short-RTT paths.
	bdp := max(8*maxDatagram, int(t.stats.SmoothedRTT.Seconds()*float64(t.stats.BitrateTarget)/8))
	if t.stats.InFlightBytes+bytes > bdp || t.credit < float64(bytes) {
		if payload > 0 {
			t.sendLimited = true
		}
		return false
	}
	return true
}

func (t *transport) nextOutbound(now time.Time) *outbound {
	for len(t.priority) != 0 {
		item := t.priority[0]
		if !item.done {
			if t.maySend(len(item.payload)) {
				t.priority[0] = nil
				t.priority = t.priority[1:]
				return item
			}
			return nil
		}
		t.priority[0] = nil
		t.priority = t.priority[1:]
	}
	if t.closing != nil {
		return nil
	}
	if t.nextSnapshot != nil && now.Sub(t.snapshotSentAt) >= 8*time.Millisecond {
		if t.maySend(22) {
			snapshot := *t.nextSnapshot
			t.nextSnapshot = nil
			t.lastSnapshot, t.snapshotSentAt = snapshot, now
			return &outbound{kind: packetSnapshot, payload: snapshotBytes(snapshot)}
		}
		return nil
	}
	if t.nextKM != nil && now.Sub(t.kmSentAt) >= 8*time.Millisecond {
		if t.maySend(kmStateLen) {
			state := *t.nextKM
			t.nextKM = nil
			t.lastKM, t.kmSentAt = state, now
			return &outbound{kind: packetKMState, payload: kmStateBytes(state)}
		}
		return nil
	}
	for len(t.videoRetry) != 0 {
		item := t.videoRetry[0]
		if !item.done && !item.video.failed {
			if !item.deadline.After(now.Add(t.stats.SmoothedRTT/2 + 2*time.Millisecond)) {
				t.breakVideo(item.video, now)
			} else if t.maySend(len(item.payload)) {
				t.videoRetry[0] = nil
				t.videoRetry = t.videoRetry[1:]
				return item
			} else {
				return nil
			}
		}
		t.videoRetry[0] = nil
		t.videoRetry = t.videoRetry[1:]
	}
	return t.nextVideo(now)
}

func (t *transport) transmit(kind byte, payload []byte, item *outbound, now time.Time) error {
	if t.packetNo >= counterLimit {
		return errors.New("packet counter requires a new DTLS association")
	}
	t.packetNo++
	largest, mask, delay := t.recent.ack(now)
	p := packet{kind: kind, number: t.packetNo, ackLargest: largest, ackMask: mask, ackDelay: delay, payload: payload}
	var wire []byte
	if item != nil && item.videoWire != nil {
		wire = item.videoWire
		p.writeHeader(wire)
	} else {
		wire = p.marshal()
	}
	if err := t.session.conn.SetWriteDeadline(now.Add(frameLifetime)); err != nil {
		return err
	}
	if _, err := t.session.conn.Write(wire); err != nil {
		return fmt.Errorf("write DTLS record: %w", err)
	}
	bytes := len(wire) + datagramOverhead + t.options.relayOverhead()
	t.stats.PacketsSent++
	t.stats.DatagramBytesSent += uint64(bytes)
	t.intervalBytes += uint64(bytes)
	t.credit = max(0, t.credit-float64(bytes))
	t.lastSent, t.acksPending = now, 0
	if kind != packetAck {
		if t.stats.InFlightBytes == 0 {
			t.lastAckCut = now
		}
		t.stats.InFlightBytes += bytes
		t.intervalSent++
		t.sent[p.number] = &sentRecord{item: item, at: now, bytes: bytes, inFlight: true}
		if item != nil {
			item.attempts++
		}
	}
	return nil
}

func (t *transport) adjustRate(now time.Time) {
	if t.stats.InFlightBytes > 0 && now.Sub(t.lastAck) >= max(20*time.Millisecond, 2*t.stats.SmoothedRTT) &&
		now.Sub(t.lastAckCut) >= max(20*time.Millisecond, 2*t.stats.SmoothedRTT) {
		t.stats.BitrateTarget = min(t.options.MaxBitrate, max(64_000, t.stats.BitrateTarget/2))
		t.lastAckCut = now
		t.silenceCut = true
	}
	elapsed := now.Sub(t.intervalStart)
	if elapsed < max(100*time.Millisecond, t.stats.SmoothedRTT) {
		return
	}
	t.stats.SendRate = int64(float64(t.intervalBytes*8) / elapsed.Seconds())
	if t.intervalRTT != 0 {
		t.rttHistory = append(t.rttHistory, rttSample{at: now, rtt: t.intervalRTT})
	}
	floor := t.stats.SmoothedRTT
	for len(t.rttHistory) != 0 && now.Sub(t.rttHistory[0].at) > 10*time.Second {
		t.rttHistory = t.rttHistory[1:]
	}
	for _, sample := range t.rttHistory {
		floor = min(floor, sample.rtt)
	}
	if t.sampledRTT && t.stats.SmoothedRTT > floor+10*time.Millisecond {
		t.inflatedWindows++
	} else {
		t.inflatedWindows = 0
	}
	// At 2%, a single packet needs a denominator of 50. Combine sparse
	// intervals; repeated losses can still trigger an immediate reduction.
	t.lossSampleSent += t.intervalSent
	t.lossSampleLost += t.intervalLost
	lossCongestion := false
	if t.lossSampleSent >= 50 || t.lossSampleLost >= 2 || now.Sub(t.lossSampleStart) >= time.Second {
		lossCongestion = (t.lossSampleSent >= 50 || t.lossSampleLost >= 2) &&
			t.lossSampleLost*100 >= t.lossSampleSent*2
		t.lossSampleStart, t.lossSampleSent, t.lossSampleLost = now, 0, 0
	}
	switch {
	case lossCongestion || t.inflatedWindows >= 2:
		t.stats.BitrateTarget = min(t.options.MaxBitrate, max(64_000, t.stats.BitrateTarget*4/5))
	case t.intervalLost == 0 && t.intervalSent > 0 && t.sendLimited && !t.silenceCut && t.lastAck.After(t.intervalStart) &&
		(t.stats.InFlightBytes == 0 || now.Sub(t.lastAck) < max(20*time.Millisecond, 2*t.stats.SmoothedRTT)):
		t.stats.BitrateTarget = min(t.options.MaxBitrate, t.stats.BitrateTarget+max(250_000, t.stats.BitrateTarget/20))
	}
	t.intervalStart, t.intervalRTT = now, 0
	t.intervalSent, t.intervalLost, t.intervalBytes = 0, 0, 0
	t.sendLimited, t.silenceCut = false, false
}
