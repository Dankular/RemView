package gamepad

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestUHIDCreateMaintainsNativeDescriptorAndIdentity(t *testing.T) {
	event, err := uhidCreateEvent(DeviceInfo{
		Name: "Native Pad", Bus: 3, Vendor: 0x054c, Product: 0x0ce6, Version: 0x0102, Country: 17,
		Descriptor: []byte{0x05, 0x01, 0xc0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(event) != 283 || binary.NativeEndian.Uint32(event) != 11 ||
		!bytes.Equal(event[4:15], []byte("Native Pad\x00")) ||
		binary.NativeEndian.Uint16(event[260:262]) != 3 ||
		binary.NativeEndian.Uint16(event[262:264]) != 3 ||
		binary.NativeEndian.Uint32(event[264:268]) != 0x054c ||
		binary.NativeEndian.Uint32(event[268:272]) != 0x0ce6 ||
		binary.NativeEndian.Uint32(event[272:276]) != 0x0102 ||
		binary.NativeEndian.Uint32(event[276:280]) != 17 ||
		!bytes.Equal(event[280:], []byte{0x05, 0x01, 0xc0}) {
		t.Fatalf("invalid UHID_CREATE2 payload: %x", event)
	}
}

func TestUHIDDeliversInitialInputAfterDeviceStarts(t *testing.T) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_NONBLOCK|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	device := os.NewFile(uintptr(fds[0]), "test-uhid")
	peer := os.NewFile(uintptr(fds[1]), "test-kernel")
	v := &virtualHID{deviceFile: deviceFile{file: device, close: sync.OnceValue(device.Close)}}
	defer v.Close()
	defer peer.Close()

	want := binary.NativeEndian.AppendUint32(nil, 12)
	want = binary.NativeEndian.AppendUint16(want, 3)
	want = append(want, 1, 0x12, 0x34)
	if err := v.WriteInput([]byte{1, 0x12, 0x34}); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4096)
	if _, err := syscall.Read(fds[1], buf); !errors.Is(err, syscall.EAGAIN) {
		t.Fatalf("virtual input was sent before UHID_START: %v", err)
	}

	if _, err := peer.Write(binary.NativeEndian.AppendUint32(nil, 2)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := v.ReadFeedback()
		done <- err
	}()
	defer func() {
		v.Close()
		receive(t, done)
	}()
	if err := peer.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	n, err := peer.Read(buf)
	if err != nil || !bytes.Equal(buf[:n], want) {
		t.Fatalf("initial UHID input = %x, %v", buf[:n], err)
	}
}

func TestUHIDFeedbackReadsLengthAndPreservesRequestID(t *testing.T) {
	event := make([]byte, 4380)
	binary.NativeEndian.PutUint32(event[:4], 13)
	binary.NativeEndian.PutUint32(event[4:8], 0x000000e1)
	event[8], event[9] = 7, 0
	binary.NativeEndian.PutUint16(event[10:12], 2)
	copy(event[12:], []byte{7, 0x27, 0xaa})
	record, err := decodeUHIDFeedback(event)
	if err != nil || record.Kind != RecordSetReport || record.ID != 0xe1 ||
		record.Number != 7 || record.ReportType != FeatureReport ||
		!bytes.Equal(record.Data, []byte{7, 0x27}) {
		t.Fatalf("UHID feedback = %+v, %v", record, err)
	}
	binary.NativeEndian.PutUint16(event[10:12], 4097)
	if _, err := decodeUHIDFeedback(event); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("invalid UHID report length error = %v", err)
	}
}

