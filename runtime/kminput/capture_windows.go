package kminput

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

// Capture opens a small control window. Click it, or press the chord, to grab the keyboard and mouse:
// while grabbed every key and mouse movement goes to the remote machine and not to this one. Ctrl+Alt+Shift+F12
// releases the grab. Mouse motion comes from Raw Input, keys from a low-level keyboard hook.

var (
	user32                 = syscall.NewLazyDLL("user32.dll")
	kernel32c              = syscall.NewLazyDLL("kernel32.dll")
	pRegisterClassEx       = user32.NewProc("RegisterClassExW")
	pCreateWindowEx        = user32.NewProc("CreateWindowExW")
	pDefWindowProc         = user32.NewProc("DefWindowProcW")
	pGetMessage            = user32.NewProc("GetMessageW")
	pTranslateMessage      = user32.NewProc("TranslateMessage")
	pDispatchMessage       = user32.NewProc("DispatchMessageW")
	pPostMessage           = user32.NewProc("PostMessageW")
	pPostQuitMessage       = user32.NewProc("PostQuitMessage")
	pSetWindowsHookEx      = user32.NewProc("SetWindowsHookExW")
	pUnhookWindowsHookEx   = user32.NewProc("UnhookWindowsHookEx")
	pCallNextHookEx        = user32.NewProc("CallNextHookEx")
	pRegisterRawInput      = user32.NewProc("RegisterRawInputDevices")
	pGetRawInputData       = user32.NewProc("GetRawInputData")
	pClipCursor            = user32.NewProc("ClipCursor")
	pShowCursor            = user32.NewProc("ShowCursor")
	pGetClientRect         = user32.NewProc("GetClientRect")
	pClientToScreen        = user32.NewProc("ClientToScreen")
	pSetWindowText         = user32.NewProc("SetWindowTextW")
	pShowWindow            = user32.NewProc("ShowWindow")
	pLoadCursor            = user32.NewProc("LoadCursorW")
	pGetAsyncKeyState      = user32.NewProc("GetAsyncKeyState")
	pDestroyWindow         = user32.NewProc("DestroyWindow")
	pGetModuleHandle       = kernel32c.NewProc("GetModuleHandleW")
	pSetForegroundWindow   = user32.NewProc("SetForegroundWindow")
	wmInput, wmClose       = uintptr(0x00FF), uintptr(0x0010)
	wmDestroy, wmKillFocus = uintptr(0x0002), uintptr(0x0008)
	wmLButtonDown          = uintptr(0x0201)
)

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

type kbdHook struct {
	VK, Scan, Flags, Time uint32
	Extra                 uintptr
}

type rawDevice struct {
	UsagePage, Usage uint16
	Flags            uint32
	Target           uintptr
}

type rect struct{ Left, Top, Right, Bottom int32 }

type rawMouse struct {
	Type, Size uint32
	Device     uintptr
	WParam     uintptr
	Flags      uint16
	_          uint16
	BtnFlags   uint16
	BtnData    uint16
	RawButtons uint32
	LastX      int32
	LastY      int32
	Extra      uint32
}

type capture struct {
	sender  *Sender
	hwnd    uintptr
	hook    uintptr
	mu      sync.Mutex
	grabbed bool
	passUp  map[uint32]bool // modifiers held at grab time, whose release must still reach this machine
}

var (
	active   *capture // the LL hook and window procedures are process-wide callbacks
	hookProc = syscall.NewCallback(lowLevelKeyboard)
	wndProc  = syscall.NewCallback(windowProc)
)

// Capture runs the control window until ctx ends or the window is closed.
func Capture(ctx context.Context, sender *Sender) error {
	result := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		result <- runWindow(ctx, sender)
	}()
	return <-result
}

func utf16(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }

