#include "presenter.h"
#include <cstdio>

namespace remview {
namespace {
LRESULT CALLBACK windowProc(HWND hwnd, UINT msg, WPARAM wp, LPARAM lp) {
    if (msg == WM_DESTROY) { PostQuitMessage(0); return 0; }
    return DefWindowProcW(hwnd, msg, wp, lp);
}
}

Presenter::Presenter(ID3D11Texture2D& texture, UINT width, UINT height, UINT fps) {
    ComPtr<ID3D11Device> d3d;
    texture.GetDevice(d3d.GetAddressOf());
    ComPtr<ID3D11DeviceContext> immediate;
    d3d->GetImmediateContext(immediate.GetAddressOf());
    checkDx(d3d.As(&device_), "Get decoder DXGI device");
    checkDx(d3d.As(&video_), "Get decoder video device");
    checkDx(immediate.As(&context_), "Get decoder video context");
    ComPtr<IDXGIAdapter> adapter;
    checkDx(device_->GetAdapter(adapter.GetAddressOf()), "Get decoder adapter");
    ComPtr<IDXGIFactory2> factory;
    checkDx(adapter->GetParent(IID_PPV_ARGS(factory.GetAddressOf())), "Get presentation factory");

    WNDCLASSW cls{};
    cls.hInstance = GetModuleHandleW(nullptr);
    cls.lpfnWndProc = windowProc;
    cls.lpszClassName = L"RemViewNativePlayback";
    cls.hCursor = LoadCursor(nullptr, IDC_ARROW);
    if (!RegisterClassW(&cls) && GetLastError() != ERROR_CLASS_ALREADY_EXISTS)
        throw DxError("Register viewer window", HRESULT_FROM_WIN32(GetLastError()));
    window_.reset(CreateWindowW(cls.lpszClassName, L"RemoteView", WS_OVERLAPPEDWINDOW,
                                CW_USEDEFAULT, CW_USEDEFAULT, static_cast<int>(width), static_cast<int>(height),
                                nullptr, nullptr, cls.hInstance, nullptr));
    if (!window_) throw DxError("Create viewer window", HRESULT_FROM_WIN32(GetLastError()));
    DXGI_SWAP_CHAIN_DESC1 swap{};
    swap.Width = width;
    swap.Height = height;
    swap.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
    swap.SampleDesc.Count = 1;
    swap.BufferUsage = DXGI_USAGE_RENDER_TARGET_OUTPUT;
    swap.BufferCount = 2;
    swap.Flags = DXGI_SWAP_CHAIN_FLAG_FRAME_LATENCY_WAITABLE_OBJECT;
    swap.SwapEffect = DXGI_SWAP_EFFECT_FLIP_DISCARD;
    checkDx(factory->CreateSwapChainForHwnd(d3d.Get(), window_.get(), &swap, nullptr, nullptr, swap_.GetAddressOf()),
            "Create flip-model presentation swap chain");
    ComPtr<IDXGISwapChain2> paced;
    checkDx(swap_.As(&paced), "Get waitable swap chain");
    checkDx(paced->SetMaximumFrameLatency(1), "Limit presentation queue");
    frameReady_.reset(paced->GetFrameLatencyWaitableObject());
    if (!frameReady_) throw std::runtime_error("Waitable swap chain returned no frame event");

    D3D11_VIDEO_PROCESSOR_CONTENT_DESC content{};
    content.InputFrameFormat = D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE;
    content.InputFrameRate = content.OutputFrameRate = {fps, 1};
    content.InputWidth = content.OutputWidth = width;
    content.InputHeight = content.OutputHeight = height;
    content.Usage = D3D11_VIDEO_USAGE_OPTIMAL_SPEED;
    checkDx(video_->CreateVideoProcessorEnumerator(&content, enumerator_.GetAddressOf()), "Create display video enumerator");
    checkDx(video_->CreateVideoProcessor(enumerator_.Get(), 0, processor_.GetAddressOf()), "Create display video processor");
    context_->VideoProcessorSetStreamFrameFormat(processor_.Get(), 0, D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE);
    context_->VideoProcessorSetStreamAutoProcessingMode(processor_.Get(), 0, FALSE);
    context_->VideoProcessorSetStreamColorSpace1(processor_.Get(), 0, DXGI_COLOR_SPACE_YCBCR_STUDIO_G22_LEFT_P709);
    context_->VideoProcessorSetOutputColorSpace1(processor_.Get(), DXGI_COLOR_SPACE_RGB_FULL_G22_NONE_P709);
    D3D11_VIDEO_PROCESSOR_CAPS caps{};
    if (SUCCEEDED(enumerator_->GetVideoProcessorCaps(&caps)) &&
        (caps.FilterCaps & D3D11_VIDEO_PROCESSOR_FILTER_CAPS_EDGE_ENHANCEMENT)) {
        if (SUCCEEDED(enumerator_->GetVideoProcessorFilterRange(D3D11_VIDEO_PROCESSOR_FILTER_EDGE_ENHANCEMENT,
                                                                &detailRange_))) {
            detailLevel_ = detailRange_.Default;
        }
    }
    std::fprintf(stderr, "Display edge enhancement default=%d maximum=%d\n", detailRange_.Default, detailRange_.Maximum);
    RECT rect{0, 0, static_cast<LONG>(width), static_cast<LONG>(height)};
    context_->VideoProcessorSetStreamSourceRect(processor_.Get(), 0, TRUE, &rect);
    context_->VideoProcessorSetStreamDestRect(processor_.Get(), 0, TRUE, &rect);

    ComPtr<ID3D11Texture2D> buffer;
    checkDx(swap_->GetBuffer(0, IID_PPV_ARGS(buffer.GetAddressOf())), "Get flip-model back buffer");
    D3D11_VIDEO_PROCESSOR_OUTPUT_VIEW_DESC view{};
    view.ViewDimension = D3D11_VPOV_DIMENSION_TEXTURE2D;
    checkDx(video_->CreateVideoProcessorOutputView(buffer.Get(), enumerator_.Get(), &view, output_.GetAddressOf()),
            "Create back-buffer video processor view");
    completed_.reset(CreateEventW(nullptr, FALSE, FALSE, nullptr));
    if (!completed_) throw DxError("Create display completion event", HRESULT_FROM_WIN32(GetLastError()));
    ShowWindow(window_.get(), SW_SHOWNOACTIVATE);
}

Presenter::~Presenter() {
    DXGI_FRAME_STATISTICS stats{};
    UINT last{};
    if (SUCCEEDED(swap_->GetFrameStatistics(&stats)) && SUCCEEDED(swap_->GetLastPresentCount(&last))) {
        std::fprintf(stderr, "DXGI last-submitted-id=%u last-displayed-id=%u refresh-count=%u\n",
                     last, stats.PresentCount, stats.PresentRefreshCount);
    }
}

void Presenter::present(ID3D11Texture2D& source, unsigned detail) {
    MSG msg{};
    while (PeekMessageW(&msg, nullptr, 0, 0, PM_REMOVE)) {
        if (msg.message == WM_QUIT) throw std::runtime_error("Viewer window closed");
        TranslateMessage(&msg);
        DispatchMessageW(&msg);
    }
    if (WaitForSingleObject(frameReady_.get(), 2000) != WAIT_OBJECT_0)
        throw std::runtime_error("Presentation queue did not become ready");
    const int level = detailRange_.Default + static_cast<int>(
        ((static_cast<int64_t>(detailRange_.Maximum) - detailRange_.Default) * detail + 50) / 100);
    if (level != detailLevel_) {
        context_->VideoProcessorSetStreamFilter(processor_.Get(), 0, D3D11_VIDEO_PROCESSOR_FILTER_EDGE_ENHANCEMENT,
                                                level != detailRange_.Default, level);
        detailLevel_ = level;
        BOOL enabled{};
        int actual{};
        context_->VideoProcessorGetStreamFilter(processor_.Get(), 0, D3D11_VIDEO_PROCESSOR_FILTER_EDGE_ENHANCEMENT,
                                                &enabled, &actual);
        std::fprintf(stderr, "Display edge enhancement enabled=%d level=%d hint=%u%%\n", enabled, actual, detail);
    }
    D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC desc{};
    desc.ViewDimension = D3D11_VPIV_DIMENSION_TEXTURE2D;
    ComPtr<ID3D11VideoProcessorInputView> view;
    checkDx(video_->CreateVideoProcessorInputView(&source, enumerator_.Get(), &desc, view.GetAddressOf()),
            "Use decoded GPU surface as display input");
    D3D11_VIDEO_PROCESSOR_STREAM stream{};
    stream.Enable = TRUE;
    stream.pInputSurface = view.Get();
    checkDx(context_->VideoProcessorBlt(processor_.Get(), output_.Get(), 0, 1, &stream), "Convert decoder surface to display RGB");
    checkDx(device_->EnqueueSetEvent(completed_.get()), "Signal display surface consumption");
    checkDx(swap_->Present(0, 0), "Present decoded picture");
    const DWORD wait = WaitForSingleObject(completed_.get(), 2000);
    if (wait != WAIT_OBJECT_0) throw std::runtime_error("Display surface consumption did not complete");
}
}
