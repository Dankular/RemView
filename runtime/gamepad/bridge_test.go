package gamepad

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"reflect"
	"testing"
	"time"
)

type physicalFixture struct {
	info    DeviceInfo
	input   chan []byte
	output  chan Record
	get     chan Record
	set     chan Record
	unblock chan struct{}
	closed  chan struct{}
}

func (p *physicalFixture) Info() DeviceInfo { return p.info }

func (p *physicalFixture) ReadInput() ([]byte, error) {
	select {
	case data := <-p.input:
		return data, nil
	case <-p.closed:
		return nil, io.EOF
	}
}

func (p *physicalFixture) WriteOutput(typ ReportType, data []byte) error {
	p.output <- Record{Kind: RecordOutput, ReportType: typ, Data: data}
	return nil
}

func (p *physicalFixture) GetReport(typ ReportType, number byte) ([]byte, error) {
	p.get <- Record{Kind: RecordGetReport, ReportType: typ, Number: number}
	select {
	case <-p.unblock:
		return []byte{number, 0x37, 0x19}, nil
	case <-p.closed:
		return nil, io.EOF
	}
}

func (p *physicalFixture) SetReport(typ ReportType, number byte, data []byte) error {
	p.set <- Record{Kind: RecordSetReport, ReportType: typ, Number: number, Data: data}
	return errors.New("unsupported report")
}

func (p *physicalFixture) Close() error {
	close(p.closed)
	return nil
}

type virtualFixture struct {
	request chan Record
	input   chan []byte
	reply   chan Record
	closed  chan struct{}
}

func newVirtualFixture() *virtualFixture {
	return &virtualFixture{
		request: make(chan Record, 4),
		input:   make(chan []byte, 4),
		reply:   make(chan Record, 4),
		closed:  make(chan struct{}),
	}
}

func (v *virtualFixture) ReadFeedback() (Record, error) {
	select {
	case r := <-v.request:
		return r, nil
	case <-v.closed:
		return Record{}, io.EOF
	}
}

func (v *virtualFixture) WriteInput(data []byte) error {
	v.input <- data
	return nil
}

func (v *virtualFixture) Reply(r Record) error {
	v.reply <- r
	return nil
}

func (v *virtualFixture) Close() error {
	close(v.closed)
	return nil
}

func receive[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case value := <-c:
		return value
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for bridge")
		var zero T
		return zero
	}
}

