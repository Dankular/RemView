package main

import (
	"context"
	"errors"

	"github.com/Dankular/RemView/runtime/session"
)

type normalizedInput struct {
	start   func(context.Context, *session.Session) error
	apply   func(session.Event) error
	stop    func()
	results chan error
}

func (p *normalizedInput) close() {
	if p != nil && p.stop != nil {
		p.stop()
	}
}

func (p *normalizedInput) errors() <-chan error {
	if p == nil {
		return nil
	}
	return p.results
}

func (p *normalizedInput) event(ctx context.Context, peer *session.Session, ev session.Event) error {
	if p == nil {
		return nil
	}
	switch ev.Kind {
	case session.EventReady:
		if ev.Capabilities&session.CapabilityGamepad == 0 {
			return errors.New("peer did not negotiate normalized controller input")
		}
		return p.start(ctx, peer)
	case session.EventNeutral:
		err := p.apply(ev)
		p.close()
		return err
	case session.EventSnapshot, session.EventEdge:
		return p.apply(ev)
	default:
		return nil
	}
}
