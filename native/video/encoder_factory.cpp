#include "encoder.h"
#include "vpl_encoder.h"
#ifdef REMVIEW_HAVE_NVENC
#include "nvenc_encoder.h"
#endif

#include <stdexcept>

namespace remview {
std::unique_ptr<Encoder> createEncoder(DxgiCapture& capture, const D3D11_TEXTURE2D_DESC& source,
                                       unsigned fps, unsigned bitrateKbps) {
    switch (capture.vendorId) {
    case 0x8086:
        return std::make_unique<VplEncoder>(capture, source, fps, bitrateKbps);
    case 0x10DE:
#ifdef REMVIEW_HAVE_NVENC
        return std::make_unique<NvencEncoder>(capture, source, fps, bitrateKbps);
#else
        throw std::runtime_error("This build has no NVENC backend; configure with -DNVENC_INCLUDE_DIR=<ffnvcodec parent>");
#endif
    default:
        throw std::runtime_error("The selected display's adapter is neither Intel nor NVIDIA hardware");
    }
}
}
