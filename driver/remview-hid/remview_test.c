// Moves the cursor in a circle through the driver, then taps and releases a key.
#include <windows.h>
#include <setupapi.h>
#include <stdio.h>
#include <math.h>
#include "remview_hid.h"
#pragma comment(lib, "setupapi.lib")
#pragma comment(lib, "user32.lib")

static HANDLE openDevice(void) {
    HDEVINFO set = SetupDiGetClassDevsW(&GUID_DEVINTERFACE_REMVIEW_HID, NULL, NULL, DIGCF_PRESENT | DIGCF_DEVICEINTERFACE);
    SP_DEVICE_INTERFACE_DATA ifd = { sizeof(ifd) };
    if (!SetupDiEnumDeviceInterfaces(set, NULL, &GUID_DEVINTERFACE_REMVIEW_HID, 0, &ifd)) return INVALID_HANDLE_VALUE;
    DWORD need = 0; SetupDiGetDeviceInterfaceDetailW(set, &ifd, NULL, 0, &need, NULL);
    SP_DEVICE_INTERFACE_DETAIL_DATA_W *d = malloc(need); d->cbSize = sizeof(*d);
    SetupDiGetDeviceInterfaceDetailW(set, &ifd, d, need, NULL, NULL);
    HANDLE h = CreateFileW(d->DevicePath, GENERIC_READ | GENERIC_WRITE, FILE_SHARE_READ | FILE_SHARE_WRITE, NULL, OPEN_EXISTING, 0, NULL);
    free(d); SetupDiDestroyDeviceInfoList(set); return h;
}

