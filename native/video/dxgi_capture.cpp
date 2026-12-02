#include "dxgi_capture.h"

#include <algorithm>
#include <cstdio>
#include <utility>

namespace remview {
DxError::DxError(const char* operation, HRESULT code)
    : std::runtime_error([&] {
          char hex[16];
          std::snprintf(hex, sizeof(hex), "0x%08lX", static_cast<unsigned long>(code));
          return std::string(operation) + " failed with " + hex;
      }()), result(code) {}

void checkDx(HRESULT result, const char* operation) {
    if (FAILED(result)) throw DxError(operation, result);
}

bool sameLuid(LUID first, LUID second) {
    return first.LowPart == second.LowPart && first.HighPart == second.HighPart;
}

LUID deviceLuid(ID3D11Device& device) {
    ComPtr<IDXGIDevice> dxgiDevice;
    checkDx(device.QueryInterface(IID_PPV_ARGS(dxgiDevice.GetAddressOf())), "Query IDXGIDevice");
    ComPtr<IDXGIAdapter> adapter;
    checkDx(dxgiDevice->GetAdapter(adapter.GetAddressOf()), "Get D3D11 adapter");
    DXGI_ADAPTER_DESC description{};
    checkDx(adapter->GetDesc(&description), "Get D3D11 adapter description");
    return description.AdapterLuid;
}

std::vector<Monitor> activeMonitors() {
    for (int attempt = 0; attempt < 5; ++attempt) {
        UINT32 pathCount = 0;
        UINT32 modeCount = 0;
        const auto sizeStatus = GetDisplayConfigBufferSizes(QDC_ONLY_ACTIVE_PATHS, &pathCount, &modeCount);
        if (sizeStatus == ERROR_INSUFFICIENT_BUFFER) continue;
        checkDx(HRESULT_FROM_WIN32(sizeStatus), "Get display configuration size");
        std::vector<DISPLAYCONFIG_PATH_INFO> paths(pathCount);
        std::vector<DISPLAYCONFIG_MODE_INFO> modes(modeCount);
        const auto queryStatus = QueryDisplayConfig(QDC_ONLY_ACTIVE_PATHS, &pathCount, paths.data(),
                                                    &modeCount, modes.data(), nullptr);
        if (queryStatus == ERROR_INSUFFICIENT_BUFFER) continue;
        checkDx(HRESULT_FROM_WIN32(queryStatus), "Query active displays");
        paths.resize(pathCount);
        std::vector<Monitor> monitors;
        for (const auto& path : paths) {
            DISPLAYCONFIG_SOURCE_DEVICE_NAME source{};
            source.header = {DISPLAYCONFIG_DEVICE_INFO_GET_SOURCE_NAME, sizeof(source),
                             path.sourceInfo.adapterId, path.sourceInfo.id};
            if (DisplayConfigGetDeviceInfo(&source.header) != ERROR_SUCCESS) continue;
            DISPLAYCONFIG_TARGET_DEVICE_NAME target{};
            target.header = {DISPLAYCONFIG_DEVICE_INFO_GET_TARGET_NAME, sizeof(target),
                             path.targetInfo.adapterId, path.targetInfo.id};
            if (DisplayConfigGetDeviceInfo(&target.header) != ERROR_SUCCESS) continue;
            const auto alreadyListed = std::find_if(monitors.begin(), monitors.end(), [&](const Monitor& entry) {
                return entry.name == source.viewGdiDeviceName && sameLuid(entry.sourceAdapter, path.sourceInfo.adapterId);
            });
            if (alreadyListed == monitors.end()) {
                monitors.push_back({source.viewGdiDeviceName, target.monitorDevicePath,
                                    path.sourceInfo.adapterId, path.targetInfo.adapterId, path.targetInfo.refreshRate});
            }
        }
        return monitors;
    }
    throw DxError("Query active displays", HRESULT_FROM_WIN32(ERROR_RETRY));
}

FrameLease::FrameLease(IDXGIOutputDuplication& duplication, UINT timeoutMs) {
    ComPtr<IDXGIResource> resource;
    const HRESULT result = duplication.AcquireNextFrame(timeoutMs, &info, resource.GetAddressOf());
    if (result == DXGI_ERROR_WAIT_TIMEOUT) return;
    checkDx(result, "Acquire desktop frame");
    owner_ = &duplication;
    const HRESULT textureResult = resource.As(&texture);
    if (FAILED(textureResult)) {
        release();
        checkDx(textureResult, "Query desktop texture");
    }
}

FrameLease::~FrameLease() {
    if (owner_) owner_->ReleaseFrame();
}

void FrameLease::release() {
    if (!owner_) return;
    texture.Reset();
    auto* duplication = std::exchange(owner_, nullptr);
    checkDx(duplication->ReleaseFrame(), "Release desktop frame");
}

DxgiCapture::DxgiCapture(const Monitor& monitor) {
    ComPtr<IDXGIFactory4> factory;
    checkDx(CreateDXGIFactory1(IID_PPV_ARGS(factory.GetAddressOf())), "Create DXGI factory");
    ComPtr<IDXGIAdapter1> adapter;
    ComPtr<IDXGIOutput> selected;
    DXGI_ADAPTER_DESC1 adapterDescription{};
    for (UINT adapterIndex = 0; ; ++adapterIndex) {
        ComPtr<IDXGIAdapter1> candidate;
        const auto adapterStatus = factory->EnumAdapters1(adapterIndex, candidate.GetAddressOf());
        if (adapterStatus == DXGI_ERROR_NOT_FOUND) break;
        checkDx(adapterStatus, "Enumerate DXGI adapters");
        DXGI_ADAPTER_DESC1 candidateDescription{};
        checkDx(candidate->GetDesc1(&candidateDescription), "Describe DXGI adapter");
        for (UINT outputIndex = 0; ; ++outputIndex) {
            ComPtr<IDXGIOutput> output;
            const HRESULT result = candidate->EnumOutputs(outputIndex, output.GetAddressOf());
            if (result == DXGI_ERROR_NOT_FOUND) break;
            checkDx(result, "Enumerate adapter output");
            DXGI_OUTPUT_DESC outputDescription{};
            checkDx(output->GetDesc(&outputDescription), "Describe adapter output");
            if (outputDescription.AttachedToDesktop && _wcsicmp(outputDescription.DeviceName, monitor.name.c_str()) == 0) {
                selected = std::move(output);
                adapter = std::move(candidate);
                adapterDescription = candidateDescription;
                break;
            }
        }
        if (selected) break;
    }
    if (!selected) throw DxError("Find selected DXGI output", DXGI_ERROR_NOT_FOUND);
    // Indirect displays can have a display-config LUID distinct from the DXGI output's rendering adapter.
    // DuplicateOutput must receive a device made on the adapter that actually exposes the matching output.
    std::fprintf(stderr, "Display configuration source LUID %08lX:%08lX, target LUID %08lX:%08lX, target %ls\n",
                 static_cast<unsigned long>(monitor.sourceAdapter.HighPart), static_cast<unsigned long>(monitor.sourceAdapter.LowPart),
                 static_cast<unsigned long>(monitor.targetAdapter.HighPart), static_cast<unsigned long>(monitor.targetAdapter.LowPart),
                 monitor.targetPath.c_str());
    if ((adapterDescription.VendorId != 0x8086 && adapterDescription.VendorId != 0x10DE) ||
        (adapterDescription.Flags & DXGI_ADAPTER_FLAG_SOFTWARE)) {
        throw std::runtime_error("The selected DXGI output requires an Intel or NVIDIA hardware adapter for this profile");
    }
    vendorId = adapterDescription.VendorId;
    adapterLuid = adapterDescription.AdapterLuid;

    ComPtr<IDXGIOutput6> output6;
    if (SUCCEEDED(selected.As(&output6))) {
        DXGI_OUTPUT_DESC1 colorDescription{};
        checkDx(output6->GetDesc1(&colorDescription), "Read display color space");
        colorSpace = colorDescription.ColorSpace;
    }
    if (colorSpace != DXGI_COLOR_SPACE_RGB_FULL_G22_NONE_P709) {
        throw std::runtime_error("The selected display must be in SDR RGB BT.709 mode");
    }
    constexpr D3D_FEATURE_LEVEL featureLevels[]{D3D_FEATURE_LEVEL_11_1, D3D_FEATURE_LEVEL_11_0};
    checkDx(D3D11CreateDevice(adapter.Get(), D3D_DRIVER_TYPE_UNKNOWN, nullptr,
                             D3D11_CREATE_DEVICE_BGRA_SUPPORT | D3D11_CREATE_DEVICE_VIDEO_SUPPORT,
                             featureLevels, ARRAYSIZE(featureLevels), D3D11_SDK_VERSION,
                             device.GetAddressOf(), nullptr, context.GetAddressOf()), "Create monitor D3D11 device");
    if (!sameLuid(deviceLuid(*device.Get()), adapterLuid)) throw std::runtime_error("Capture adapter LUID changed");
    ComPtr<ID3D11Multithread> multithread;
    checkDx(context.As(&multithread), "Query D3D11 multithread protection");
    multithread->SetMultithreadProtected(TRUE);

    ComPtr<IDXGIOutput5> output5;
    if (SUCCEEDED(selected.As(&output5))) {
        const DXGI_FORMAT formats[]{DXGI_FORMAT_B8G8R8A8_UNORM};
        const HRESULT result = output5->DuplicateOutput1(device.Get(), 0, ARRAYSIZE(formats), formats,
                                                        duplication.GetAddressOf());
        if (result != DXGI_ERROR_UNSUPPORTED) checkDx(result, "Duplicate selected output (BGRA)");
    }
    if (!duplication) {
        ComPtr<IDXGIOutput1> output1;
        checkDx(selected.As(&output1), "Query IDXGIOutput1");
        checkDx(output1->DuplicateOutput(device.Get(), duplication.GetAddressOf()), "Duplicate selected SDR output");
    }
    duplication->GetDesc(&description);
}
}
