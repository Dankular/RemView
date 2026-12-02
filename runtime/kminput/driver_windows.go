package kminput

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

// Device interface GUID and report layout shared with driver/remview-hid/remview_hid.h.
var guidRemViewHID = syscall.GUID{
	Data1: 0x3d9f1b6e, Data2: 0x6a1c, Data3: 0x4d47,
	Data4: [8]byte{0x9a, 0x52, 0x7e, 0x0c, 0x5f, 0x2b, 0x8a, 0x11},
}

const (
	ioctlSubmitReport = 0x22A000 // CTL_CODE(FILE_DEVICE_UNKNOWN, 0x800, METHOD_BUFFERED, FILE_WRITE_ACCESS)
	ioctlGetStatus    = 0x226004 // CTL_CODE(FILE_DEVICE_UNKNOWN, 0x801, METHOD_BUFFERED, FILE_READ_ACCESS)

	reportMouse    = 1
	reportKeyboard = 2

	digcfPresent         = 0x2
	digcfDeviceInterface = 0x10
)

var (
	setupapi                     = syscall.NewLazyDLL("setupapi.dll")
	procGetClassDevs             = setupapi.NewProc("SetupDiGetClassDevsW")
	procEnumDeviceInterfaces     = setupapi.NewProc("SetupDiEnumDeviceInterfaces")
	procGetDeviceInterfaceDetail = setupapi.NewProc("SetupDiGetDeviceInterfaceDetailW")
	procDestroyDeviceInfoList    = setupapi.NewProc("SetupDiDestroyDeviceInfoList")
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procDeviceIoControl          = kernel32.NewProc("DeviceIoControl")
)

type deviceInterfaceData struct {
	Size     uint32
	Class    syscall.GUID
	Flags    uint32
	Reserved uintptr
}

// Driver injects input through the remview-hid virtual keyboard and mouse driver.
// Opening it requires SYSTEM or Administrator rights, which the driver's security descriptor enforces.
type Driver struct{ handle syscall.Handle }

func OpenDriver() (*Driver, error) {
	set, _, err := procGetClassDevs.Call(uintptr(unsafe.Pointer(&guidRemViewHID)), 0, 0, digcfPresent|digcfDeviceInterface)
	if set == uintptr(syscall.InvalidHandle) {
		return nil, fmt.Errorf("enumerate remview-hid: %w", err)
	}
	defer procDestroyDeviceInfoList.Call(set)
	data := deviceInterfaceData{Size: uint32(unsafe.Sizeof(deviceInterfaceData{}))}
	if r, _, err := procEnumDeviceInterfaces.Call(set, 0, uintptr(unsafe.Pointer(&guidRemViewHID)), 0, uintptr(unsafe.Pointer(&data))); r == 0 {
		return nil, fmt.Errorf("remview-hid device not found (driver not installed, or not running as Administrator): %w", err)
	}
	var need uint32
	procGetDeviceInterfaceDetail.Call(set, uintptr(unsafe.Pointer(&data)), 0, 0, uintptr(unsafe.Pointer(&need)), 0)
	if need < 6 {
		return nil, errors.New("remview-hid: no device interface detail")
	}
	buf := make([]byte, need)
	// cbSize is 8 on 64-bit Windows (4-byte size plus aligned wide-char path).
	*(*uint32)(unsafe.Pointer(&buf[0])) = 8
	if r, _, err := procGetDeviceInterfaceDetail.Call(set, uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&buf[0])), uintptr(need), 0, 0); r == 0 {
		return nil, fmt.Errorf("remview-hid interface detail: %w", err)
	}
	path := (*[1 << 16]uint16)(unsafe.Pointer(&buf[4]))[: (need-4)/2 : (need-4)/2]
	h, err := syscall.CreateFile(&path[0], syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, fmt.Errorf("open remview-hid: %w", err)
	}
	d := &Driver{handle: h}
	if status, err := d.Status(); err != nil || status != 1 {
		d.Close()
		if err == nil {
			err = fmt.Errorf("driver reports status 0x%08x", uint32(status))
		}
		return nil, fmt.Errorf("remview-hid is not running: %w", err)
	}
	return d, nil
}

// Status returns 1 when the virtual HID device is running, otherwise a driver-specific failure code.
func (d *Driver) Status() (int32, error) {
	var out [2]int32
	var returned uint32
	r, _, err := procDeviceIoControl.Call(uintptr(d.handle), ioctlGetStatus, 0, 0,
		uintptr(unsafe.Pointer(&out[0])), unsafe.Sizeof(out), uintptr(unsafe.Pointer(&returned)), 0)
	if r == 0 {
		return 0, err
	}
	return out[0], nil
}

func (d *Driver) submit(report []byte) error {
	var returned uint32
	r, _, err := procDeviceIoControl.Call(uintptr(d.handle), ioctlSubmitReport, uintptr(unsafe.Pointer(&report[0])),
		uintptr(len(report)), 0, 0, uintptr(unsafe.Pointer(&returned)), 0)
	if r == 0 {
		return fmt.Errorf("submit HID report: %w", err)
	}
	return nil
}

func (d *Driver) Mouse(buttons uint8, dx, dy int16, wheel, pan int8) error {
	return d.submit([]byte{reportMouse, buttons, byte(dx), byte(uint16(dx) >> 8), byte(dy), byte(uint16(dy) >> 8), byte(wheel), byte(pan)})
}

func (d *Driver) Keyboard(modifiers uint8, keys [15]byte) error {
	report := make([]byte, 17)
	report[0], report[1] = reportKeyboard, modifiers
	copy(report[2:], keys[:])
	return d.submit(report)
}

func (d *Driver) Close() error { return syscall.CloseHandle(d.handle) }
