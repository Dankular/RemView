package main

import (
	"context"
	"errors"
	"time"

	"github.com/Dankular/RemView/runtime/gamepad"
	"github.com/Dankular/RemView/runtime/session"
)

func prepareNormalized(cfg config) (*normalizedInput, error) {
	if cfg.normalizedPath == "" {
		return nil, nil
	}
	pad := &normalizedInput{results: make(chan error, 1)}
	if cfg.role == session.Viewer {
		pad.apply = func(session.Event) error { return nil }
		pad.start = func(ctx context.Context, peer *session.Session) error {
			device, err := gamepad.OpenEvdev(cfg.normalizedPath)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithCancel(ctx)
			pad.stop = func() {
				cancel()
				_ = device.Close()
			}
			go func() {
				if err := sendEvdev(ctx, peer, device); err != nil && ctx.Err() == nil {
					pad.results <- err
				}
			}()
			return nil
		}
		return pad, nil
	}
	var device *gamepad.XboxUInput
	pad.start = func(context.Context, *session.Session) (err error) {
		device, err = gamepad.OpenXboxUInput(cfg.normalizedPath)
		return err
	}
	pad.apply = func(ev session.Event) error {
		if device == nil {
			return errors.New("normalized input has no virtual controller")
		}
		switch ev.Kind {
		case session.EventEdge:
			return device.SetButton(ev.Edge.Button, ev.Edge.Down)
		case session.EventSnapshot:
			s := ev.Snapshot
			return device.Apply(gamepad.NormalizedState{
				Buttons: s.Buttons, LeftX: s.LeftX, LeftY: s.LeftY, RightX: s.RightX,
				RightY: s.RightY, LeftTrigger: s.LeftTrigger, RightTrigger: s.RightTrigger,
			})
		case session.EventNeutral:
			return device.Apply(gamepad.NormalizedState{})
		}
		return nil
	}
	pad.stop = func() {
		if device != nil {
			_ = device.Close()
			device = nil
		}
	}
	return pad, nil
}

func sendEvdev(ctx context.Context, peer *session.Session, device gamepad.NormalizedReader) error {
	var edgeNo uint32
	sendState := func(s gamepad.NormalizedState) error {
		return sendInputWithDeadline(ctx, func() error {
			return peer.SendSnapshot(session.Snapshot{
				EdgeWatermark: edgeNo, Buttons: s.Buttons,
				LeftX: s.LeftX, LeftY: s.LeftY, RightX: s.RightX, RightY: s.RightY,
				LeftTrigger: s.LeftTrigger, RightTrigger: s.RightTrigger,
			})
		})
	}
	if err := sendState(device.InitialState()); err != nil {
		return err
	}
	for {
		frame, err := device.ReadFrame()
		if err != nil {
			return err
		}
		for _, edge := range frame.Edges {
			if err := sendInputWithDeadline(ctx, func() error {
				return peer.SendEdge(session.Edge{Number: edgeNo + 1, Button: edge.Button, Down: edge.Down})
			}); err != nil {
				return err
			}
			edgeNo++
		}
		if err := sendState(frame.State); err != nil {
			return err
		}
	}
}

func sendInputWithDeadline(ctx context.Context, send func() error) error {
	until := time.NewTimer(250 * time.Millisecond)
	defer until.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := send()
		if !errors.Is(err, session.ErrBackpressure) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-until.C:
			return errors.New("controller input exceeded its delivery deadline")
		case <-tick.C:
		}
	}
}
