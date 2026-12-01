// Package gamepad relays one native controller attachment across an ordered,
// authenticated session stream. Establish peer consent before running a bridge.
package gamepad

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

const (
	MaxReportSize     = 4096
	MaxDescriptorSize = 4096

	recordHeaderSize = 8
	attachPrefixSize = 14
	maxDeviceName    = 127

	// MaxRecordSize includes the fixed framing header.
	MaxRecordSize = recordHeaderSize + attachPrefixSize + maxDeviceName + MaxDescriptorSize
)

var ErrInvalidRecord = errors.New("invalid native controller record")

type Kind uint8

const (
	RecordAttach Kind = iota + 1
	RecordInput
	RecordOutput
	RecordGetReport
	RecordSetReport
	RecordGetReportReply
	RecordSetReportReply
	RecordKeepalive
)

type ReportType uint8

const (
	FeatureReport ReportType = iota
	OutputReport
	InputReport
)

type DeviceInfo struct {
	Name                                   string
	Bus, Vendor, Product, Version, Country uint16
	Descriptor                             []byte
}

// Record carries a device identity, an ordered native report, a report
// transaction, or a keepalive. IDs pair a GET or SET with exactly one reply.
// Status zero means the operation succeeded. Other values signal a failure.
type Record struct {
	Kind       Kind
	Device     DeviceInfo
	ReportType ReportType
	Number     byte
	ID         uint32
	Status     uint16
	Data       []byte
}

// RecordConn carries a dedicated, reliable, ordered session stream. It must
// support concurrent reading and writing and Close must unblock both.
type RecordConn interface {
	ReadRecord() (Record, error)
	WriteRecord(Record) error
	io.Closer
}

type recordConn struct {
	io.ReadWriteCloser
	writeMu sync.Mutex
}

// NewRecordConn wraps a full-duplex stream with bounded binary record framing.
// The supplied authenticated stream must support concurrent I/O and interrupt
// blocked reads and writes when closed.
func NewRecordConn(stream io.ReadWriteCloser) RecordConn {
	return &recordConn{ReadWriteCloser: stream}
}

func (d DeviceInfo) validate() error {
	if len(d.Name) == 0 || len(d.Name) > maxDeviceName || strings.ContainsAny(d.Name, "\x00\r\n") ||
		d.Bus == 0 || len(d.Descriptor) == 0 || len(d.Descriptor) > MaxDescriptorSize {
		return fmt.Errorf("%w: device identity", ErrInvalidRecord)
	}
	return nil
}

func (r Record) validate() error {
	switch r.Kind {
	case RecordAttach:
		return r.Device.validate()
	case RecordInput:
		if len(r.Data) > 0 && len(r.Data) <= MaxReportSize {
			return nil
		}
	case RecordOutput:
		if r.ReportType <= OutputReport && len(r.Data) > 0 && len(r.Data) <= MaxReportSize {
			return nil
		}
	case RecordGetReport:
		if r.ReportType <= InputReport && len(r.Data) == 0 {
			return nil
		}
	case RecordSetReport:
		if r.ReportType <= InputReport && len(r.Data) <= MaxReportSize {
			return nil
		}
	case RecordGetReportReply:
		if len(r.Data) <= MaxReportSize && (r.Status == 0 || len(r.Data) == 0) {
			return nil
		}
	case RecordSetReportReply, RecordKeepalive:
		if len(r.Data) == 0 {
			return nil
		}
	}
	return fmt.Errorf("%w: kind %d", ErrInvalidRecord, r.Kind)
}

