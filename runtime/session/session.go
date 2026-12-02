// Package session implements the RemoteView v1 transport over a paired datagram link.
package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

type Role uint8

const (
	Host Role = iota + 1
	Viewer
)

func (role Role) String() string {
	switch role {
	case Host:
		return "host"
	case Viewer:
		return "viewer"
	default:
		return "unknown"
	}
}

const (
	CapabilityVideo = 1 << iota
	CapabilityGamepad
	CapabilityAudio
	CapabilityNativeGamepad
	CapabilityKeyboardMouse
)

var (
	ErrBackpressure = errors.New("RemoteView transport queue is full")
	ErrClosed       = errors.New("RemoteView session closed")
	ErrNotReady     = errors.New("RemoteView session has not negotiated this operation")
	ErrExpired      = errors.New("media missed its send deadline")
)

type Options struct {
	Role                        Role
	Capabilities                uint16
	MaxWidth, MaxHeight, MaxFPS uint16
	MaxBitrate                  int64
	relay                       bool
}

func (o *Options) setDefaults() error {
	if o.Role != Host && o.Role != Viewer {
		return errors.New("session role must be host or viewer")
	}
	if o.Capabilities&^(CapabilityVideo|CapabilityGamepad|CapabilityNativeGamepad|CapabilityKeyboardMouse) != 0 {
		return errors.New("unsupported local capabilities")
	}
	if o.MaxWidth == 0 {
		o.MaxWidth = 3840
	}
	if o.MaxHeight == 0 {
		o.MaxHeight = 2160
	}
	if o.MaxFPS == 0 {
		o.MaxFPS = 120
	}
	if o.MaxBitrate < 0 {
		return errors.New("maximum bitrate cannot be negative")
	}
	if o.MaxBitrate == 0 {
		o.MaxBitrate = 12_000_000
	}
	return nil
}

func (o Options) relayOverhead() int {
	if o.relay {
		// Reserve space for a TURN indication, including an IPv6 peer address.
		return 48
	}
	return 0
}

type Format struct {
	Generation     uint32
	Width, Height  uint16
	FPSNum, FPSDen uint32
}

type Frame struct {
	Generation, Number uint32
	CapturedAt         time.Time
	CaptureUS          uint64
	IDR, Parameters    bool
	Data               []byte
}

type Snapshot struct {
	Number, EdgeWatermark        uint32
	Buttons                      uint16
	LeftX, LeftY, RightX, RightY int16
	LeftTrigger, RightTrigger    uint16
}

type Edge struct {
	Number uint32
	Button uint8
	Down   bool
}

type EventKind uint8

const (
	EventReady EventKind = iota + 1
	EventFormat
	EventFormatAck
	EventFrame
	EventSnapshot
	EventEdge
	EventRequestIDR
	EventNeutral
	EventNativeGamepad
	EventKMState
	EventKMEdge
	EventClosed
)

type Event struct {
	Kind         EventKind
	Capabilities uint16
	Format       Format
	Frame        Frame
	Snapshot     Snapshot
	Edge         Edge
	KM           KMState
	KMDelta      KMDelta
	KMEdge       KMEdge
	Generation   uint32
	Accepted     bool
	Data         []byte
}

type Stats struct {
	SmoothedRTT, RTTVariation                       time.Duration
	PacketsSent, PacketsReceived, DatagramBytesSent uint64
	DuplicatePackets, InvalidPackets, LostPackets   uint64
	FastRetries, TimerRetries, FrameExpirations     uint64
	FramesSent, FramesReceived, InputEvents         uint64
	InputAckRTT                                     time.Duration
	BitrateTarget, SendRate                         int64
	QueueDepth, InFlightBytes                       int
}

type Session struct {
	conn     net.Conn
	commands chan command
	events   chan Event
	done     chan struct{}
	mu       sync.RWMutex
	stats    Stats
	err      error
}

type command struct {
	event Event
	reply chan error
}