static volatile LONG g_wheel, g_hwheel, g_moves; static volatile LONGLONG g_lastMove;
static LRESULT CALLBACK mouseHook(int code, WPARAM w, LPARAM l) {
    if (code == HC_ACTION) {
        MSLLHOOKSTRUCT *m = (MSLLHOOKSTRUCT *)l;
        if (w == WM_MOUSEWHEEL)  g_wheel  += (short)HIWORD(m->mouseData);
        if (w == WM_MOUSEHWHEEL) g_hwheel += (short)HIWORD(m->mouseData);
        if (w == WM_MOUSEMOVE) { LARGE_INTEGER q; QueryPerformanceCounter(&q); g_lastMove = q.QuadPart; g_moves++; }
    }
    return CallNextHookEx(NULL, code, w, l);
}
static void pump(int ms) { DWORD end = GetTickCount() + ms; MSG msg; while (GetTickCount() < end) { while (PeekMessageW(&msg, NULL, 0, 0, PM_REMOVE)) DispatchMessageW(&msg); Sleep(1); } }
static BOOL submit(HANDLE h, void *buf, DWORD len) {
    DWORD ret; return DeviceIoControl(h, IOCTL_REMVIEW_SUBMIT_REPORT, buf, len, NULL, 0, &ret, NULL);
}
int main(void) {
    HANDLE h = openDevice();
    if (h == INVALID_HANDLE_VALUE) { printf("device not found (error %lu)\n", GetLastError()); return 1; }
    LONG st = 0, det[2] = {0, 0}; DWORD got = 0;
    if (!DeviceIoControl(h, IOCTL_REMVIEW_GET_STATUS, NULL, 0, det, sizeof det, &got, NULL)) printf("status ioctl error %lu\n", GetLastError());
    st = det[0];
    printf("detail status: 0x%08lx\n", (unsigned long)det[1]);
    printf("driver status: 0x%08lx (1 = VHF running)\n", (unsigned long)st);
    if (st != 1) return 3;
    POINT a, b; GetCursorPos(&a);
    int px = 0, py = 0; LONG minx = a.x, maxx = a.x, miny = a.y, maxy = a.y;
    for (int i = 0; i <= 120; i++) {                         // one circle, radius 100 px
        int x = (int)(100 * sin(i * 6.2831853 / 120)), y = (int)(100 * (1 - cos(i * 6.2831853 / 120)));
        short dx = (short)(x - px), dy = (short)(y - py); px = x; py = y;
        UCHAR r[REMVIEW_MOUSE_REPORT_LEN] = { REMVIEW_REPORT_MOUSE, 0, (UCHAR)dx, (UCHAR)(dx >> 8), (UCHAR)dy, (UCHAR)(dy >> 8), 0, 0 };
        if (!submit(h, r, sizeof r)) { printf("submit failed (error %lu)\n", GetLastError()); return 2; }
        Sleep(8);
        { POINT c; GetCursorPos(&c); if (c.x < minx) minx = c.x; if (c.x > maxx) maxx = c.x; if (c.y < miny) miny = c.y; if (c.y > maxy) maxy = c.y; }
    }
    Sleep(100); GetCursorPos(&b);
    printf("cursor extent during circle: x %ld..%ld  y %ld..%ld\n", minx, maxx, miny, maxy);
    printf("cursor start (%ld,%ld) end (%ld,%ld) -- a full circle ends near the start\n", a.x, a.y, b.x, b.y);

    HHOOK hook = SetWindowsHookExW(WH_MOUSE_LL, mouseHook, GetModuleHandleW(NULL), 0);
    // Wheel (+3 up) and pan (+2 right)
    { UCHAR w[REMVIEW_MOUSE_REPORT_LEN] = { REMVIEW_REPORT_MOUSE, 0, 0, 0, 0, 0, 3, 2 }; submit(h, w, sizeof w); }
    pump(150);
    printf("wheel: vertical=%ld horizontal=%ld  (%s; one notch = 120)\n", g_wheel, g_hwheel, g_wheel > 0 && g_hwheel > 0 ? "PASS" : "FAIL");
    // Latency: 300 single-pixel moves, QPC at submit vs low-level hook callback
    { LARGE_INTEGER f, q0; QueryPerformanceFrequency(&f); double samples[300]; int n = 0;
      for (int i = 0; i < 300; i++) {
          UCHAR r[REMVIEW_MOUSE_REPORT_LEN] = { REMVIEW_REPORT_MOUSE, 0, (UCHAR)((i & 1) ? 0xFF : 1), (UCHAR)((i & 1) ? 0xFF : 0), 0, 0, 0, 0 };
          LONG before = g_moves; QueryPerformanceCounter(&q0); submit(h, r, sizeof r);
          DWORD end = GetTickCount() + 50; MSG msg;
          while (g_moves == before && GetTickCount() < end) { while (PeekMessageW(&msg, NULL, 0, 0, PM_REMOVE)) DispatchMessageW(&msg); }
          if (g_moves != before) samples[n++] = (double)(g_lastMove - q0.QuadPart) * 1000.0 / f.QuadPart;
          Sleep(3);
      }
      for (int i = 1; i < n; i++) { double v = samples[i]; int j = i - 1; while (j >= 0 && samples[j] > v) { samples[j + 1] = samples[j]; j--; } samples[j + 1] = v; }
      if (n) printf("latency submit->OS mouse event: n=%d p50=%.2f ms p95=%.2f ms max=%.2f ms\n", n, samples[n / 2], samples[n * 95 / 100], samples[n - 1]);
      else printf("latency: no events seen\n"); }
    UnhookWindowsHookEx(hook);
    UCHAR k[REMVIEW_KEYBOARD_REPORT_LEN] = { REMVIEW_REPORT_KEYBOARD };
    k[2 + 0x04 / 8] |= 1 << (0x04 % 8);                       // usage 0x04 = 'a'
    submit(h, k, sizeof k); Sleep(50);
    int aDown = (GetAsyncKeyState('A') & 0x8000) != 0;
    memset(k + 1, 0, sizeof k - 1); submit(h, k, sizeof k); Sleep(50);
    int aUp = (GetAsyncKeyState('A') & 0x8000) == 0;
    printf("key 'a': down seen=%d, released=%d  (%s)\n", aDown, aUp, aDown && aUp ? "PASS" : "FAIL");

    // Left button: held, then released (the cursor sits on this console, so the click is harmless).
    UCHAR m[REMVIEW_MOUSE_REPORT_LEN] = { REMVIEW_REPORT_MOUSE, 1 };
    submit(h, m, sizeof m); Sleep(50);
    int lDown = (GetAsyncKeyState(VK_LBUTTON) & 0x8000) != 0;
    m[1] = 0; submit(h, m, sizeof m); Sleep(50);
    int lUp = (GetAsyncKeyState(VK_LBUTTON) & 0x8000) == 0;
    printf("left button: down seen=%d, released=%d  (%s)\n", lDown, lUp, lDown && lUp ? "PASS" : "FAIL");

    // Modifier: left shift is bit 1 of the modifier byte.
    UCHAR s[REMVIEW_KEYBOARD_REPORT_LEN] = { REMVIEW_REPORT_KEYBOARD, 0x02 };
    submit(h, s, sizeof s); Sleep(50);
    int sDown = (GetAsyncKeyState(VK_LSHIFT) & 0x8000) != 0;
    s[1] = 0; submit(h, s, sizeof s); Sleep(50);
    int sUp = (GetAsyncKeyState(VK_LSHIFT) & 0x8000) == 0;
    printf("left shift: down seen=%d, released=%d  (%s)\n", sDown, sUp, sDown && sUp ? "PASS" : "FAIL");
    CloseHandle(h); return 0;
}
