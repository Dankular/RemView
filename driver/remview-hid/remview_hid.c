// RemView virtual keyboard + mouse: UMDF 2 driver exposing a VHF device.
#include <windows.h>
#include <wdf.h>
#include <vhf.h>
#include "remview_hid.h"

#include <stdio.h>
static void Log(const char *what, long status)
{
    char line[160];
    _snprintf_s(line, sizeof line, _TRUNCATE, "remview-hid: %s: 0x%08lx", what, status);
    OutputDebugStringA(line);
}
#define CHECK(call) do { NTSTATUS _s = (call); Log(#call, _s); if (!NT_SUCCESS(_s)) return _s; } while (0)
#define STEP(n, call) do { NTSTATUS _s = (call); Log(#call, _s); if (!NT_SUCCESS(_s)) return (NTSTATUS)(0xC0DE0000u | ((n) << 12) | ((ULONG)_s & 0xFFF)); } while (0)

static UCHAR g_descriptor[] = {
    // Mouse, report ID 1
    0x05,0x01, 0x09,0x02, 0xA1,0x01, 0x85,REMVIEW_REPORT_MOUSE,
      0x09,0x01, 0xA1,0x00,
        0x05,0x09, 0x19,0x01, 0x29,0x05, 0x15,0x00, 0x25,0x01, 0x95,0x05, 0x75,0x01, 0x81,0x02,
        0x95,0x01, 0x75,0x03, 0x81,0x03,
        0x05,0x01, 0x09,0x30, 0x09,0x31, 0x16,0x01,0x80, 0x26,0xFF,0x7F, 0x75,0x10, 0x95,0x02, 0x81,0x06,
        0x09,0x38, 0x15,0x81, 0x25,0x7F, 0x75,0x08, 0x95,0x01, 0x81,0x06,
        0x05,0x0C, 0x0A,0x38,0x02, 0x15,0x81, 0x25,0x7F, 0x75,0x08, 0x95,0x01, 0x81,0x06,
      0xC0,
    0xC0,
    // Keyboard, report ID 2: 8 modifier bits + 120-bit key bitmap
    0x05,0x01, 0x09,0x06, 0xA1,0x01, 0x85,REMVIEW_REPORT_KEYBOARD,
      0x05,0x07, 0x19,0xE0, 0x29,0xE7, 0x15,0x00, 0x25,0x01, 0x75,0x01, 0x95,0x08, 0x81,0x02,
      0x05,0x07, 0x19,0x00, 0x29,0x77, 0x15,0x00, 0x25,0x01, 0x75,0x01, 0x95,0x78, 0x81,0x02,
    0xC0,
};

typedef struct _DEVICE_CONTEXT {
    VHFHANDLE Vhf;
    WDFWORKITEM StartItem;
    volatile LONG StartStatus;   // 0 = not started yet, otherwise the NTSTATUS-coded result (0x00000001 = running)
    LONG Queued;
    volatile LONG Detail;        // full status of the step that failed
} DEVICE_CONTEXT, *PDEVICE_CONTEXT;
WDF_DECLARE_CONTEXT_TYPE_WITH_NAME(DEVICE_CONTEXT, GetDeviceContext)

static VOID EvtIoDeviceControl(WDFQUEUE Queue, WDFREQUEST Request, size_t OutLen, size_t InLen, ULONG Code)
{
    PDEVICE_CONTEXT ctx = GetDeviceContext(WdfIoQueueGetDevice(Queue));
    NTSTATUS status = STATUS_INVALID_DEVICE_REQUEST;
    if (Code == IOCTL_REMVIEW_GET_STATUS) {
        PVOID out = NULL; size_t n = 0;
        status = OutLen >= 2 * sizeof(LONG) ? WdfRequestRetrieveOutputBuffer(Request, 2 * sizeof(LONG), &out, &n) : STATUS_BUFFER_TOO_SMALL;
        if (NT_SUCCESS(status)) { ((LONG *)out)[0] = ctx->StartStatus; ((LONG *)out)[1] = ctx->Detail; WdfRequestSetInformation(Request, 2 * sizeof(LONG)); }
    } else if (Code == IOCTL_REMVIEW_SUBMIT_REPORT) {
        PVOID buf = NULL; size_t len = 0;
        status = WdfRequestRetrieveInputBuffer(Request, 2, &buf, &len);
        if (NT_SUCCESS(status)) {
            UCHAR id = ((PUCHAR)buf)[0];
            size_t want = id == REMVIEW_REPORT_MOUSE ? REMVIEW_MOUSE_REPORT_LEN
                        : id == REMVIEW_REPORT_KEYBOARD ? REMVIEW_KEYBOARD_REPORT_LEN : 0;
            if (want == 0 || len != want || InLen != want) status = STATUS_INVALID_PARAMETER;
            else if (ctx->StartStatus != 1) status = STATUS_DEVICE_NOT_READY;
            else {
                HID_XFER_PACKET packet = { (PUCHAR)buf, (ULONG)len, id };
                status = VhfReadReportSubmit(ctx->Vhf, &packet);
            }
        }
    }
    WdfRequestComplete(Request, status);
}