func (c *recordConn) WriteRecord(r Record) error {
	if err := r.validate(); err != nil {
		return err
	}
	data := r.Data
	switch r.Kind {
	case RecordAttach:
		d := r.Device
		data = make([]byte, attachPrefixSize, attachPrefixSize+len(d.Name)+len(d.Descriptor))
		binary.BigEndian.PutUint16(data[0:2], d.Bus)
		binary.BigEndian.PutUint16(data[2:4], d.Vendor)
		binary.BigEndian.PutUint16(data[4:6], d.Product)
		binary.BigEndian.PutUint16(data[6:8], d.Version)
		binary.BigEndian.PutUint16(data[8:10], d.Country)
		binary.BigEndian.PutUint16(data[10:12], uint16(len(d.Descriptor)))
		data[12] = byte(len(d.Name))
		data = append(data, d.Name...)
		data = append(data, d.Descriptor...)
	case RecordOutput:
		data = append([]byte{byte(r.ReportType)}, r.Data...)
	case RecordGetReport, RecordSetReport:
		var prefix [6]byte
		binary.BigEndian.PutUint32(prefix[:4], r.ID)
		prefix[4], prefix[5] = byte(r.ReportType), r.Number
		data = append(prefix[:], r.Data...)
	case RecordGetReportReply, RecordSetReportReply:
		var prefix [6]byte
		binary.BigEndian.PutUint32(prefix[:4], r.ID)
		binary.BigEndian.PutUint16(prefix[4:], r.Status)
		data = append(prefix[:], r.Data...)
	}
	frame := make([]byte, recordHeaderSize, recordHeaderSize+len(data))
	frame[0] = 1 // Framing version.
	frame[1] = byte(r.Kind)
	binary.BigEndian.PutUint32(frame[4:], uint32(len(data)))
	frame = append(frame, data...)
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	for len(frame) > 0 {
		n, err := c.Write(frame)
		if err != nil {
			return err
		}
		if n <= 0 || n > len(frame) {
			return io.ErrShortWrite
		}
		frame = frame[n:]
	}
	return nil
}

func (c *recordConn) ReadRecord() (Record, error) {
	var header [recordHeaderSize]byte
	if _, err := io.ReadFull(c, header[:]); err != nil {
		return Record{}, err
	}
	kind := Kind(header[1])
	size := binary.BigEndian.Uint32(header[4:])
	if header[0] != 1 || header[2] != 0 || header[3] != 0 || !validRecordSize(kind, size) {
		return Record{}, fmt.Errorf("%w: header", ErrInvalidRecord)
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(c, data); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return Record{}, err
	}
	r := Record{Kind: kind}
	switch kind {
	case RecordAttach:
		nameEnd := attachPrefixSize + int(data[12])
		descriptorSize := int(binary.BigEndian.Uint16(data[10:12]))
		if data[13] != 0 || nameEnd+descriptorSize != len(data) {
			return Record{}, fmt.Errorf("%w: attachment body", ErrInvalidRecord)
		}
		r.Device = DeviceInfo{
			Bus: binary.BigEndian.Uint16(data[0:2]), Vendor: binary.BigEndian.Uint16(data[2:4]),
			Product: binary.BigEndian.Uint16(data[4:6]), Version: binary.BigEndian.Uint16(data[6:8]),
			Country: binary.BigEndian.Uint16(data[8:10]), Name: string(data[attachPrefixSize:nameEnd]),
			Descriptor: data[nameEnd:],
		}
	case RecordInput:
		r.Data = data
	case RecordOutput:
		r.ReportType = ReportType(data[0])
		r.Data = data[1:]
	case RecordGetReport, RecordSetReport:
		r.ID = binary.BigEndian.Uint32(data[:4])
		r.ReportType, r.Number = ReportType(data[4]), data[5]
		if len(data) > 6 {
			r.Data = data[6:]
		}
	case RecordGetReportReply, RecordSetReportReply:
		r.ID = binary.BigEndian.Uint32(data[:4])
		r.Status = binary.BigEndian.Uint16(data[4:6])
		if len(data) > 6 {
			r.Data = data[6:]
		}
	}
	if err := r.validate(); err != nil {
		return Record{}, err
	}
	return r, nil
}

func validRecordSize(kind Kind, size uint32) bool {
	switch kind {
	case RecordAttach:
		return size >= attachPrefixSize+2 && size <= MaxRecordSize-recordHeaderSize
	case RecordInput:
		return size > 0 && size <= MaxReportSize
	case RecordOutput:
		return size > 1 && size <= 1+MaxReportSize
	case RecordGetReport, RecordSetReportReply:
		return size == 6
	case RecordSetReport, RecordGetReportReply:
		return size >= 6 && size <= 6+MaxReportSize
	case RecordKeepalive:
		return size == 0
	default:
		return false
	}
}