func runWindow(ctx context.Context, sender *Sender) error {
	c := &capture{sender: sender, passUp: map[uint32]bool{}}
	active = c
	defer func() { active = nil }()
	instance, _, _ := pGetModuleHandle.Call(0)
	arrow, _, _ := pLoadCursor.Call(0, 32512)
	class := utf16("RemViewControl")
	wc := wndClassEx{Size: uint32(unsafe.Sizeof(wndClassEx{})), WndProc: wndProc, Instance: instance, Cursor: arrow,
		Background: 6 /* COLOR_WINDOW+1 */, ClassName: class}
	pRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc)))
	hwnd, _, err := pCreateWindowEx.Call(0x8, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(utf16("RemView control"))),
		0x10CF0000, // WS_VISIBLE|WS_OVERLAPPEDWINDOW (WS_EX_TOPMOST via 0x8)
		200, 200, 520, 300, 0, 0, instance, 0)
	if hwnd == 0 {
		return err
	}
	c.hwnd = hwnd
	c.title()
	dev := rawDevice{UsagePage: 1, Usage: 2, Flags: 0x100 /* RIDEV_INPUTSINK */, Target: hwnd}
	if r, _, err := pRegisterRawInput.Call(uintptr(unsafe.Pointer(&dev)), 1, unsafe.Sizeof(dev)); r == 0 {
		return errors.New("register raw mouse input: " + err.Error())
	}
	hook, _, err := pSetWindowsHookEx.Call(13, hookProc, instance, 0)
	if hook == 0 {
		return errors.New("install keyboard hook: " + err.Error())
	}
	c.hook = hook
	defer pUnhookWindowsHookEx.Call(hook)
	stop := make(chan struct{})
	go sender.Run(stop)
	defer close(stop)
	go func() {
		<-ctx.Done()
		pPostMessage.Call(hwnd, wmClose, 0, 0)
	}()
	var m msg
	for {
		r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
	c.setGrab(false)
	return ctx.Err()
}

func (c *capture) title() {
	t := "RemView control - click to grab input"
	if c.grabbed {
		t = "RemView control - INPUT GRABBED (Ctrl+Alt+Shift+F12 to release)"
	}
	pSetWindowText.Call(c.hwnd, uintptr(unsafe.Pointer(utf16(t))))
}

func down(vk uintptr) bool {
	r, _, _ := pGetAsyncKeyState.Call(vk)
	return r&0x8000 != 0
}

func (c *capture) setGrab(on bool) {
	c.mu.Lock()
	if c.grabbed == on {
		c.mu.Unlock()
		return
	}
	c.grabbed = on
	c.passUp = map[uint32]bool{}
	if on {
		// Modifiers physically down now (the grab chord) were never sent, so their release stays local.
		for _, vk := range []uint32{0xA0, 0xA1, 0xA2, 0xA3, 0xA4, 0xA5, 0x5B, 0x5C} {
			if down(uintptr(vk)) {
				c.passUp[vk] = true
			}
		}
	}
	c.mu.Unlock()
	if on {
		var r rect
		pGetClientRect.Call(c.hwnd, uintptr(unsafe.Pointer(&r)))
		pt := [2]int32{r.Left, r.Top}
		pClientToScreen.Call(c.hwnd, uintptr(unsafe.Pointer(&pt)))
		clip := rect{pt[0], pt[1], pt[0] + r.Right, pt[1] + r.Bottom}
		pClipCursor.Call(uintptr(unsafe.Pointer(&clip)))
		pShowCursor.Call(0)
	} else {
		pClipCursor.Call(0)
		pShowCursor.Call(1)
		c.sender.ReleaseAll()
	}
	c.title()
}

func windowProc(hwnd, message, wParam, lParam uintptr) uintptr {
	c := active
	if c != nil {
		switch message {
		case wmInput:
			c.rawInput(lParam)
		case wmLButtonDown:
			if !c.isGrabbed() {
				c.setGrab(true)
				pSetForegroundWindow.Call(hwnd)
			}
		case wmKillFocus:
			// Losing focus keeps the grab; the chord is the only release. Nothing to do.
		case wmClose:
			pDestroyWindow.Call(hwnd)
			return 0
		case wmDestroy:
			pPostQuitMessage.Call(0)
			return 0
		}
	}
	r, _, _ := pDefWindowProc.Call(hwnd, message, wParam, lParam)
	return r
}

func (c *capture) isGrabbed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.grabbed
}