func TestBridgeTransfersNativeReportsAndClosesOnDisconnect(t *testing.T) {
	info := DeviceInfo{
		Name: "Native Pad", Bus: 3, Vendor: 0x054c, Product: 0x0ce6, Version: 0x0100,
		Descriptor: []byte{0x05, 0x01, 0x09, 0x05, 0xa1, 0x01, 0xc0},
	}
	p := &physicalFixture{
		info: info, input: make(chan []byte, 4), output: make(chan Record, 4),
		get: make(chan Record, 4), set: make(chan Record, 4),
		unblock: make(chan struct{}), closed: make(chan struct{}),
	}
	v := newVirtualFixture()
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	viewerErr, hostErr := make(chan error, 1), make(chan error, 1)
	opened := make(chan DeviceInfo, 1)
	go func() { viewerErr <- RunViewer(ctx, NewRecordConn(left), p) }()
	go func() {
		hostErr <- RunHost(ctx, NewRecordConn(right), func(got DeviceInfo) (VirtualDevice, error) {
			opened <- got
			return v, nil
		})
	}()
	if got := receive(t, opened); !reflect.DeepEqual(got, info) {
		t.Fatalf("virtual identity = %+v, want %+v", got, info)
	}

	output := Record{Kind: RecordOutput, ReportType: OutputReport, Data: []byte{2, 0x80, 0x10}}
	v.request <- output
	if got := receive(t, p.output); !reflect.DeepEqual(got, output) {
		t.Fatalf("physical output = %+v, want %+v", got, output)
	}

	v.request <- Record{Kind: RecordGetReport, ID: 41, ReportType: FeatureReport, Number: 5}
	if got := receive(t, p.get); got.ReportType != FeatureReport || got.Number != 5 {
		t.Fatalf("physical GET_REPORT = %+v", got)
	}
	// The physical control transfer can block independently of input.
	p.input <- []byte{1, 0x12, 0x23}
	if got := receive(t, v.input); !bytes.Equal(got, []byte{1, 0x12, 0x23}) {
		t.Fatalf("virtual input = %x", got)
	}
	close(p.unblock)
	if got := receive(t, v.reply); got.Kind != RecordGetReportReply || got.Status != 0 ||
		got.ID != 41 || !bytes.Equal(got.Data, []byte{5, 0x37, 0x19}) {
		t.Fatalf("virtual GET_REPORT reply = %+v", got)
	}

	v.request <- Record{Kind: RecordSetReport, ID: 42, ReportType: FeatureReport, Number: 6, Data: []byte{6, 0x22}}
	if got := receive(t, p.set); got.ReportType != FeatureReport || got.Number != 6 || !bytes.Equal(got.Data, []byte{6, 0x22}) {
		t.Fatalf("physical SET_REPORT = %+v", got)
	}
	if got := receive(t, v.reply); got.Kind != RecordSetReportReply || got.Status == 0 || got.ID != 42 {
		t.Fatalf("virtual SET_REPORT reply = %+v", got)
	}
	p.input <- []byte{1, 0}
	if got := receive(t, v.input); !bytes.Equal(got, []byte{1, 0}) {
		t.Fatalf("virtual input after failed SET_REPORT = %x", got)
	}

	if err := left.Close(); err != nil {
		t.Fatal(err)
	}
	if err := receive(t, hostErr); err != nil {
		t.Fatalf("host disconnect: %v", err)
	}
	receive(t, viewerErr)
	receive(t, v.closed)
	receive(t, p.closed)
}

func TestHostRemovesVirtualDeviceWhenPeerStopsSending(t *testing.T) {
	viewer, host := net.Pipe()
	defer viewer.Close()
	defer host.Close()
	link := NewRecordConn(viewer)
	v := newVirtualFixture()
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		done <- RunHost(ctx, NewRecordConn(host), func(DeviceInfo) (VirtualDevice, error) {
			return v, nil
		})
	}()
	if err := link.WriteRecord(Record{
		Kind: RecordAttach, Device: DeviceInfo{Name: "pad", Bus: 3, Descriptor: []byte{0xc0}},
	}); err != nil {
		t.Fatal(err)
	}
	if record, err := link.ReadRecord(); err != nil || record.Kind != RecordKeepalive {
		t.Fatalf("host keepalive = %+v, %v", record, err)
	}
	if err := receive(t, done); !errors.Is(err, ErrAttachmentTimeout) {
		t.Fatalf("host exit = %v, want liveness timeout", err)
	}
	receive(t, v.closed)
}

func TestHostRejectsUnsolicitedReportReply(t *testing.T) {
	viewer, host := net.Pipe()
	defer viewer.Close()
	defer host.Close()
	link := NewRecordConn(viewer)
	v := newVirtualFixture()
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		done <- RunHost(ctx, NewRecordConn(host), func(DeviceInfo) (VirtualDevice, error) {
			return v, nil
		})
	}()
	if err := link.WriteRecord(Record{
		Kind: RecordAttach, Device: DeviceInfo{Name: "pad", Bus: 3, Descriptor: []byte{0xc0}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := link.WriteRecord(Record{Kind: RecordGetReportReply, ID: 90, Data: []byte{8}}); err != nil {
		t.Fatal(err)
	}
	if err := receive(t, done); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("host exit = %v, want invalid report reply", err)
	}
	receive(t, v.closed)
	select {
	case got := <-v.reply:
		t.Fatalf("unsolicited reply reached the device: %+v", got)
	default:
	}
}
