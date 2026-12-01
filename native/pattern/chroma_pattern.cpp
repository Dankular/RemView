#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <shellscalingapi.h>

#include <cstdint>
#include <cstdio>
#include <cwchar>
#include <string>
#include <vector>

namespace {

constexpr int width = 640;
constexpr int height = 360;
constexpr DWORD pink = 0x00B43CC8;
constexpr DWORD green = 0x00287812;
constexpr wchar_t className[] = L"RemoteViewChromaPattern";
std::vector<DWORD> pixels(width * height);
std::wstring outputPrefix;
std::wstring monitorName;
RECT monitorBounds{};
bool monitorFound = false;

void fillPattern()
{
    for (int y = 0; y < height; ++y) {
        for (int x = 0; x < width; ++x) {
            DWORD color = 0x00606060;
            if (x >= 16 && x < 624 && y >= 16 && y < 344) {
                const int tile = (x - 16) / 204;
                const int local = (x - 16) % 204;
                if (local < 196) {
                    int parity = x;
                    if (tile == 1) {
                        parity = y;
                    } else if (tile == 2) {
                        parity = x + y;
                    }
                    color = parity % 2 == 0 ? pink : green;
                }
            }
            pixels[static_cast<size_t>(y) * width + x] = color;
        }
    }
}

BITMAPINFO bitmapInfo()
{
    BITMAPINFO info{};
    info.bmiHeader.biSize = sizeof(BITMAPINFOHEADER);
    info.bmiHeader.biWidth = width;
    info.bmiHeader.biHeight = -height;
    info.bmiHeader.biPlanes = 1;
    info.bmiHeader.biBitCount = 32;
    info.bmiHeader.biCompression = BI_RGB;
    info.bmiHeader.biSizeImage = width * height * sizeof(DWORD);
    return info;
}

bool writeAll(HANDLE file, const void* source, DWORD size)
{
    DWORD written = 0;
    return WriteFile(file, source, size, &written, nullptr) && written == size;
}

bool saveBitmap(const std::wstring& path, const void* data)
{
    const auto info = bitmapInfo();
    BITMAPFILEHEADER header{};
    header.bfType = 0x4D42;
    header.bfOffBits = sizeof(header) + sizeof(info.bmiHeader);
    header.bfSize = header.bfOffBits + info.bmiHeader.biSizeImage;
    const HANDLE file = CreateFileW(path.c_str(), GENERIC_WRITE, 0, nullptr, CREATE_NEW, FILE_ATTRIBUTE_NORMAL, nullptr);
    if (file == INVALID_HANDLE_VALUE) {
        return false;
    }
    const bool result = writeAll(file, &header, sizeof(header)) &&
                        writeAll(file, &info.bmiHeader, sizeof(info.bmiHeader)) &&
                        writeAll(file, data, info.bmiHeader.biSizeImage);
    CloseHandle(file);
    return result;
}

bool recordVisibleWindow(HWND window)
{
    POINT origin{};
    RECT bounds{};
    if (!ClientToScreen(window, &origin) || !GetClientRect(window, &bounds) ||
        bounds.right != width || bounds.bottom != height) {
        return false;
    }
    HDC display = GetDC(nullptr);
    if (!display) {
        return false;
    }
    HDC target = CreateCompatibleDC(display);
    const auto info = bitmapInfo();
    void* data = nullptr;
    HBITMAP image = CreateDIBSection(display, &info, DIB_RGB_COLORS, &data, nullptr, 0);
    bool result = false;
    if (target && image && data) {
        const HGDIOBJ previous = SelectObject(target, image);
        if (previous && previous != HGDI_ERROR) {
            if (BitBlt(target, 0, 0, width, height, display, origin.x, origin.y, SRCCOPY | CAPTUREBLT)) {
                GdiFlush();
                result = saveBitmap(outputPrefix + L"-screen.bmp", data);
            }
            SelectObject(target, previous);
        }
    }
    if (image) {
        DeleteObject(image);
    }
    if (target) {
        DeleteDC(target);
    }
    ReleaseDC(nullptr, display);
    return result;
}

LRESULT CALLBACK patternProc(HWND window, UINT message, WPARAM wParam, LPARAM lParam)
{
    switch (message) {
    case WM_PAINT: {
        PAINTSTRUCT paint{};
        HDC dc = BeginPaint(window, &paint);
        const auto info = bitmapInfo();
        SetDIBitsToDevice(dc, 0, 0, width, height, 0, 0, 0, height, pixels.data(), &info, DIB_RGB_COLORS);
        EndPaint(window, &paint);
        return 0;
    }
    case WM_TIMER:
        KillTimer(window, wParam);
        if (!outputPrefix.empty()) {
            const bool reference = saveBitmap(outputPrefix + L"-reference.bmp", pixels.data());
            const bool screen = recordVisibleWindow(window);
            std::printf("pid=%lu hwnd=%llu width=%d height=%d reference=%s screen=%s\n",
                        GetCurrentProcessId(),
                        static_cast<unsigned long long>(reinterpret_cast<std::uintptr_t>(window)),
                        width, height, reference ? "saved" : "failed", screen ? "saved" : "failed");
            std::fflush(stdout);
        }
        return 0;
    case WM_DESTROY:
        PostQuitMessage(0);
        return 0;
    default:
        return DefWindowProcW(window, message, wParam, lParam);
    }
}

BOOL CALLBACK selectMonitor(HMONITOR monitor, HDC, LPRECT, LPARAM)
{
    MONITORINFOEXW info{};
    info.cbSize = sizeof(info);
    if (!GetMonitorInfoW(monitor, &info)) {
        return TRUE;
    }
    if ((!monitorName.empty() && _wcsicmp(monitorName.c_str(), info.szDevice) == 0) ||
        (monitorName.empty() && (info.dwFlags & MONITORINFOF_PRIMARY))) {
        monitorFound = true;
        monitorBounds = info.rcWork;
        return FALSE;
    }
    return TRUE;
}

}  // namespace