func (c *capture) rawInput(handle uintptr) {
	var m rawMouse
	size := uint32(unsafe.Sizeof(m))
	r, _, _ := pGetRawInputData.Call(handle, 0x10000003, uintptr(unsafe.Pointer(&m)), uintptr(unsafe.Pointer(&size)), 24)
	if int32(r) <= 0 || m.Type != 0 || !c.isGrabbed() {
		return
	}
	if m.Flags&1 == 0 && (m.LastX != 0 || m.LastY != 0) {
		c.sender.Move(m.LastX, m.LastY)
	}
	pairs := [...]struct {
		bit   uint16
		index uint8
		down  bool
	}{{0x1, 0, true}, {0x2, 0, false}, {0x4, 1, true}, {0x8, 1, false}, {0x10, 2, true}, {0x20, 2, false},
		{0x40, 3, true}, {0x80, 3, false}, {0x100, 4, true}, {0x200, 4, false}}
	for _, p := range pairs {
		if m.BtnFlags&p.bit != 0 {
			c.sender.Button(p.index, p.down)
		}
	}
	if m.BtnFlags&0x400 != 0 {
		c.sender.Scroll(int32(int16(m.BtnData)), 0)
	}
	if m.BtnFlags&0x800 != 0 {
		c.sender.Scroll(0, int32(int16(m.BtnData)))
	}
}

func lowLevelKeyboard(code int, wParam, lParam uintptr) uintptr {
	c := active
	if code < 0 || c == nil {
		r, _, _ := pCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
		return r
	}
	k := (*kbdHook)(*(*unsafe.Pointer)(unsafe.Pointer(&lParam)))
	up := k.Flags&0x80 != 0
	if k.Flags&0x10 != 0 { // injected input is never ours to forward
		r, _, _ := pCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
		return r
	}
	// Grab chord: Ctrl+Alt+Shift+F12 toggles.
	if !up && k.VK == 0x7B && down(0x11) && down(0x12) && down(0x10) {
		c.setGrab(!c.isGrabbed())
		return 1
	}
	if !c.isGrabbed() {
		r, _, _ := pCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
		return r
	}
	if up {
		c.mu.Lock()
		pass := c.passUp[k.VK]
		delete(c.passUp, k.VK)
		c.mu.Unlock()
		if pass {
			r, _, _ := pCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
			return r
		}
	}
	if usage := hidUsage(k.VK, k.Scan, k.Flags&1 != 0); usage != 0 {
		c.sender.Key(usage, !up)
	}
	return 1
}

// hidUsage maps a Windows scan code (and extended flag) to a HID keyboard usage, or zero if unmapped.
func hidUsage(vk, scan uint32, extended bool) uint8 {
	if vk == 0x13 { // Pause sends a multi-byte scan code
		return 0x48
	}
	if extended {
		if u, ok := extendedUsage[scan]; ok {
			return u
		}
		return 0
	}
	if scan < uint32(len(baseUsage)) {
		return baseUsage[scan]
	}
	return 0
}

var baseUsage = [...]uint8{
	0x00, 0x29, 0x1E, 0x1F, 0x20, 0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27, 0x2D, 0x2E, 0x2A, 0x2B, // 00-0F
	0x14, 0x1A, 0x08, 0x15, 0x17, 0x1C, 0x18, 0x0C, 0x12, 0x13, 0x2F, 0x30, 0x28, 0xE0, 0x04, 0x16, // 10-1F
	0x07, 0x09, 0x0A, 0x0B, 0x0D, 0x0E, 0x0F, 0x33, 0x34, 0x35, 0xE1, 0x31, 0x1D, 0x1B, 0x06, 0x19, // 20-2F
	0x05, 0x11, 0x10, 0x36, 0x37, 0x38, 0xE5, 0x55, 0xE2, 0x2C, 0x39, 0x3A, 0x3B, 0x3C, 0x3D, 0x3E, // 30-3F
	0x3F, 0x40, 0x41, 0x42, 0x43, 0x53, 0x47, 0x5F, 0x60, 0x61, 0x56, 0x5C, 0x5D, 0x5E, 0x57, 0x59, // 40-4F
	0x5A, 0x5B, 0x62, 0x63, 0x00, 0x00, 0x64, 0x44, 0x45, // 50-58
}

var extendedUsage = map[uint32]uint8{
	0x1C: 0x58, 0x1D: 0xE4, 0x35: 0x54, 0x37: 0x46, 0x38: 0xE6, 0x47: 0x4A, 0x48: 0x52, 0x49: 0x4B, 0x4B: 0x50,
	0x4D: 0x4F, 0x4F: 0x4D, 0x50: 0x51, 0x51: 0x4E, 0x52: 0x49, 0x53: 0x4C, 0x5B: 0xE3, 0x5C: 0xE7, 0x5D: 0x65,
}