#define FAIL(n, st) do { ctx->Detail = (LONG)(st); ctx->StartStatus = (LONG)(0xC0DE0000u | ((n) << 12) | ((ULONG)(st) & 0xFFF)); Log("start failed", ctx->StartStatus); return; } while (0)

// Runs after the device has finished starting: a file handle on our own stack cannot be opened any earlier.
static VOID EvtStartVhf(WDFWORKITEM item)
{
    WDFDEVICE device = (WDFDEVICE)WdfWorkItemGetParentObject(item);
    PDEVICE_CONTEXT ctx = GetDeviceContext(device);
    ctx->StartStatus = 0x12;   // work item running
    WDFIOTARGET target;
    WDF_OBJECT_ATTRIBUTES targetAttrs;
    WDF_OBJECT_ATTRIBUTES_INIT(&targetAttrs);
    targetAttrs.ParentObject = device;
    NTSTATUS st = WdfIoTargetCreate(device, &targetAttrs, &target);
    if (!NT_SUCCESS(st)) FAIL(1, st);
    WDF_IO_TARGET_OPEN_PARAMS open;
    WDF_IO_TARGET_OPEN_PARAMS_INIT_OPEN_BY_FILE(&open, NULL);
    st = WdfIoTargetOpen(target, &open);
    if (!NT_SUCCESS(st)) FAIL(2, st);
    ctx->StartStatus = 0x13;   // target open
    VHF_CONFIG vc;
    VHF_CONFIG_INIT(&vc, WdfIoTargetWdmGetTargetFileHandle(target), (USHORT)sizeof(g_descriptor), g_descriptor);
    vc.VendorID = 0x1209;   // pid.codes open test VID
    vc.ProductID = 0x5256;
    vc.VersionNumber = 1;
    st = VhfCreate(&vc, &ctx->Vhf);
    if (!NT_SUCCESS(st)) FAIL(3, st);
    st = VhfStart(ctx->Vhf);
    if (!NT_SUCCESS(st)) FAIL(4, st);
    ctx->StartStatus = 1;
    Log("vhf running", 0);
}

static NTSTATUS EvtD0Entry(WDFDEVICE Device, WDF_POWER_DEVICE_STATE Prev)
{
    UNREFERENCED_PARAMETER(Prev);
    PDEVICE_CONTEXT ctx = GetDeviceContext(Device);
    ctx->StartStatus = 0x10;   // D0 entered
    if (InterlockedExchange(&ctx->Queued, 1) == 0) { WdfWorkItemEnqueue(ctx->StartItem); ctx->StartStatus = 0x11; }   // queued
    return STATUS_SUCCESS;
}

static NTSTATUS EvtDeviceAdd(WDFDRIVER Driver, PWDFDEVICE_INIT Init)
{
    UNREFERENCED_PARAMETER(Driver);
    WDF_PNPPOWER_EVENT_CALLBACKS pnp;
    WDF_PNPPOWER_EVENT_CALLBACKS_INIT(&pnp);
    pnp.EvtDeviceD0Entry = EvtD0Entry;
    WdfDeviceInitSetPnpPowerEventCallbacks(Init, &pnp);    WDF_OBJECT_ATTRIBUTES attrs;
    WDF_OBJECT_ATTRIBUTES_INIT_CONTEXT_TYPE(&attrs, DEVICE_CONTEXT);
    WDFDEVICE device;
    NTSTATUS status;
    CHECK(status = WdfDeviceCreate(&Init, &attrs, &device));

    WDF_IO_QUEUE_CONFIG qc;
    WDF_IO_QUEUE_CONFIG_INIT_DEFAULT_QUEUE(&qc, WdfIoQueueDispatchParallel);
    qc.EvtIoDeviceControl = EvtIoDeviceControl;
    CHECK(status = WdfIoQueueCreate(device, &qc, WDF_NO_OBJECT_ATTRIBUTES, WDF_NO_HANDLE));

    WDF_WORKITEM_CONFIG wc;
    WDF_WORKITEM_CONFIG_INIT(&wc, EvtStartVhf);
    WDF_OBJECT_ATTRIBUTES wa;
    WDF_OBJECT_ATTRIBUTES_INIT(&wa);
    wa.ParentObject = device;
    CHECK(status = WdfWorkItemCreate(&wc, &wa, &GetDeviceContext(device)->StartItem));

    CHECK(status = WdfDeviceCreateDeviceInterface(device, &GUID_DEVINTERFACE_REMVIEW_HID, NULL));
    return STATUS_SUCCESS;
}

__declspec(dllexport) NTSTATUS DriverEntry(PDRIVER_OBJECT DriverObject, PUNICODE_STRING RegistryPath)
{
    WDF_DRIVER_CONFIG cfg;
    WDF_DRIVER_CONFIG_INIT(&cfg, EvtDeviceAdd);
    return WdfDriverCreate(DriverObject, RegistryPath, WDF_NO_OBJECT_ATTRIBUTES, &cfg, WDF_NO_HANDLE);
}
