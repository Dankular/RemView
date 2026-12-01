package gamepad

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

const (
	linuxBusUSB = 3

	uhidStart          = 2
	uhidStop           = 3
	uhidOpen           = 4
	uhidClose          = 5
	uhidOutput         = 6
	uhidGetReport      = 9
	uhidGetReportReply = 10
	uhidCreate2        = 11
	uhidInput2         = 12
	uhidSetReport      = 13
	uhidSetReportReply = 14

	uhidCreatePrefix = 280
	uhidEventSize    = uhidCreatePrefix + MaxDescriptorSize

	iocWrite = 1
	iocRead  = 2
)

type physicalHID struct {
	deviceFile
	info DeviceInfo
}

// OpenPhysical opens a Linux hidraw device chosen by the viewer.
func OpenPhysical(path string) (PhysicalDevice, error) {
	file, err := openDevice(path)
	if err != nil {
		return nil, err
	}
	info, err := hidrawInfo(file.file)
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("probing %s: %w", path, err)
	}
	return &physicalHID{deviceFile: file, info: info}, nil
}

func hidrawInfo(file *os.File) (DeviceInfo, error) {
	var sizeBytes [4]byte
	if _, err := hidrawIoctl(file, iocRead, 1, sizeBytes[:]); err != nil {
		return DeviceInfo{}, fmt.Errorf("HIDIOCGRDESCSIZE: %w", err)
	}
	size := binary.NativeEndian.Uint32(sizeBytes[:])
	if size == 0 || size > MaxDescriptorSize {
		return DeviceInfo{}, fmt.Errorf("invalid hidraw report descriptor size %d", size)
	}
	descriptor := make([]byte, 4+MaxDescriptorSize)
	copy(descriptor[:4], sizeBytes[:])
	if _, err := hidrawIoctl(file, iocRead, 2, descriptor); err != nil {
		return DeviceInfo{}, fmt.Errorf("HIDIOCGRDESC: %w", err)
	}
	var devinfo [8]byte
	if _, err := hidrawIoctl(file, iocRead, 3, devinfo[:]); err != nil {
		return DeviceInfo{}, fmt.Errorf("HIDIOCGRAWINFO: %w", err)
	}
	bus := binary.NativeEndian.Uint32(devinfo[:4])
	if bus > 0xffff {
		return DeviceInfo{}, fmt.Errorf("unrepresentable HID bus type %d", bus)
	}
	name := make([]byte, maxDeviceName)
	n, err := hidrawIoctl(file, iocRead, 4, name)
	if err != nil {
		return DeviceInfo{}, fmt.Errorf("HIDIOCGRAWNAME: %w", err)
	}
	if n > len(name) {
		return DeviceInfo{}, errors.New("invalid HIDIOCGRAWNAME length")
	}
	name = name[:n]
	if i := bytes.IndexByte(name, 0); i >= 0 {
		name = name[:i]
	}
	info := DeviceInfo{
		Name: string(name), Bus: uint16(bus),
		Vendor:     binary.NativeEndian.Uint16(devinfo[4:6]),
		Product:    binary.NativeEndian.Uint16(devinfo[6:8]),
		Descriptor: descriptor[4 : 4+size],
	}
	if info.Bus == linuxBusUSB {
		info.Version = usbDeviceVersion(file)
	}
	return info, info.validate()
}

// hidraw reports the bus, vendor, and product but has no version ioctl.
func usbDeviceVersion(file *os.File) uint16 {
	stat, err := file.Stat()
	if err != nil {
		return 0
	}
	node, ok := stat.Sys().(*syscall.Stat_t)
	if !ok {
		return 0
	}
	dev := uint64(node.Rdev)
	major := ((dev >> 8) & 0xfff) | ((dev >> 32) & 0xfffff000)
	minor := (dev & 0xff) | ((dev >> 12) & 0xffffff00)
	hid, err := filepath.EvalSymlinks(fmt.Sprintf("/sys/dev/char/%d:%d/device", major, minor))
	if err != nil {
		return 0
	}
	usb := filepath.Dir(filepath.Dir(hid))
	val, err := os.ReadFile(filepath.Join(usb, "bcdDevice"))
	if err != nil {
		return 0
	}
	version, _ := strconv.ParseUint(strings.TrimSpace(string(val)), 16, 16)
	return uint16(version)
}

func (p *physicalHID) Info() DeviceInfo { return p.info }

func (p *physicalHID) ReadInput() ([]byte, error) {
	data := make([]byte, MaxReportSize)
	n, err := p.file.Read(data)
	if err != nil {
		return nil, err
	}
	return data[:n], nil
}

func (p *physicalHID) WriteOutput(typ ReportType, data []byte) error {
	if len(data) < 2 || len(data) > MaxReportSize {
		return ErrInvalidRecord
	}
	switch typ {
	case OutputReport:
		return p.writePacket(data)
	case FeatureReport:
		return p.SetReport(typ, data[0], data)
	default:
		return ErrInvalidRecord
	}
}

