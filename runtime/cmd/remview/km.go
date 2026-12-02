package main

import (
	"context"

	"github.com/Dankular/RemView/runtime/session"
)

// kmHook sees every session event on the host (to inject input) or the viewer (to start capture).
type kmHook func(ctx context.Context, peer *session.Session, ev session.Event) error