func startSession(ctx context.Context, conn net.Conn, options Options) *Session {
	s := &Session{conn: conn, commands: make(chan command, reliableWindow), events: make(chan Event, 128), done: make(chan struct{})}
	go s.run(ctx, options)
	return s
}

func (s *Session) Events() <-chan Event  { return s.events }
func (s *Session) Done() <-chan struct{} { return s.done }

func (s *Session) Err() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.err
}

func (s *Session) Stats() Stats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.stats
}

func (s *Session) SendFormat(format Format) error {
	return s.enqueue(Event{Kind: EventFormat, Format: format})
}

// SendFrame copies the frame into the paced send queue before returning.
func (s *Session) SendFrame(frame Frame) error {
	return s.enqueue(Event{Kind: EventFrame, Frame: frame})
}

func (s *Session) SendSnapshot(snapshot Snapshot) error {
	return s.enqueue(Event{Kind: EventSnapshot, Snapshot: snapshot})
}

func (s *Session) SendEdge(edge Edge) error {
	return s.enqueue(Event{Kind: EventEdge, Edge: edge})
}

func (s *Session) SendKMState(state KMState) error {
	return s.enqueue(Event{Kind: EventKMState, KM: state})
}

func (s *Session) SendKMEdge(edge KMEdge) error {
	return s.enqueue(Event{Kind: EventKMEdge, KMEdge: edge})
}

func (s *Session) RequestIDR(generation uint32) error {
	return s.enqueue(Event{Kind: EventRequestIDR, Generation: generation})
}

func (s *Session) SendNativeGamepad(record []byte) error {
	return s.enqueue(Event{Kind: EventNativeGamepad, Data: record})
}

// Close disables input, sends a best-effort ordered CLOSE and ends the association.
func (s *Session) Close() error {
	cmd := command{event: Event{Kind: EventClosed}, reply: make(chan error, 1)}
	select {
	case s.commands <- cmd:
	case <-s.done:
		return s.Err()
	}
	<-s.done
	return s.Err()
}

// Drain waits for video and reliable queues to settle. Deadline-expired frames are dropped.
func (s *Session) Drain(ctx context.Context) error {
	cmd := command{reply: make(chan error, 1)}
	select {
	case s.commands <- cmd:
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return ErrClosed
	}
	select {
	case err := <-cmd.reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return ErrClosed
	}
}

func (s *Session) enqueue(event Event) error {
	cmd := command{event: event, reply: make(chan error, 1)}
	select {
	case <-s.done:
		return ErrClosed
	case s.commands <- cmd:
	default:
		return ErrBackpressure
	}
	select {
	case err := <-cmd.reply:
		return err
	case <-s.done:
		return ErrClosed
	}
}

func (s *Session) run(ctx context.Context, options Options) {
	type inbound struct {
		record []byte
		err    error
	}
	rx := make(chan inbound, 64)
	go func() {
		for {
			var record [maxRecord + 1]byte
			n, err := s.conn.Read(record[:])
			select {
			case rx <- inbound{record: record[:n], err: err}:
			case <-s.done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	now := time.Now()
	state := newTransport(s, options, now)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	err := state.queueControl(controlHello, state.helloBytes(), now)
	for err == nil && !state.ended {
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case input := <-rx:
			switch {
			case input.err == nil:
				err = state.receive(input.record, time.Now())
			case errors.Is(input.err, io.EOF):
				state.ended = true
			default:
				err = fmt.Errorf("read DTLS record: %w", input.err)
			}
		case cmd := <-s.commands:
			state.command(cmd, time.Now())
		case <-ticker.C:
		}
		if err == nil && !state.ended {
			err = state.advance(time.Now())
		}
		s.mu.Lock()
		s.stats = state.stats
		s.mu.Unlock()
	}

	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
	state.neutralize()
	s.events <- Event{Kind: EventClosed}
	s.conn.Close()
	close(s.done)
	close(s.events)
}

func (s *Session) emit(event Event) bool {
	// Reserve room for final neutral and closed events.
	if len(s.events) >= cap(s.events)-2 {
		return false
	}
	s.events <- event
	return true
}
