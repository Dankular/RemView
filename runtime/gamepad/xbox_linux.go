package gamepad

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"syscall"
)

const (
	xboxDeviceName = "RemView Xbox-compatible Controller"
	inputEventSize = 8 + strconv.IntSize/4 // Two longs followed by type, code, and value.

	evKey = 0x01
	evAbs = 0x03
)

var xboxButtons = [...]uint16{
	0x130, 0x131, 0x133, 0x134, // A, B, X, Y.
	0x136, 0x137, // Left and right bumpers.
	0x13a, 0x13b, 0x13c, // Back, Start, Guide.
	0x13d, 0x13e, // Left and right stick clicks.
}

var xboxAxes = [...]struct {
	code     uint16
	min, max int32
}{
	{0x00, -32768, 32767}, // ABS_X.
	{0x01, -32768, 32767}, // ABS_Y.
	{0x03, -32768, 32767}, // ABS_RX.
	{0x04, -32768, 32767}, // ABS_RY.
	{0x02, 0, 65535},      // ABS_Z, left trigger.
	{0x05, 0, 65535},      // ABS_RZ, right trigger.
	{0x10, -1, 1},         // ABS_HAT0X.
	{0x11, -1, 1},         // ABS_HAT0Y.
}

// XboxUInput injects normalized state as an Xbox-compatible Linux evdev
// controller. It exposes input through uinput without force-feedback effects.
type XboxUInput struct {
	file    deviceFile
	mu      sync.Mutex
	current NormalizedState
	closed  bool
}

// OpenXboxUInput creates a virtual Xbox-compatible controller on /dev/uinput.
func OpenXboxUInput(path string) (*XboxUInput, error) {
	file, err := openDevice(path)
	if err != nil {
		return nil, err
	}
	if err := configureXboxUInput(file.file); err != nil {
		file.Close()
		return nil, fmt.Errorf("creating normalized Xbox controller: %w", err)
	}
	return &XboxUInput{file: file}, nil
}

func configureXboxUInput(file *os.File) error {
	for _, kind := range []uintptr{evKey, evAbs} {
		if err := uinputSetBit(file, 100, kind); err != nil {
			return fmt.Errorf("UI_SET_EVBIT %d: %w", kind, err)
		}
	}
	for _, button := range xboxButtons {
		if err := uinputSetBit(file, 101, uintptr(button)); err != nil {
			return fmt.Errorf("UI_SET_KEYBIT %d: %w", button, err)
		}
	}
	for _, axis := range xboxAxes {
		var abs [28]byte
		binary.NativeEndian.PutUint16(abs[:2], axis.code)
		binary.NativeEndian.PutUint32(abs[8:12], uint32(axis.min))
		binary.NativeEndian.PutUint32(abs[12:16], uint32(axis.max))
		if _, err := ioctl(file, ioctlRequest('U', iocWrite, 4, uintptr(len(abs))), abs[:]); err != nil {
			return fmt.Errorf("UI_ABS_SETUP %d: %w", axis.code, err)
		}
	}
	var setup [92]byte
	binary.NativeEndian.PutUint16(setup[0:2], linuxBusUSB)
	binary.NativeEndian.PutUint16(setup[2:4], 0x045e) // Microsoft.
	binary.NativeEndian.PutUint16(setup[4:6], 0x0b12) // Xbox Series controller.
	binary.NativeEndian.PutUint16(setup[6:8], 1)
	copy(setup[8:88], xboxDeviceName)
	if _, err := ioctl(file, ioctlRequest('U', iocWrite, 3, uintptr(len(setup))), setup[:]); err != nil {
		return fmt.Errorf("UI_DEV_SETUP: %w", err)
	}
	if _, err := ioctl(file, ioctlRequest('U', 0, 1, 0), nil); err != nil {
		return fmt.Errorf("UI_DEV_CREATE: %w", err)
	}
	return nil
}

func uinputSetBit(file *os.File, command, bit uintptr) error {
	raw, err := file.SyscallConn()
	if err != nil {
		return err
	}
	request := ioctlRequest('U', iocWrite, command, 4)
	var errno syscall.Errno
	if err := raw.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, request, bit)
	}); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

// Apply emits one evdev frame for the changes in a normalized snapshot.
func (x *XboxUInput) Apply(state NormalizedState) error {
	if state.Buttons&0x8000 != 0 {
		return errors.New("normalized gamepad button bit 15 is reserved")
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.apply(state)
}

// SetButton applies one ordered button edge without changing the analog state.
func (x *XboxUInput) SetButton(button uint8, down bool) error {
	if button >= 15 {
		return fmt.Errorf("invalid normalized gamepad button %d", button)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	state := x.current
	mask := uint16(1) << button
	if down {
		state.Buttons |= mask
	} else {
		state.Buttons &^= mask
	}
	return x.apply(state)
}

// Close releases held input and removes the virtual controller.
func (x *XboxUInput) Close() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed {
		return nil
	}
	neutralErr := x.apply(NormalizedState{})
	x.closed = true
	return errors.Join(neutralErr, x.file.Close())
}

func (x *XboxUInput) apply(state NormalizedState) error {
	if x.closed {
		return os.ErrClosed
	}
	events := xboxEvents(x.current, state)
	if len(events) == 0 {
		x.current = state
		return nil
	}
	data := make([]byte, len(events)*inputEventSize)
	for i, event := range events {
		// Timestamps are assigned by the kernel.
		pos := (i+1)*inputEventSize - 8
		binary.NativeEndian.PutUint16(data[pos:], event.kind)
		binary.NativeEndian.PutUint16(data[pos+2:], event.code)
		binary.NativeEndian.PutUint32(data[pos+4:], uint32(event.value))
	}
	if err := x.file.writePacket(data); err != nil {
		return fmt.Errorf("writing normalized gamepad: %w", err)
	}
	x.current = state
	return nil
}

type inputEvent struct {
	kind, code uint16
	value      int32
}

func xboxEvents(previous, current NormalizedState) []inputEvent {
	var events []inputEvent
	changed := previous.Buttons ^ current.Buttons
	for index, code := range xboxButtons {
		mask := uint16(1) << index
		if changed&mask != 0 {
			events = append(events, inputEvent{evKey, code, buttonValue(current.Buttons, uint(index))})
		}
	}
	oldAxes, newAxes := axisValues(previous), axisValues(current)
	for index, axis := range xboxAxes {
		if newAxes[index] != oldAxes[index] {
			events = append(events, inputEvent{evAbs, axis.code, newAxes[index]})
		}
	}
	if len(events) > 0 {
		events = append(events, inputEvent{}) // EV_SYN / SYN_REPORT.
	}
	return events
}

func axisValues(s NormalizedState) [len(xboxAxes)]int32 {
	return [len(xboxAxes)]int32{
		int32(s.LeftX), xboxY(s.LeftY),
		int32(s.RightX), xboxY(s.RightY),
		int32(s.LeftTrigger), int32(s.RightTrigger),
		buttonValue(s.Buttons, 14) - buttonValue(s.Buttons, 13),
		buttonValue(s.Buttons, 12) - buttonValue(s.Buttons, 11),
	}
}

func xboxY(value int16) int32 {
	y := int32(value)
	if y > 0 {
		return -(y*32768 + 16383) / 32767
	}
	return (-y*32767 + 16384) / 32768
}

func buttonValue(buttons uint16, index uint) int32 {
	return int32(buttons>>index) & 1
}
