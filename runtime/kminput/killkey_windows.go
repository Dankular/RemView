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

var pMessageBox = user32.NewProc("MessageBoxW")

// Consent asks the person at the host whether to allow remote control from who. It returns false on No.
// The dialog is topmost and, when the host is unattended, stays open until someone answers; the caller
// treats an unanswered dialog as denial by giving the session no input until it returns true.
func Consent(who string) bool {
	const yesNo, iconWarning, topmost, setForeground, idYes = 0x4, 0x30, 0x40000, 0x10000, 6
	text, _ := syscall.UTF16PtrFromString("Allow " + who + " to control this computer's keyboard and mouse?")
	title, _ := syscall.UTF16PtrFromString("RemView remote control request")
	r, _, _ := pMessageBox.Call(0, uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)), yesNo|iconWarning|topmost|setForeground)
	return r == idYes
}

var (
	pFindWindow = user32.NewProc("FindWindowW")
)

// CloseConsent dismisses any consent dialogs this process left open, so one session's unanswered request
// is not mistaken for the next session's. Answering a closed dialog counts as refusal.
func CloseConsent() {
	title, _ := syscall.UTF16PtrFromString("RemView remote control request")
	for {
		h, _, _ := pFindWindow.Call(0, uintptr(unsafe.Pointer(title)))
		if h == 0 {
			return
		}
		pPostMessage.Call(h, 0x0111, 7, 0) // WM_COMMAND IDNO: a Yes/No box ignores WM_CLOSE
		time.Sleep(20 * time.Millisecond)
	}
}
