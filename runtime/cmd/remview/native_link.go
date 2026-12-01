package main

import (
	"bytes"
	"context"
	"io"
	"sync"
)

// nativeLink presents ordered native-control chunks as the gamepad bridge's
// byte stream. Overload closes the attachment before a later report can
// accidentally complete a partially received record.
type nativeLink struct {
	ctx       context.Context
	cancel    context.CancelFunc
	incoming  chan []byte
	ready     chan struct{}
	maxChunk  int
	send      func([]byte) error
	writeMu   sync.Mutex
	readMu    sync.Mutex
	remainder []byte
}

func newNativeLink(ctx context.Context, maxChunk int, send func([]byte) error) *nativeLink {
	ctx, cancel := context.WithCancel(ctx)
	return &nativeLink{
		ctx: ctx, cancel: cancel, incoming: make(chan []byte, 64),
		maxChunk: maxChunk, send: send, ready: make(chan struct{}),
	}
}

func (l *nativeLink) deliver(chunk []byte) bool {
	if l.ctx.Err() != nil {
		return false
	}
	if len(chunk) == 0 || len(chunk) > l.maxChunk {
		l.cancel()
		return false
	}
	select {
	case l.incoming <- bytes.Clone(chunk):
		return true
	default:
		l.cancel()
		return false
	}
}

func (l *nativeLink) Read(p []byte) (int, error) {
	l.readMu.Lock()
	defer l.readMu.Unlock()
	if len(p) == 0 {
		return 0, nil
	}
	if l.ctx.Err() != nil {
		return 0, io.ErrClosedPipe
	}
	if len(l.remainder) == 0 {
		select {
		case <-l.ctx.Done():
			return 0, io.ErrClosedPipe
		case l.remainder = <-l.incoming:
			if l.ctx.Err() != nil {
				return 0, io.ErrClosedPipe
			}
		}
	}
	n := copy(p, l.remainder)
	l.remainder = l.remainder[n:]
	return n, nil
}

func (l *nativeLink) Write(p []byte) (int, error) {
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	if l.maxChunk <= 0 || l.send == nil {
		return 0, io.ErrClosedPipe
	}
	written := 0
	for len(p) > 0 {
		if l.ctx.Err() != nil {
			return written, io.ErrClosedPipe
		}
		n := min(len(p), l.maxChunk)
		if err := l.send(p[:n]); err != nil {
			l.cancel()
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

func (l *nativeLink) Close() error {
	l.cancel()
	return nil
}
