#pragma once

#include "dxgi_capture.h"
#include <memory>
#include <type_traits>

namespace remview {

// Receives a completed oneVPL AYUV texture on the decoder's D3D11 device.
class Presenter {
public:
    Presenter(ID3D11Texture2D& texture, UINT width, UINT height, UINT fps);
    ~Presenter();
    Presenter(const Presenter&) = delete;
    Presenter& operator=(const Presenter&) = delete;
    void present(ID3D11Texture2D& source, unsigned detail);

private:
    std::unique_ptr<std::remove_pointer_t<HWND>, decltype(&DestroyWindow)> window_{nullptr, DestroyWindow};
    std::unique_ptr<void, decltype(&CloseHandle)> completed_{nullptr, CloseHandle};
    std::unique_ptr<void, decltype(&CloseHandle)> frameReady_{nullptr, CloseHandle};
    D3D11_VIDEO_PROCESSOR_FILTER_RANGE detailRange_{};
    int detailLevel_{};
    ComPtr<IDXGIDevice2> device_;
    ComPtr<ID3D11VideoDevice> video_;
    ComPtr<ID3D11VideoContext1> context_;
    ComPtr<ID3D11VideoProcessorEnumerator> enumerator_;
    ComPtr<ID3D11VideoProcessor> processor_;
    ComPtr<IDXGISwapChain1> swap_;
    ComPtr<ID3D11VideoProcessorOutputView> output_;
};
}
