package gamepad

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestXboxStatePreservesTriggersAndChangesStickAndHatDirection(t *testing.T) {
	state := NormalizedState{
		Buttons: 1<<0 | 1<<8 | 1<<11 | 1<<14,
		LeftX:   -32768, LeftY: 32767, RightX: 420, RightY: -32768,
		LeftTrigger: 32700, RightTrigger: 65535,
	}
	want := []inputEvent{
		{1, 0x130, 1}, {1, 0x13c, 1},
		{3, 0, -32768}, {3, 1, -32768}, {3, 3, 420}, {3, 4, 32767},
		{3, 2, 32700}, {3, 5, 65535}, {3, 16, 1}, {3, 17, -1},
		{0, 0, 0},
	}
	if got := xboxEvents(NormalizedState{}, state); !reflect.DeepEqual(got, want) {
		t.Fatalf("Xbox events = %+v, want %+v", got, want)
	}
}

func TestXboxReleasingAnOppositeDpadButtonPreservesTheHeldDirection(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	pad := &XboxUInput{file: deviceFile{file: writer, close: sync.OnceValue(writer.Close)}}
	defer pad.Close()
	if err := pad.Apply(NormalizedState{Buttons: 1<<11 | 1<<12}); err != nil {
		t.Fatal(err)
	}
	if err := pad.SetButton(11, false); err != nil {
		t.Fatal(err)
	}
	expectInputFrame(t, deviceFile{file: reader}, []inputEvent{{3, 17, 1}, {0, 0, 0}})
}

func TestLinuxNormalizedXboxUInput(t *testing.T) {
	if os.Getenv("REMVIEW_TEST_UINPUT") != "1" {
		t.Skip("set REMVIEW_TEST_UINPUT=1 where /dev/uinput and evdev are available")
	}
	pad, err := OpenXboxUInput("/dev/uinput")
	if err != nil {
		t.Fatal(err)
	}
	defer pad.Close()
	reader, path := findXboxEventNode(t)
	defer reader.Close()
	if err := pad.Apply(NormalizedState{LeftY: 16384, LeftTrigger: 40000, RightTrigger: 1000}); err != nil {
		t.Fatal(err)
	}
	expectInputFrame(t, reader, []inputEvent{{3, 1, -16385}, {3, 2, 40000}, {3, 5, 1000}, {0, 0, 0}})
	if err := pad.SetButton(0, true); err != nil {
		t.Fatal(err)
	}
	expectInputFrame(t, reader, []inputEvent{{1, 0x130, 1}, {0, 0, 0}})
	if err := pad.SetButton(0, false); err != nil {
		t.Fatal(err)
	}
	expectInputFrame(t, reader, []inputEvent{{1, 0x130, 0}, {0, 0, 0}})
	if err := pad.Apply(NormalizedState{}); err != nil {
		t.Fatal(err)
	}
	expectInputFrame(t, reader, []inputEvent{{3, 1, 0}, {3, 2, 0}, {3, 5, 0}, {0, 0, 0}})
	if err := pad.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("virtual evdev still present after teardown: %s, %v", path, err)
	}
}

func findXboxEventNode(t *testing.T) (deviceFile, string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		paths, err := filepath.Glob("/dev/input/event*")
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			file, err := openDevice(path)
			if err != nil {
				continue
			}
			var name [128]byte
			request := ioctlRequest('E', iocRead, 0x06, uintptr(len(name)))
			n, err := ioctl(file.file, request, name[:])
			if err == nil && n > 0 && n <= len(name) && string(name[:n-1]) == xboxDeviceName {
				return file, path
			}
			file.Close()
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("virtual Xbox controller evdev node did not appear")
	return deviceFile{}, ""
}

func expectInputFrame(t *testing.T, file deviceFile, want []inputEvent) {
	t.Helper()
	got := make(chan []inputEvent, 1)
	go func() {
		var data [32 * inputEventSize]byte
		n, err := file.file.Read(data[:])
		if err != nil || n%inputEventSize != 0 {
			got <- nil
			return
		}
		var events []inputEvent
		for pos := inputEventSize - 8; pos+8 <= n; pos += inputEventSize {
			events = append(events, inputEvent{
				binary.NativeEndian.Uint16(data[pos:]),
				binary.NativeEndian.Uint16(data[pos+2:]),
				int32(binary.NativeEndian.Uint32(data[pos+4:])),
			})
		}
		got <- events
	}()
	if events := receive(t, got); !reflect.DeepEqual(events, want) {
		t.Fatalf("evdev frame = %+v, want %+v", events, want)
	}
}
