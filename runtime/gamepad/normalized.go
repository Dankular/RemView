package gamepad

import "io"

// NormalizedState uses RemoteView's normalized button ordering, centered
// signed sticks with up positive, and separate unsigned analog triggers.
type NormalizedState struct {
	Buttons                      uint16
	LeftX, LeftY, RightX, RightY int16
	LeftTrigger, RightTrigger    uint16
}

type NormalizedEdge struct {
	Button uint8
	Down   bool
}

// NormalizedFrame contains the state after one device update and the ordered
// transitions within it. A press and release can both occur in one frame.
type NormalizedFrame struct {
	State NormalizedState
	Edges []NormalizedEdge
}

// NormalizedReader samples a locally selected controller. ReadFrame is
// single-reader. Close interrupts a blocked read.
type NormalizedReader interface {
	InitialState() NormalizedState
	ReadFrame() (NormalizedFrame, error)
	io.Closer
}
