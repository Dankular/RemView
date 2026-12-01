package gamepad

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

// ErrEvdevOverrun indicates that evdev discarded ordered input events.
var ErrEvdevOverrun = errors.New("evdev dropped controller input events")

type evdevAxis struct {
	min, max int32
	present  bool
}

type evdevReader struct {
	deviceFile
	axes    [len(xboxAxes)]evdevAxis
	dpad    [4]uint16
	initial NormalizedState
	state   NormalizedState
	buffer  [64 * inputEventSize]byte
	offset  int
	end     int
}

// OpenEvdev opens a selected Linux event node with Xbox-style stick and
// trigger axes and returns its initial state and ordered input frames.
func OpenEvdev(path string) (NormalizedReader, error) {
	file, err := openDeviceWithAccess(path, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	reader := &evdevReader{deviceFile: file}
	if err := reader.configure(); err != nil {
		file.Close()
		return nil, fmt.Errorf("probing controller %s: %w", path, err)
	}
	return reader, nil
}

func (r *evdevReader) InitialState() NormalizedState { return r.initial }

func (r *evdevReader) configure() error {
	var supports [96]byte
	if _, err := ioctl(r.file, ioctlRequest('E', iocRead, 0x20+evKey, uintptr(len(supports))), supports[:]); err != nil {
		return fmt.Errorf("EVIOCGBIT: %w", err)
	}
	if !evdevBit(supports[:], xboxButtons[0]) {
		return errors.New("selected evdev node lacks a gamepad south button")
	}
	// Xpad and HID devices can represent the D-pad as hats, BTN_DPAD codes,
	// or four BTN_TRIGGER_HAPPY keys.
	standard := [4]uint16{0x220, 0x221, 0x222, 0x223} // Up, down, left, right.
	happy := [4]uint16{0x2c2, 0x2c3, 0x2c0, 0x2c1}
	for i, code := range standard {
		if evdevBit(supports[:], code) {
			r.dpad[i] = code
		} else if evdevBit(supports[:], happy[i]) {
			r.dpad[i] = happy[i]
		}
	}
	var axisBits [8]byte
	if _, err := ioctl(r.file, ioctlRequest('E', iocRead, 0x20+evAbs, uintptr(len(axisBits))), axisBits[:]); err != nil {
		return fmt.Errorf("EVIOCGBIT axes: %w", err)
	}
	for i, axis := range xboxAxes {
		if !evdevBit(axisBits[:], axis.code) {
			if i >= 6 { // D-pad hats are optional.
				continue
			}
			return fmt.Errorf("selected evdev node lacks stick or trigger axis %d", axis.code)
		}
		var abs [24]byte
		if _, err := ioctl(r.file, ioctlRequest('E', iocRead, 0x40+uintptr(axis.code), uintptr(len(abs))), abs[:]); err != nil {
			return fmt.Errorf("EVIOCGABS %d: %w", axis.code, err)
		}
		a := evdevAxis{
			min:     int32(binary.NativeEndian.Uint32(abs[4:8])),
			max:     int32(binary.NativeEndian.Uint32(abs[8:12])),
			present: true,
		}
		if a.min >= a.max {
			return fmt.Errorf("invalid calibration on evdev axis %d", axis.code)
		}
		r.axes[i] = a
		value := int32(binary.NativeEndian.Uint32(abs[0:4]))
		r.applyAxis(i, value, nil)
	}

	var held [96]byte
	if _, err := ioctl(r.file, ioctlRequest('E', iocRead, 0x18, uintptr(len(held))), held[:]); err != nil {
		return fmt.Errorf("EVIOCGKEY: %w", err)
	}
	for _, key := range xboxButtons {
		r.applyKey(key, evdevBit(held[:], key), nil)
	}
	for _, key := range r.dpad {
		r.applyKey(key, evdevBit(held[:], key), nil)
	}
	r.initial = r.state
	return nil
}

func evdevBit(bits []byte, code uint16) bool {
	return int(code/8) < len(bits) && bits[code/8]&(1<<(code%8)) != 0
}

func (r *evdevReader) ReadFrame() (NormalizedFrame, error) {
	var edges []NormalizedEdge
	for {
		if r.offset == r.end {
			n, err := r.file.Read(r.buffer[:])
			if err != nil {
				return NormalizedFrame{}, err
			}
			if n == 0 || n%inputEventSize != 0 {
				return NormalizedFrame{}, io.ErrUnexpectedEOF
			}
			r.offset, r.end = 0, n
		}
		pos := r.offset + inputEventSize - 8
		r.offset += inputEventSize
		kind := binary.NativeEndian.Uint16(r.buffer[pos:])
		code := binary.NativeEndian.Uint16(r.buffer[pos+2:])
		value := int32(binary.NativeEndian.Uint32(r.buffer[pos+4:]))
		switch kind {
		case 0: // EV_SYN.
			switch code {
			case 0: // SYN_REPORT.
				return NormalizedFrame{State: r.state, Edges: edges}, nil
			case 3: // SYN_DROPPED.
				return NormalizedFrame{}, ErrEvdevOverrun
			}
		case evKey:
			if value != 2 { // Ignore autorepeat.
				r.applyKey(code, value == 1, &edges)
			}
		case evAbs:
			for i, axis := range xboxAxes {
				if axis.code == code {
					r.applyAxis(i, value, &edges)
					break
				}
			}
		}
		if len(edges) > 64 {
			return NormalizedFrame{}, ErrEvdevOverrun
		}
	}
}

func (r *evdevReader) applyKey(code uint16, down bool, edges *[]NormalizedEdge) {
	for i, key := range xboxButtons {
		if code == key {
			r.setButton(uint8(i), down, edges)
			return
		}
	}
	if code == 0 {
		return
	}
	for i, key := range r.dpad {
		if code == key {
			axis := 7
			if i >= 2 {
				axis = 6
			}
			if !r.axes[axis].present {
				r.setButton(uint8(i+11), down, edges)
			}
			return
		}
	}
}

func (r *evdevReader) applyAxis(index int, value int32, edges *[]NormalizedEdge) {
	axis := r.axes[index]
	if !axis.present {
		return
	}
	value = min(max(value, axis.min), axis.max)
	switch index {
	case 0:
		r.state.LeftX = axis.stick(value, false)
	case 1:
		r.state.LeftY = axis.stick(value, true)
	case 2:
		r.state.RightX = axis.stick(value, false)
	case 3:
		r.state.RightY = axis.stick(value, true)
	case 4:
		r.state.LeftTrigger = axis.trigger(value)
	case 5:
		r.state.RightTrigger = axis.trigger(value)
	case 6:
		r.applyHat(value, 13, 14, edges)
	case 7:
		r.applyHat(value, 11, 12, edges)
	}
}

func (r *evdevReader) applyHat(value int32, negative, positive uint8, edges *[]NormalizedEdge) {
	// Release the old direction before pressing the new one.
	if value >= 0 {
		r.setButton(negative, false, edges)
	}
	if value <= 0 {
		r.setButton(positive, false, edges)
	}
	if value < 0 {
		r.setButton(negative, true, edges)
	} else if value > 0 {
		r.setButton(positive, true, edges)
	}
}

func (r *evdevReader) setButton(index uint8, down bool, edges *[]NormalizedEdge) {
	mask := uint16(1) << index
	if (r.state.Buttons&mask != 0) == down {
		return
	}
	r.state.Buttons ^= mask
	if edges != nil {
		*edges = append(*edges, NormalizedEdge{Button: index, Down: down})
	}
}

func (a evdevAxis) stick(value int32, inverted bool) int16 {
	low, high := int64(a.min), int64(a.max)
	center := (low + high + 1) >> 1
	position := int64(value) - center
	negative, positive := center-low, high-center
	if inverted {
		position, negative, positive = -position, positive, negative
	}
	switch {
	case position < 0:
		return int16((position*32768 - negative/2) / negative)
	case position > 0:
		return int16((position*32767 + positive/2) / positive)
	default:
		return 0
	}
}

func (a evdevAxis) trigger(value int32) uint16 {
	rangeSize := int64(a.max) - int64(a.min)
	return uint16(((int64(value)-int64(a.min))*65535 + rangeSize/2) / rangeSize)
}
