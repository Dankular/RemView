package session

import (
	"encoding/binary"
	"errors"
	"time"
)

const (
	maxRecord      = 1152
	headerBytes    = 28
	maxPayload     = maxRecord - headerBytes
	videoPrefix    = 28
	videoChunk     = maxPayload - videoPrefix
	maxFrameBytes  = 4 << 20
	counterLimit   = 0xffffff00
	receiveHistory = 2048
	reliableWindow = 64
)

const (
	packetAck byte = iota
	packetControl
	packetVideo
	packetSnapshot
	packetEdge
	packetAudio
	packetKeepalive
	packetKMState
	packetKMEdge
)

const (
	controlHello byte = iota + 1
	controlFormat
	controlFormatAck
	controlIDR
	controlClose
	controlNativeGamepad
)

const MaxNativeGamepadPayload = maxPayload - 5

var (
	wireOrder   = binary.BigEndian
	errProtocol = errors.New("invalid RemoteView protocol packet")
)

type packet struct {
	kind       byte
	number     uint32
	ackLargest uint32
	ackMask    uint64
	ackDelay   uint16
	payload    []byte
}

func parsePacket(wire []byte, sent uint32) (packet, error) {
	if len(wire) < headerBytes || len(wire) > maxRecord || wireOrder.Uint16(wire) != 0x5256 ||
		wire[2] != 1 || wire[3] > packetKMEdge || wire[4]&^1 != 0 || wire[5] != 0 ||
		wireOrder.Uint16(wire[26:]) != 0 || len(wire)-headerBytes != int(wireOrder.Uint16(wire[6:])) {
		return packet{}, errProtocol
	}
	p := packet{
		kind:       wire[3],
		number:     wireOrder.Uint32(wire[8:]),
		ackLargest: wireOrder.Uint32(wire[12:]),
		ackMask:    wireOrder.Uint64(wire[16:]),
		ackDelay:   wireOrder.Uint16(wire[24:]),
		payload:    wire[headerBytes:],
	}
	if p.number == 0 || p.number > counterLimit || p.ackLargest > sent ||
		(wire[4] == 0 && (p.ackLargest != 0 || p.ackMask != 0 || p.ackDelay != 0)) ||
		(wire[4] == 1 && (p.ackLargest == 0 || (p.ackLargest <= 64 && p.ackMask>>(p.ackLargest-1) != 0))) {
		return packet{}, errProtocol
	}
	return p, nil
}

func (p packet) marshal() []byte {
	wire := make([]byte, headerBytes+len(p.payload))
	p.writeHeader(wire)
	copy(wire[headerBytes:], p.payload)
	return wire
}

func (p packet) writeHeader(wire []byte) {
	wireOrder.PutUint16(wire, 0x5256)
	wire[2] = 1
	wire[3] = p.kind
	wire[4] = 0
	if p.ackLargest != 0 {
		wire[4] = 1
	}
	wireOrder.PutUint16(wire[6:], uint16(len(p.payload)))
	wireOrder.PutUint32(wire[8:], p.number)
	wireOrder.PutUint32(wire[12:], p.ackLargest)
	wireOrder.PutUint64(wire[16:], p.ackMask)
	wireOrder.PutUint16(wire[24:], p.ackDelay)
}

type packetHistory struct {
	numbers [receiveHistory]uint32
	largest uint32
	mask    uint64
	at      time.Time
}

func (h *packetHistory) add(number uint32, now time.Time) bool {
	if (number < h.largest && h.largest-number >= receiveHistory) || h.numbers[number%receiveHistory] == number {
		return false
	}
	h.numbers[number%receiveHistory] = number
	if number > h.largest {
		distance := number - h.largest
		h.mask <<= distance
		if h.largest != 0 {
			h.mask |= uint64(1) << (distance - 1)
		}
		h.largest, h.at = number, now
	} else if distance := h.largest - number; distance > 0 && distance <= 64 {
		h.mask |= uint64(1) << (distance - 1)
	}
	return true
}

func (h *packetHistory) ack(now time.Time) (uint32, uint64, uint16) {
	if h.largest == 0 {
		return 0, 0, 0
	}
	delay := min(now.Sub(h.at).Microseconds(), 65535)
	return h.largest, h.mask, uint16(max(0, delay))
}
