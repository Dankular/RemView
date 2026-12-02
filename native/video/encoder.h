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

// One hardware HEVC 8-bit 4:4:4 BT.709 low-delay encoder bound to the capture device.
class Encoder {
public:
    virtual ~Encoder() = default;
    // Returns an empty access unit when the hardware declines the input without retaining it.
    virtual std::span<const uint8_t> encode(FrameLease& frame, std::span<uint8_t> output, uint64_t timestamp90k,
                                            bool forceIdr, EncodeTiming& timing) = 0;
    // Returns false when the backend cannot reconfigure in place; the caller then recreates the encoder.
    virtual bool resetBitrate(unsigned bitrateKbps) = 0;
};

// Picks the backend from the capture adapter's PCI vendor: Intel (oneVPL) or NVIDIA (NVENC).
std::unique_ptr<Encoder> createEncoder(DxgiCapture& capture, const D3D11_TEXTURE2D_DESC& source,
                                       unsigned fps, unsigned bitrateKbps);
}
