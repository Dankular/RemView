package gamepad

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"testing"
)

type shortStream struct {
	bytes.Buffer
}

func (s *shortStream) Write(data []byte) (int, error) {
	return s.Buffer.Write(data[:min(3, len(data))])
}
func (s *shortStream) Close() error { return nil }

func TestRecordStreamWritesWholeFrameDespiteShortWrites(t *testing.T) {
	stream := new(shortStream)
	link := NewRecordConn(stream)
	in := Record{Kind: RecordSetReport, ID: 0x01234567, ReportType: FeatureReport, Number: 9, Data: []byte{9, 0x33}}
	if err := link.WriteRecord(in); err != nil {
		t.Fatal(err)
	}
	want := []byte{1, 5, 0, 0, 0, 0, 0, 8, 0x01, 0x23, 0x45, 0x67, 0, 9, 9, 0x33}
	if !bytes.Equal(stream.Bytes(), want) {
		t.Fatalf("serialized record = %x, want %x", stream.Bytes(), want)
	}
	got, err := link.ReadRecord()
	if err != nil || !reflect.DeepEqual(got, in) {
		t.Fatalf("decoded record = %+v, %v, want %+v", got, err, in)
	}
}

func TestRecordStreamRejectsOversizedAndTruncatedFrames(t *testing.T) {
	stream := new(shortStream)
	link := NewRecordConn(stream)
	stream.Buffer.Write([]byte{1, 1, 0, 0, 0xff, 0xff, 0xff, 0xff})
	if _, err := link.ReadRecord(); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("oversized frame error = %v", err)
	}
	stream.Buffer.Write([]byte{1, 2, 0, 0, 0, 0, 0, 2, 1})
	if _, err := link.ReadRecord(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated frame error = %v", err)
	}
}

func TestMaximumAttachmentFitsInOneBoundedRecord(t *testing.T) {
	stream := new(shortStream)
	link := NewRecordConn(stream)
	name := string(bytes.Repeat([]byte("a"), 127))
	descriptor := bytes.Repeat([]byte{0x05, 1}, 2048)
	record := Record{
		Kind:   RecordAttach,
		Device: DeviceInfo{Name: name, Bus: 3, Vendor: 0xabcd, Product: 0x1234, Version: 7, Descriptor: descriptor},
	}
	if err := link.WriteRecord(record); err != nil {
		t.Fatal(err)
	}
	if stream.Len() != MaxRecordSize {
		t.Fatalf("frame = %d bytes, want %d", stream.Len(), MaxRecordSize)
	}
	got, err := link.ReadRecord()
	if err != nil || !reflect.DeepEqual(got, record) {
		t.Fatalf("maximum-sized attachment failed to round-trip: %v", err)
	}
}
