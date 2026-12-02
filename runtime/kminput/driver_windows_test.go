package kminput

import "testing"

func ctlCode(deviceType, function, method, access uint32) uint32 {
	return deviceType<<16 | access<<14 | function<<2 | method
}

// The driver header defines the IOCTLs with CTL_CODE; a wrong constant here fails with "Incorrect function".
func TestIOCTLCodesMatchDriverHeader(t *testing.T) {
	const fileDeviceUnknown, methodBuffered, fileReadAccess, fileWriteAccess = 0x22, 0, 1, 2
	if got := ctlCode(fileDeviceUnknown, 0x800, methodBuffered, fileWriteAccess); got != ioctlSubmitReport {
		t.Errorf("submit: have %#x, CTL_CODE gives %#x", uint32(ioctlSubmitReport), got)
	}
	if got := ctlCode(fileDeviceUnknown, 0x801, methodBuffered, fileReadAccess); got != ioctlGetStatus {
		t.Errorf("status: have %#x, CTL_CODE gives %#x", uint32(ioctlGetStatus), got)
	}
}

func TestHIDUsageMap(t *testing.T) {
	for _, c := range []struct {
		scan     uint32
		ext      bool
		want     uint8
		describe string
	}{{0x1E, false, 0x04, "A"}, {0x39, false, 0x2C, "Space"}, {0x2A, false, 0xE1, "LShift"}, {0x1D, true, 0xE4, "RCtrl"},
		{0x48, true, 0x52, "Up"}, {0x48, false, 0x60, "Keypad 8"}, {0x58, false, 0x45, "F12"}, {0x5B, true, 0xE3, "LWin"}} {
		if got := hidUsage(0, c.scan, c.ext); got != c.want {
			t.Errorf("%s: scan %#x gives usage %#x, want %#x", c.describe, c.scan, got, c.want)
		}
	}
}
