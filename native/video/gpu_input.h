#pragma once

#include "dxgi_capture.h"

#include <vpl/mfxvideo.h>

namespace remview {
// A GPU-only oneVPL allocator with one writable external AYUV input texture.
class GpuInput {
public:
    explicit GpuInput(ID3D11Device& device);
    GpuInput(const GpuInput&) = delete;
    GpuInput& operator=(const GpuInput&) = delete;

    void configure(const mfxFrameInfo& info);
    ID3D11Texture2D& texture() const { return *texture_.Get(); }
    mfxFrameSurface1& surface() { return surface_; }
    mfxFrameAllocator* allocator() { return &allocator_; }

private:
    static mfxStatus MFX_CDECL allocate(mfxHDL context, mfxFrameAllocRequest* request, mfxFrameAllocResponse* response);
    static mfxStatus MFX_CDECL free(mfxHDL context, mfxFrameAllocResponse* response);
    static mfxStatus MFX_CDECL lock(mfxHDL context, mfxMemId id, mfxFrameData* data);
    static mfxStatus MFX_CDECL unlock(mfxHDL context, mfxMemId id, mfxFrameData* data);
    static mfxStatus MFX_CDECL getHandle(mfxHDL context, mfxMemId id, mfxHDL* handle);

    ID3D11Device& device_;
    mfxFrameAllocator allocator_{};
    mfxFrameSurface1 surface_{};
    ComPtr<ID3D11Texture2D> texture_;
};
}
