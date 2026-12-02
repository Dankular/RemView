package kminput

import (
	"context"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

var (
	pRegisterHotKey   = user32.NewProc("RegisterHotKey")
	pUnregisterHotKey = user32.NewProc("UnregisterHotKey")
	pPeekMessage      = user32.NewProc("PeekMessageW")
	pMessageBeep      = user32.NewProc("MessageBeep")
)

// Beep sounds the system notification tone, the host's audible cue that a controller has attached.
func Beep() { pMessageBeep.Call(0x40) }

// KillHotkey registers Ctrl+Alt+Shift+F11 on the host and calls kill when it is pressed, so the person at
// the host can end remote control at any time. It returns when ctx ends.
func KillHotkey(ctx context.Context, kill func()) error {
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		const modAlt, modControl, modShift, modNoRepeat, vkF11, wmHotkey = 1, 2, 4, 0x4000, 0x7A, 0x0312
		if r, _, err := pRegisterHotKey.Call(0, 1, modAlt|modControl|modShift|modNoRepeat, vkF11); r == 0 {
			done <- err
			return
		}
		defer pUnregisterHotKey.Call(0, 1)
		done <- nil
		var m struct {
			hwnd    uintptr
			message uint32
			wParam  uintptr
			lParam  uintptr
			time    uint32
			x, y    int32
		}
		for ctx.Err() == nil {
			r, _, _ := pPeekMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1)
			if r != 0 && m.message == wmHotkey {
				kill()
				return
			}
			if r == 0 {
				select {
				case <-ctx.Done():
				case <-time.After(50 * time.Millisecond):
				}
			}
		}
	}()
	err := <-done
	if err == syscall.Errno(0) {
		err = nil
	}
	return err
}