func TestLinuxUHIDNativeBridge(t *testing.T) {
	if os.Getenv("REMVIEW_TEST_UHID") != "1" {
		t.Skip("set REMVIEW_TEST_UHID=1 where /dev/uhid and hidraw are available")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	descriptor := []byte{
		0x05, 0x01, 0x09, 0x05, 0xa1, 0x01, // Gamepad application collection.
		0x06, 0x00, 0xff, 0x09, 0x01, // Vendor usage page for transparent raw data.
		0x15, 0x00, 0x26, 0xff, 0x00, 0x75, 0x08, 0x95, 0x02,
		0x85, 0x01, 0x09, 0x01, 0x81, 0x02, // Input report 1.
		0x85, 0x02, 0x09, 0x01, 0x91, 0x02, // Output report 2.
		0x85, 0x03, 0x09, 0x01, 0xb1, 0x02, // Feature report 3.
		0xc0,
	}
	info := DeviceInfo{
		Name: fmt.Sprintf("RemView UHID fixture %d", os.Getpid()), Bus: 3, Vendor: 0x1234,
		Product: 0x5678, Version: 0x0123, Descriptor: descriptor,
	}
	source, err := OpenVirtual("/dev/uhid")(info)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	physical, physicalPath := findHidraw(t, info, "")
	viewer, host := net.Pipe()
	t.Cleanup(func() { viewer.Close(); host.Close() })
	// Keep serving the original fixture's output and feature requests while
	// the bridge uses its hidraw node as the physical input.
	output := make(chan Record, 1)
	sets := make(chan Record, 1)
	fixtureErr := make(chan error, 1)
	go func() {
		for {
			r, err := source.ReadFeedback()
			if err != nil {
				fixtureErr <- err
				return
			}
			switch r.Kind {
			case RecordOutput:
				output <- r
			case RecordGetReport:
				if err := source.Reply(Record{Kind: RecordGetReportReply, ID: r.ID, Data: []byte{3, 0x10, 0x20}}); err != nil {
					fixtureErr <- err
					return
				}
			case RecordSetReport:
				sets <- r
				if err := source.Reply(Record{Kind: RecordSetReportReply, ID: r.ID}); err != nil {
					fixtureErr <- err
					return
				}
			}
		}
	}()
	viewerErr := make(chan error, 1)
	hostErr := make(chan error, 1)
	go func() { viewerErr <- RunViewer(ctx, NewRecordConn(viewer), physical) }()
	go func() { hostErr <- RunHost(ctx, NewRecordConn(host), OpenVirtual("/dev/uhid")) }()

	target, path := findHidraw(t, info, physicalPath)
	defer target.Close()
	if err := source.WriteInput([]byte{1, 0x12, 0x34}); err != nil {
		t.Fatal(err)
	}
	incoming := make(chan []byte, 1)
	go func() {
		data, err := target.ReadInput()
		if err == nil {
			incoming <- data
		}
	}()
	if got := receive(t, incoming); !bytes.Equal(got, []byte{1, 0x12, 0x34}) {
		t.Fatalf("target hidraw input = %x", got)
	}

	if err := target.WriteOutput(OutputReport, []byte{2, 0x56, 0x78}); err != nil {
		t.Fatal(err)
	}
	if got := receive(t, output); got.ReportType != OutputReport || !bytes.Equal(got.Data, []byte{2, 0x56, 0x78}) {
		t.Fatalf("source output = %+v", got)
	}
	if got, err := target.GetReport(FeatureReport, 3); err != nil || !bytes.Equal(got, []byte{3, 0x10, 0x20}) {
		t.Fatalf("target feature reply = %x, %v", got, err)
	}
	if err := target.SetReport(FeatureReport, 3, []byte{3, 0x68, 0x24}); err != nil {
		t.Fatal(err)
	}
	if got := receive(t, sets); got.Number != 3 || !bytes.Equal(got.Data, []byte{3, 0x68, 0x24}) {
		t.Fatalf("source set request = %+v", got)
	}

	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	if err := receive(t, viewerErr); err != nil && !errors.Is(err, syscall.EIO) && !errors.Is(err, syscall.ENODEV) {
		t.Fatalf("viewer detach = %v", err)
	}
	if err := receive(t, hostErr); err != nil {
		t.Fatalf("host detach = %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("virtual hidraw still present after teardown: %s, %v", path, err)
	}
	receive(t, fixtureErr)
}

func findHidraw(t *testing.T, info DeviceInfo, ignore string) (PhysicalDevice, string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		paths, err := filepath.Glob("/dev/hidraw*")
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			if path == ignore {
				continue
			}
			device, err := OpenPhysical(path)
			if err == nil {
				got := device.Info()
				if got.Name == info.Name && got.Bus == info.Bus && got.Vendor == info.Vendor &&
					got.Product == info.Product && bytes.Equal(got.Descriptor, info.Descriptor) {
					return device, path
				}
				device.Close()
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("hidraw node for %s did not appear", info.Name)
	return nil, ""
}
