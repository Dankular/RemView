#pragma once

#include "encoder.h"

namespace remview {
class NvencEncoder final : public Encoder {
public:
    NvencEncoder(DxgiCapture& capture, const D3D11_TEXTURE2D_DESC& source, unsigned fps, unsigned bitrateKbps);
    ~NvencEncoder() override;
    NvencEncoder(const NvencEncoder&) = delete;
    NvencEncoder& operator=(const NvencEncoder&) = delete;

    std::span<const uint8_t> encode(FrameLease& frame, std::span<uint8_t> output, uint64_t timestamp90k,
                                    bool forceIdr, EncodeTiming& timing) override;
    bool resetBitrate(unsigned bitrateKbps) override;

private:
    struct Impl;
    std::unique_ptr<Impl> impl_;
};
}