int wmain(int argc, wchar_t** argv)
{
    for (int i = 1; i < argc; ++i) {
        if (i + 1 < argc && std::wcscmp(argv[i], L"--evidence") == 0) {
            outputPrefix = argv[++i];
        } else if (i + 1 < argc && std::wcscmp(argv[i], L"--monitor") == 0) {
            monitorName = argv[++i];
        } else {
            std::fwprintf(stderr, L"usage: remview-pattern [--monitor <GDI display>] [--evidence <new file prefix>]\n");
            return 2;
        }
    }
    if (!SetProcessDpiAwarenessContext(DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2)) {
        std::fwprintf(stderr, L"could not set pixel-accurate Windows DPI awareness\n");
        return 1;
    }
    EnumDisplayMonitors(nullptr, nullptr, selectMonitor, 0);
    if (!monitorFound) {
        std::fwprintf(stderr, L"requested display was not found\n");
        return 1;
    }
    fillPattern();
    HINSTANCE instance = GetModuleHandleW(nullptr);
    WNDCLASSEXW application{};
    application.cbSize = sizeof(application);
    application.hInstance = instance;
    application.lpfnWndProc = patternProc;
    application.lpszClassName = className;
    application.hCursor = LoadCursorW(nullptr, MAKEINTRESOURCEW(32512));
    if (!RegisterClassExW(&application)) {
        return 1;
    }

    constexpr DWORD style = WS_OVERLAPPED | WS_CAPTION | WS_SYSMENU;
    constexpr DWORD exStyle = WS_EX_TOPMOST;
    RECT size{0, 0, width, height};
    POINT center{(monitorBounds.left + monitorBounds.right) / 2,
                 (monitorBounds.top + monitorBounds.bottom) / 2};
    auto monitor = MonitorFromPoint(center, MONITOR_DEFAULTTONEAREST);
    UINT dpiX = 96, dpiY = 96;
    GetDpiForMonitor(monitor, MDT_EFFECTIVE_DPI, &dpiX, &dpiY);
    if (!AdjustWindowRectExForDpi(&size, style, FALSE, exStyle, dpiX)) {
        return 1;
    }
    const int windowWidth = size.right - size.left;
    const int windowHeight = size.bottom - size.top;
    if (windowWidth > monitorBounds.right - monitorBounds.left ||
        windowHeight > monitorBounds.bottom - monitorBounds.top) {
        std::fwprintf(stderr, L"the selected monitor is smaller than the pixel-accurate fixture window\n");
        return 1;
    }
    HWND window = CreateWindowExW(exStyle, className, L"RemoteView Chroma 4:4:4 | 1:1 pixel fixture",
                                  style, center.x - windowWidth / 2, center.y - windowHeight / 2,
                                  windowWidth, windowHeight, nullptr, nullptr, instance, nullptr);
    if (!window) {
        return 1;
    }
    ShowWindow(window, SW_SHOWNOACTIVATE);
    UpdateWindow(window);
    if (!outputPrefix.empty()) {
        SetTimer(window, 1, 500, nullptr);
    }
    MSG message{};
    while (GetMessageW(&message, nullptr, 0, 0) > 0) {
        TranslateMessage(&message);
        DispatchMessageW(&message);
    }
    return 0;
}
