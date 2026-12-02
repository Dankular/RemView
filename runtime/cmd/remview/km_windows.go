package main

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"

	"github.com/Dankular/RemView/runtime/kminput"
	"github.com/Dankular/RemView/runtime/session"
)

func newKMHook(role session.Role, selftest, consent bool) (kmHook, func(), error) {
	if role == session.Host {
		driver, err := kminput.OpenDriver()
		if err != nil {
			return nil, nil, err
		}
		var allowed atomic.Bool
		allowed.Store(!consent)
		sink := kminput.NewSink(kminput.Gate{Injector: driver, Open: allowed.Load})
		attached := false
		killCtx, stopKill := context.WithCancel(context.Background())
		return func(_ context.Context, peer *session.Session, ev session.Event) error {
				if !attached && ev.Kind == session.EventReady && ev.Capabilities&session.CapabilityKeyboardMouse != 0 {
					attached = true
					kminput.Beep()
					if consent {
						go func() {
							if kminput.Consent("a remote viewer") {
								allowed.Store(true)
							} else {
								fmt.Fprintln(os.Stderr, "remote control refused at this machine")
								_ = peer.Close()
							}
						}()
					}
					fmt.Fprintln(os.Stderr, "REMOTE CONTROL ACTIVE: a viewer can use this keyboard and mouse; press Ctrl+Alt+Shift+F11 to end it")
					err := kminput.KillHotkey(killCtx, func() {
						fmt.Fprintln(os.Stderr, "remote control ended from this machine")
						_ = sink.ReleaseAll()
						_ = peer.Close()
					})
					if err != nil {
						fmt.Fprintln(os.Stderr, "kill hotkey unavailable:", err)
					}
				}
				return sink.Handle(ev)
			}, func() {
				stopKill()
				kminput.CloseConsent()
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