func (p *physicalHID) GetReport(typ ReportType, number byte) ([]byte, error) {
	operation, err := reportOperation(typ)
	if err != nil {
		return nil, err
	}
	data := make([]byte, MaxReportSize)
	data[0] = number
	n, err := hidrawIoctl(p.file, iocRead|iocWrite, operation+1, data)
	if err != nil {
		return nil, err
	}
	if n > len(data) {
		return nil, errors.New("invalid hidraw report length")
	}
	return data[:n], nil
}

func (p *physicalHID) SetReport(typ ReportType, number byte, data []byte) error {
	operation, err := reportOperation(typ)
	if err != nil {
		return err
	}
	if len(data) < 2 || len(data) > MaxReportSize || data[0] != number {
		return ErrInvalidRecord
	}
	n, err := hidrawIoctl(p.file, iocRead|iocWrite, operation, data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}

func reportOperation(typ ReportType) (uintptr, error) {
	switch typ {
	case FeatureReport:
		return 0x06, nil
	case InputReport:
		return 0x09, nil
	case OutputReport:
		return 0x0b, nil
	}
	return 0, ErrInvalidRecord
}

func hidrawIoctl(file *os.File, dir, number uintptr, data []byte) (int, error) {
	return ioctl(file, ioctlRequest('H', dir, number, uintptr(len(data))), data)
}

func ioctlRequest(kind byte, dir, number, size uintptr) uintptr {
	dirShift := uintptr(30)
	switch runtime.GOARCH {
	case "mips", "mipsle", "mips64", "mips64le", "ppc64", "ppc64le":
		dirShift = 29
		switch dir {
		case 0:
			dir = 1
		case iocWrite:
			dir = 4
		case iocRead | iocWrite:
			dir = 6
		}
	}
	return (dir << dirShift) | (size << 16) | (uintptr(kind) << 8) | number
}

type virtualHID struct {
	deviceFile
	inputMu sync.Mutex
	started bool
	initial [][]byte
}

// OpenVirtual creates an opener for an attachment on Linux /dev/uhid.
func OpenVirtual(path string) VirtualOpener {
	return func(info DeviceInfo) (VirtualDevice, error) {
		event, err := uhidCreateEvent(info)
		if err != nil {
			return nil, err
		}
		device, err := openDevice(path)
		if err != nil {
			return nil, err
		}
		if err := device.writePacket(event); err != nil {
			device.Close()
			return nil, fmt.Errorf("UHID_CREATE2: %w", err)
		}
		// Closing the fd destroys the UHID device and interrupts event reads.
		return &virtualHID{deviceFile: device}, nil
	}
}

func uhidCreateEvent(info DeviceInfo) ([]byte, error) {
	if err := info.validate(); err != nil {
		return nil, err
	}
	event := make([]byte, uhidCreatePrefix+len(info.Descriptor))
	binary.NativeEndian.PutUint32(event[0:4], uhidCreate2)
	copy(event[4:132], info.Name)
	// Leave hardware paths and serial numbers on the viewer.
	binary.NativeEndian.PutUint16(event[260:262], uint16(len(info.Descriptor)))
	binary.NativeEndian.PutUint16(event[262:264], info.Bus)
	binary.NativeEndian.PutUint32(event[264:268], uint32(info.Vendor))
	binary.NativeEndian.PutUint32(event[268:272], uint32(info.Product))
	binary.NativeEndian.PutUint32(event[272:276], uint32(info.Version))
	binary.NativeEndian.PutUint32(event[276:280], uint32(info.Country))
	copy(event[uhidCreatePrefix:], info.Descriptor)
	return event, nil
}

func (v *virtualHID) WriteInput(data []byte) error {
	if len(data) == 0 || len(data) > MaxReportSize {
		return ErrInvalidRecord
	}
	header := make([]byte, 6, 6+len(data))
	binary.NativeEndian.PutUint32(header[:4], uhidInput2)
	binary.NativeEndian.PutUint16(header[4:6], uint16(len(data)))
	event := append(header, data...)
	v.inputMu.Lock()
	defer v.inputMu.Unlock()
	if !v.started {
		if len(v.initial) == maxQueuedRecords {
			return errors.New("virtual controller did not start before its input queue filled")
		}
		v.initial = append(v.initial, event)
		return nil
	}
	return v.writePacket(event)
}

func (v *virtualHID) start() error {
	v.inputMu.Lock()
	defer v.inputMu.Unlock()
	v.started = true
	for _, event := range v.initial {
		if err := v.writePacket(event); err != nil {
			return err
		}
	}
	v.initial = nil
	return nil
}

func (v *virtualHID) Reply(r Record) error {
	if err := r.validate(); err != nil {
		return err
	}
	switch r.Kind {
	case RecordGetReportReply:
		header := make([]byte, 12, 12+len(r.Data))
		binary.NativeEndian.PutUint32(header[:4], uhidGetReportReply)
		binary.NativeEndian.PutUint32(header[4:8], r.ID)
		binary.NativeEndian.PutUint16(header[8:10], r.Status)
		binary.NativeEndian.PutUint16(header[10:12], uint16(len(r.Data)))
		return v.writePacket(append(header, r.Data...))
	case RecordSetReportReply:
		var event [10]byte
		binary.NativeEndian.PutUint32(event[:4], uhidSetReportReply)
		binary.NativeEndian.PutUint32(event[4:8], r.ID)
		binary.NativeEndian.PutUint16(event[8:10], r.Status)
		return v.writePacket(event[:])
	default:
		return ErrInvalidRecord
	}
}

func (v *virtualHID) ReadFeedback() (Record, error) {
	var event [uhidEventSize]byte
	for {
		n, err := v.file.Read(event[:])
		if err != nil {
			return Record{}, err
		}
		if n >= 4 && binary.NativeEndian.Uint32(event[:4]) == uhidStart {
			if err := v.start(); err != nil {
				return Record{}, err
			}
			continue
		}
		r, err := decodeUHIDFeedback(event[:n])
		if err != nil || r.Kind != 0 {
			return r, err
		}
	}
}

func decodeUHIDFeedback(event []byte) (Record, error) {
	if len(event) < 4 {
		return Record{}, fmt.Errorf("%w: missing UHID event type", ErrInvalidRecord)
	}
	kind := binary.NativeEndian.Uint32(event[:4])
	var r Record
	switch kind {
	case uhidOpen, uhidClose:
		return r, nil
	case uhidStop:
		return r, io.EOF
	case uhidOutput:
		if len(event) < 7+MaxReportSize {
			return r, fmt.Errorf("%w: truncated UHID_OUTPUT", ErrInvalidRecord)
		}
		size := int(binary.NativeEndian.Uint16(event[4+MaxReportSize:]))
		if size == 0 || size > MaxReportSize {
			return r, fmt.Errorf("%w: invalid UHID_OUTPUT length %d", ErrInvalidRecord, size)
		}
		r = Record{Kind: RecordOutput, ReportType: ReportType(event[6+MaxReportSize]), Data: bytes.Clone(event[4 : 4+size])}
	case uhidGetReport, uhidSetReport:
		if len(event) < 10 {
			return r, fmt.Errorf("%w: truncated UHID report request", ErrInvalidRecord)
		}
		r = Record{
			Kind: RecordGetReport, ID: binary.NativeEndian.Uint32(event[4:8]),
			Number: event[8], ReportType: ReportType(event[9]),
		}
		if kind == uhidSetReport {
			if len(event) < 12 {
				return r, fmt.Errorf("%w: truncated UHID_SET_REPORT", ErrInvalidRecord)
			}
			size := int(binary.NativeEndian.Uint16(event[10:12]))
			if size > MaxReportSize || size > len(event)-12 {
				return r, fmt.Errorf("%w: invalid UHID_SET_REPORT length %d", ErrInvalidRecord, size)
			}
			r.Kind = RecordSetReport
			r.Data = bytes.Clone(event[12 : 12+size])
		}
	default:
		return Record{}, fmt.Errorf("%w: unknown UHID event %d", ErrInvalidRecord, kind)
	}
	return r, r.validate()
}

type deviceFile struct {
	file  *os.File
	close func() error
}

func openDevice(path string) (deviceFile, error) {
	return openDeviceWithAccess(path, os.O_RDWR)
}

func openDeviceWithAccess(path string, access int) (deviceFile, error) {
	file, err := os.OpenFile(path, access|syscall.O_NONBLOCK, 0)
	if err != nil {
		return deviceFile{}, err
	}
	return deviceFile{file: file, close: sync.OnceValue(file.Close)}, nil
}

func (f deviceFile) Close() error { return f.close() }

// A short write is a failed event. Retrying its remainder would be a new event.
func (f deviceFile) writePacket(data []byte) error {
	raw, err := f.file.SyscallConn()
	if err != nil {
		return err
	}
	var n int
	var writeErr error
	err = raw.Write(func(fd uintptr) bool {
		for {
			n, writeErr = syscall.Write(int(fd), data)
			if !errors.Is(writeErr, syscall.EINTR) {
				return !errors.Is(writeErr, syscall.EAGAIN)
			}
		}
	})
	if err != nil {
		return err
	}
	if writeErr != nil {
		return writeErr
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	return nil
}

func ioctl(file *os.File, request uintptr, data []byte) (int, error) {
	raw, err := file.SyscallConn()
	if err != nil {
		return 0, err
	}
	var n int
	var ioctlErr syscall.Errno
	err = raw.Control(func(fd uintptr) {
		result, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, request, uintptr(unsafe.Pointer(unsafe.SliceData(data))))
		n, ioctlErr = int(result), errno
	})
	if err != nil {
		return 0, err
	}
	if ioctlErr != 0 {
		return 0, ioctlErr
	}
	return n, nil
}
