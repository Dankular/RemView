#pragma once

#include "dxgi_capture.h"

#include <chrono>
#include <cstdint>
#include <memory>
#include <span>

namespace remview {
constexpr size_t bitstreamCapacity = 8 * 1024 * 1024;

struct EncodeTiming {
    std::chrono::steady_clock::duration sourceRead{};
    std::chrono::steady_clock::duration hardwareEncode{};
};

class VplEncoder {
public:
    VplEncoder(DxgiCapture& capture, const D3D11_TEXTURE2D_DESC& source, unsigned fps, unsigned bitrateKbps);
    ~VplEncoder();
    VplEncoder(const VplEncoder&) = delete;
    VplEncoder& operator=(const VplEncoder&) = delete;

    // Returns an empty access unit when the hardware declines the input without retaining it.
    std::span<const uint8_t> encode(FrameLease& frame, std::span<uint8_t> output, uint64_t timestamp90k,
                                    bool forceIdr, EncodeTiming& timing);
    bool resetBitrate(unsigned bitrateKbps);

private:
    struct Impl;
    std::unique_ptr<Impl> impl_;
};
}
