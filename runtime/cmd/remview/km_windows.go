package main

import (
	"context"
	"fmt"
	"os"

	"github.com/Dankular/RemView/runtime/kminput"
	"github.com/Dankular/RemView/runtime/session"
)

func newKMHook(role session.Role, selftest bool) (kmHook, func(), error) {
	if role == session.Host {
		driver, err := kminput.OpenDriver()
		if err != nil {
			return nil, nil, err
		}
		sink := kminput.NewSink(driver)
		return func(_ context.Context, _ *session.Session, ev session.Event) error {
				return sink.Handle(ev)
			}, func() {
				_ = sink.ReleaseAll()
				_ = driver.Close()
			}, nil
	}
	started := false
	return func(ctx context.Context, peer *session.Session, ev session.Event) error {
		if ev.Kind != session.EventReady || started || ev.Capabilities&session.CapabilityKeyboardMouse == 0 {
			return nil
		}
		started = true
		sender := kminput.NewSender(peer)
		go func() {
			if selftest {
				kminput.SelfTest(ctx, sender)
			} else if err := kminput.Capture(ctx, sender); err != nil && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "input capture ended:", err)
			}
			_ = peer.Close()
		}()
		return nil
	}, func() {}, nil
}
