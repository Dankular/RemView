// Shared between the driver and user-mode clients.
#pragma once
#include <initguid.h>

// Device interface: {3d9f1b6e-6a1c-4d47-9a52-7e0c5f2b8a11}
DEFINE_GUID(GUID_DEVINTERFACE_REMVIEW_HID,
    0x3d9f1b6e, 0x6a1c, 0x4d47, 0x9a, 0x52, 0x7e, 0x0c, 0x5f, 0x2b, 0x8a, 0x11);

// Input buffer: a complete HID input report whose first byte is the report ID.
#define IOCTL_REMVIEW_SUBMIT_REPORT \
    CTL_CODE(FILE_DEVICE_UNKNOWN, 0x800, METHOD_BUFFERED, FILE_WRITE_ACCESS)

// out: LONG, 1 = VHF running, 0xC0DExyyy = failed at step x
#define IOCTL_REMVIEW_GET_STATUS \
    CTL_CODE(FILE_DEVICE_UNKNOWN, 0x801, METHOD_BUFFERED, FILE_READ_ACCESS)

#define REMVIEW_REPORT_MOUSE    1   // id, buttons, i16 dx, i16 dy, i8 wheel, i8 pan   (8 bytes)
#define REMVIEW_REPORT_KEYBOARD 2   // id, modifiers, 15-byte key bitmap (usages 0x00-0x77) (17 bytes)
#define REMVIEW_MOUSE_REPORT_LEN    8
#define REMVIEW_KEYBOARD_REPORT_LEN 17
