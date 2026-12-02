package kminput

import (
	"sync"
	"time"

	"github.com/Dankular/RemView/runtime/session"
)

// Link is the part of a viewer session the Sender needs.
type Link interface {
	SendKMState(session.KMState) error
	SendKMEdge(session.KMEdge) error
}

// Sender turns captured keys, buttons and motion into session packets. It keeps the real held state so a
// dropped edge heals through the next state packet. All methods are safe for concurrent use.
type Sender struct {
	link Link

	mu    sync.Mutex
	state session.KMState
	dirty bool
	edges uint32
	held  map[uint16]bool // kind<<8|code
}

func NewSender(link Link) *Sender {
	return &Sender{link: link, held: map[uint16]bool{}}
}

func (s *Sender) edge(kind, code uint8, down bool) {
	id := uint16(kind)<<8 | uint16(code)
	if s.held[id] == down {
		return // key auto-repeat or a duplicate transition
	}
	if down {
		s.held[id] = true
	} else {
		delete(s.held, id)
	}
	switch {
	case kind == session.KMButton:
		setBit(&s.state.Buttons, code, down)
	case code >= 0xE0:
		setBit(&s.state.Modifiers, code-0xE0, down)
	default:
		setBit(&s.state.Keys[code/8], code%8, down)
	}
	if s.link.SendKMEdge(session.KMEdge{Kind: kind, Code: code, Down: down}) == nil {
		s.edges++
	}
	s.dirty = true
}

// Key records a keyboard transition by HID usage.
func (s *Sender) Key(usage uint8, down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.edge(session.KMKey, usage, down)
}

// Button records a mouse button transition (0 left, 1 right, 2 middle, 3 back, 4 forward).
func (s *Sender) Button(index uint8, down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.edge(session.KMButton, index, down)
}

// Move adds relative pointer motion in pixels.
func (s *Sender) Move(dx, dy int32) {
	s.mu.Lock()
	s.state.X += dx
	s.state.Y += dy
	s.dirty = true
	s.mu.Unlock()
}

// Scroll adds wheel and pan motion, 120 units per notch.
func (s *Sender) Scroll(wheel, pan int32) {
	s.mu.Lock()
	s.state.Wheel += wheel
	s.state.Pan += pan
	s.dirty = true
	s.mu.Unlock()
}

// Flush sends the current state if anything changed since the last flush.
func (s *Sender) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dirty {
		return
	}
	out := s.state
	out.EdgeWatermark = s.edges
	if s.link.SendKMState(out) == nil {
		s.dirty = false
	}
}

// ReleaseAll lifts every held key and button on the remote machine.
func (s *Sender) ReleaseAll() {
	s.mu.Lock()
	var ids []uint16
	for id := range s.held {
		ids = append(ids, id)
	}
	for _, id := range ids {
		s.edge(uint8(id>>8), uint8(id), false)
	}
	s.mu.Unlock()
	s.Flush()
}

// Run flushes motion every 8 ms until stop is closed.
func (s *Sender) Run(stop <-chan struct{}) {
	t := time.NewTicker(8 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			s.Flush()
		}
	}
}
