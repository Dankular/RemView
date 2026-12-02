package kminput

import (
	"context"
	"time"
)

// SelfTest drives a scripted sequence through the sender for qualification without a person at the keyboard:
// a rightward mouse sweep, then the A key and left shift held for three seconds, then a left click.
func SelfTest(ctx context.Context, s *Sender) {
	stop := make(chan struct{})
	defer close(stop)
	go s.Run(stop)
	wait := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	if !wait(500 * time.Millisecond) {
		return
	}
	for i := 0; i < 20; i++ { // 20 steps of 10 px, 400 px in total including a downward 100 px
		s.Move(20, 5)
		if !wait(20 * time.Millisecond) {
			return
		}
	}
	s.Key(0xE1, true) // left shift
	s.Key(0x04, true) // a
	if !wait(3 * time.Second) {
		return
	}
	s.Key(0x04, false)
	s.Key(0xE1, false)
	s.Button(0, true)
	if !wait(150 * time.Millisecond) {
		return
	}
	s.Button(0, false)
	s.Scroll(240, 0)
	wait(500 * time.Millisecond)
	s.Flush()
}
