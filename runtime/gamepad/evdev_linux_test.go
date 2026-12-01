package gamepad

import (
	"encoding/binary"
	"errors"
	"os"
	"reflect"
	"testing"
)

func TestEvdevKeepsShortTapsAndSeparateTriggerRanges(t *testing.T) {
	file, wire, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	defer wire.Close()
	v := &evdevReader{
		deviceFile: deviceFile{file: file},
		axes: [len(xboxAxes)]evdevAxis{
			{min: -32768, max: 32767, present: true},
			{min: -1000, max: 1000, present: true},
			{min: -32768, max: 32767, present: true},
			{min: -128, max: 127, present: true},
			{min: 0, max: 1023, present: true}, {min: 100, max: 255, present: true},
			{min: -1, max: 1, present: true}, {min: -1, max: 1, present: true},
		},
	}
	events := []inputEvent{
		{1, 0x130, 1}, {3, 1, -1000}, {3, 3, 32767}, {3, 4, 127},
		{3, 2, 512}, {3, 5, 255}, {3, 17, -1}, {1, 0x130, 0}, {},
		{3, 17, 1}, {},
	}
	writeEvdevFixture(t, wire, events)
	got, err := v.ReadFrame()
	want := NormalizedFrame{
		State: NormalizedState{
			Buttons: 1 << 11, LeftY: 32767, RightX: 32767, RightY: -32768,
			LeftTrigger: 32800, RightTrigger: 65535,
		},
		Edges: []NormalizedEdge{{Button: 0, Down: true}, {Button: 11, Down: true}, {Button: 0}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("normalized frame = %+v, %v, want %+v", got, err, want)
	}
	got, err = v.ReadFrame()
	if err != nil || got.State.Buttons != 1<<12 ||
		!reflect.DeepEqual(got.Edges, []NormalizedEdge{{Button: 11}, {Button: 12, Down: true}}) {
		t.Fatalf("hat reversal = %+v, %v", got, err)
	}
}

func TestEvdevFailsClosedAfterEventOverrun(t *testing.T) {
	file, wire, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	defer wire.Close()
	v := &evdevReader{deviceFile: deviceFile{file: file}}
	writeEvdevFixture(t, wire, []inputEvent{{0, 3, 0}})
	if _, err := v.ReadFrame(); !errors.Is(err, ErrEvdevOverrun) {
		t.Fatalf("ReadFrame error = %v, want evdev overrun", err)
	}
}

func TestLinuxNormalizedSourceReadsUInputButtonsAndAxes(t *testing.T) {
	if os.Getenv("REMVIEW_TEST_UINPUT") != "1" {
		t.Skip("set REMVIEW_TEST_UINPUT=1 where /dev/uinput and evdev are available")
	}
	pad, err := OpenXboxUInput("/dev/uinput")
	if err != nil {
		t.Fatal(err)
	}
	defer pad.Close()
	node, path := findXboxEventNode(t)
	node.Close()
	if err := pad.Apply(NormalizedState{LeftX: -16384, LeftTrigger: 40000, Buttons: 1 << 2}); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenEvdev(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if got := reader.InitialState(); got.LeftX != -16384 || got.LeftTrigger != 40000 || got.Buttons != 1<<2 {
		t.Fatalf("evdev initial state = %+v", got)
	}
	if err := pad.Apply(NormalizedState{RightY: 32767, RightTrigger: 300}); err != nil {
		t.Fatal(err)
	}
	results := make(chan NormalizedFrame, 1)
	go func() {
		frame, err := reader.ReadFrame()
		if err != nil {
			t.Error(err)
		}
		results <- frame
	}()
	frame := receive(t, results)
	if frame.State.Buttons != 0 || frame.State.RightY != 32767 || frame.State.RightTrigger != 300 ||
		frame.State.LeftX != 0 || frame.State.LeftTrigger != 0 ||
		!reflect.DeepEqual(frame.Edges, []NormalizedEdge{{Button: 2}}) {
		t.Fatalf("evdev update = %+v", frame)
	}
}

func writeEvdevFixture(t *testing.T, file *os.File, events []inputEvent) {
	t.Helper()
	buf := make([]byte, inputEventSize*len(events))
	for i, e := range events {
		pos := (i+1)*inputEventSize - 8
		binary.NativeEndian.PutUint16(buf[pos:], e.kind)
		binary.NativeEndian.PutUint16(buf[pos+2:], e.code)
		binary.NativeEndian.PutUint32(buf[pos+4:], uint32(e.value))
	}
	if _, err := file.Write(buf); err != nil {
		t.Fatal(err)
	}
}
