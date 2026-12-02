#pragma once

#include <d3d11_4.h>
#include <dxgi1_6.h>
#include <wrl/client.h>

#include <stdexcept>
#include <string>
#include <vector>

namespace remview {
using Microsoft::WRL::ComPtr;

class DxError : public std::runtime_error {
public:
    DxError(const char* operation, HRESULT result);
    HRESULT result;
};

void checkDx(HRESULT result, const char* operation);
bool sameLuid(LUID first, LUID second);
LUID deviceLuid(ID3D11Device& device);

struct Monitor {
    std::wstring name;
    std::wstring targetPath;
    LUID sourceAdapter;
    LUID targetAdapter;
    DISPLAYCONFIG_RATIONAL refreshRate;
};

std::vector<Monitor> activeMonitors();

class FrameLease {
public:
    explicit FrameLease(IDXGIOutputDuplication& duplication, UINT timeoutMs = 5);
    ~FrameLease();
    FrameLease(const FrameLease&) = delete;
    FrameLease& operator=(const FrameLease&) = delete;

    void release();
    ComPtr<ID3D11Texture2D> texture;
    DXGI_OUTDUPL_FRAME_INFO info{};

private:
    IDXGIOutputDuplication* owner_ = nullptr;
};

class DxgiCapture {
public:
    explicit DxgiCapture(const Monitor& monitor);
    ComPtr<ID3D11Device> device;
    ComPtr<ID3D11DeviceContext> context;
    ComPtr<IDXGIOutputDuplication> duplication;
    DXGI_OUTDUPL_DESC description{};
    LUID adapterLuid{};
    UINT vendorId = 0; // PCI vendor of the adapter that owns the duplicated output.
    DXGI_COLOR_SPACE_TYPE colorSpace = DXGI_COLOR_SPACE_RGB_FULL_G22_NONE_P709;
};
}
