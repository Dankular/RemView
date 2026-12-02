#pragma once

#include "dxgi_capture.h"

#include <chrono>
#include <stdexcept>
#include <thread>

namespace remview {
// Converts the desktop BGRA texture to limited-range BT.709 AYUV on the capture device's video processor.
// Shared by every hardware encoder backend that needs packed 4:4:4 input.
class AyuvConversion {
public:
    AyuvConversion(DxgiCapture& capture, unsigned width, unsigned height, unsigned fps, DXGI_FORMAT input)
        : device_(capture.device), context_(capture.context) {
        checkDx(device_.As(&videoDevice_), "Query D3D11 video device");
        checkDx(context_.As(&videoContext_), "Query D3D11 video context");
        D3D11_VIDEO_PROCESSOR_CONTENT_DESC content{};
        content.InputFrameFormat = D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE;
        content.InputFrameRate = {fps, 1};
        content.InputWidth = width;
        content.InputHeight = height;
        content.OutputFrameRate = {fps, 1};
        content.OutputWidth = width;
        content.OutputHeight = height;
        content.Usage = D3D11_VIDEO_USAGE_OPTIMAL_SPEED;
        checkDx(videoDevice_->CreateVideoProcessorEnumerator(&content, enumerator_.GetAddressOf()), "Create video-processor enumerator");
        ComPtr<ID3D11VideoProcessorEnumerator1> conversions;
        checkDx(enumerator_.As(&conversions), "Query video-processor color conversions");
        BOOL supported = FALSE;
        checkDx(conversions->CheckVideoProcessorFormatConversion(input, inputColor, DXGI_FORMAT_AYUV,
                                                                 outputColor, &supported), "Probe BGRA to AYUV BT.709 conversion");
        if (!supported) throw std::runtime_error("The D3D11 video processor cannot convert BGRA to limited-range BT.709 AYUV");
        checkDx(videoDevice_->CreateVideoProcessor(enumerator_.Get(), 0, processor_.GetAddressOf()), "Create AYUV video processor");
        const RECT crop{0, 0, static_cast<LONG>(width), static_cast<LONG>(height)};
        videoContext_->VideoProcessorSetStreamFrameFormat(processor_.Get(), 0, D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE);
        videoContext_->VideoProcessorSetStreamAutoProcessingMode(processor_.Get(), 0, FALSE);
        videoContext_->VideoProcessorSetStreamSourceRect(processor_.Get(), 0, TRUE, &crop);
        videoContext_->VideoProcessorSetStreamDestRect(processor_.Get(), 0, TRUE, &crop);
        videoContext_->VideoProcessorSetOutputTargetRect(processor_.Get(), TRUE, &crop);
        videoContext_->VideoProcessorSetStreamColorSpace1(processor_.Get(), 0, inputColor);
        videoContext_->VideoProcessorSetOutputColorSpace1(processor_.Get(), outputColor);
        const D3D11_QUERY_DESC query{D3D11_QUERY_EVENT, 0};
        checkDx(device_->CreateQuery(&query, completion_.GetAddressOf()), "Create source-read completion query");
    }

    void convert(ID3D11Texture2D& source, ID3D11Texture2D& destination) {
        D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC input{};
        input.ViewDimension = D3D11_VPIV_DIMENSION_TEXTURE2D;
        ComPtr<ID3D11VideoProcessorInputView> inputView;
        checkDx(videoDevice_->CreateVideoProcessorInputView(&source, enumerator_.Get(), &input, inputView.GetAddressOf()),
                "Use duplication texture as video-processor input");
        if (destination_ != &destination) {
            D3D11_VIDEO_PROCESSOR_OUTPUT_VIEW_DESC output{};
            output.ViewDimension = D3D11_VPOV_DIMENSION_TEXTURE2D;
            checkDx(videoDevice_->CreateVideoProcessorOutputView(&destination, enumerator_.Get(), &output,
                    outputView_.ReleaseAndGetAddressOf()), "Use encoder surface as video-processor output");
            destination_ = &destination;
        }
        D3D11_VIDEO_PROCESSOR_STREAM stream{};
        stream.Enable = TRUE;
        stream.pInputSurface = inputView.Get();
        checkDx(videoContext_->VideoProcessorBlt(processor_.Get(), outputView_.Get(), 0, 1, &stream), "Convert desktop BGRA to AYUV on GPU");
        context_->End(completion_.Get());
        context_->Flush();
        HRESULT result;
        const auto deadline = std::chrono::steady_clock::now() + std::chrono::seconds(2);
        while ((result = context_->GetData(completion_.Get(), nullptr, 0, D3D11_ASYNC_GETDATA_DONOTFLUSH)) == S_FALSE) {
            if (std::chrono::steady_clock::now() > deadline) {
                checkDx(device_->GetDeviceRemovedReason(), "Read conversion device state");
                throw std::runtime_error("The GPU did not complete the ordered source read within two seconds");
            }
            std::this_thread::yield();
        }
        checkDx(result, "Wait for GPU source-read completion");
    }
private:
    static constexpr auto inputColor = DXGI_COLOR_SPACE_RGB_FULL_G22_NONE_P709;
    static constexpr auto outputColor = DXGI_COLOR_SPACE_YCBCR_STUDIO_G22_LEFT_P709;
    ComPtr<ID3D11Device> device_;
    ComPtr<ID3D11DeviceContext> context_;
    ComPtr<ID3D11VideoDevice> videoDevice_;
    ComPtr<ID3D11VideoContext1> videoContext_;
    ComPtr<ID3D11VideoProcessorEnumerator> enumerator_;
    ComPtr<ID3D11VideoProcessor> processor_;
    ComPtr<ID3D11Query> completion_;
    ComPtr<ID3D11VideoProcessorOutputView> outputView_;
    ID3D11Texture2D* destination_ = nullptr; // The cached output view owns a reference.
};
}
