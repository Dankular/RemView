#include "gpu_input.h"

#include <cstdio>
#include <memory>
#include <new>

namespace remview {
namespace {
D3D11_TEXTURE2D_DESC descriptor(const mfxFrameInfo& info, UINT bindings) {
    D3D11_TEXTURE2D_DESC desc{};
    desc.Width = info.Width;
    desc.Height = info.Height;
    desc.MipLevels = 1;
    desc.ArraySize = 1;
    desc.Format = DXGI_FORMAT_AYUV;
    desc.SampleDesc.Count = 1;
    desc.Usage = D3D11_USAGE_DEFAULT;
    desc.BindFlags = bindings;
    return desc;
}

ID3D11Texture2D* resource(mfxMemId id) { return static_cast<ID3D11Texture2D*>(id); }
}

GpuInput::GpuInput(ID3D11Device& device) : device_(device) {
    allocator_.pthis = this;
    allocator_.Alloc = allocate;
    allocator_.Free = free;
    allocator_.Lock = lock;
    allocator_.Unlock = unlock;
    allocator_.GetHDL = getHandle;
}

void GpuInput::configure(const mfxFrameInfo& info) {
    const auto desc = descriptor(info, D3D11_BIND_RENDER_TARGET | D3D11_BIND_SHADER_RESOURCE);
    checkDx(device_.CreateTexture2D(&desc, nullptr, texture_.ReleaseAndGetAddressOf()), "Allocate renderable encoder AYUV input");
    surface_ = {};
    surface_.Version.Version = MFX_FRAMESURFACE1_VERSION;
    surface_.Info = info;
    surface_.Data.MemId = texture_.Get();
    surface_.Data.MemType = MFX_MEMTYPE_VIDEO_MEMORY_PROCESSOR_TARGET | MFX_MEMTYPE_EXTERNAL_FRAME | MFX_MEMTYPE_FROM_ENCODE;
}

mfxStatus MFX_CDECL GpuInput::allocate(mfxHDL context, mfxFrameAllocRequest* request, mfxFrameAllocResponse* response) {
    if (!context || !request || !response) return MFX_ERR_NULL_PTR;
    const auto flags = request->Type;
    if (!(flags & MFX_MEMTYPE_FROM_ENCODE) ||
        !(flags & (MFX_MEMTYPE_VIDEO_MEMORY_PROCESSOR_TARGET | MFX_MEMTYPE_VIDEO_MEMORY_DECODER_TARGET)) ||
        request->Info.FourCC != MFX_FOURCC_AYUV || !request->NumFrameSuggested || request->NumFrameSuggested > 16) {
        std::fprintf(stderr, "Unsupported GPU allocator request type 0x%x, FourCC %.4s, count %u\n", flags,
                     reinterpret_cast<const char*>(&request->Info.FourCC), unsigned(request->NumFrameSuggested));
        return MFX_ERR_UNSUPPORTED;
    }
    const auto count = request->NumFrameSuggested;
    std::unique_ptr<mfxMemId[]> handles(new (std::nothrow) mfxMemId[count]);
    if (!handles) return MFX_ERR_MEMORY_ALLOC;
    const auto bindings = flags & MFX_MEMTYPE_EXTERNAL_FRAME
                        ? D3D11_BIND_RENDER_TARGET | D3D11_BIND_SHADER_RESOURCE
                        : D3D11_BIND_DECODER | D3D11_BIND_SHADER_RESOURCE;
    const auto desc = descriptor(request->Info, bindings);
    auto& device = static_cast<GpuInput*>(context)->device_;
    for (mfxU16 index = 0; index < count; ++index) {
        ComPtr<ID3D11Texture2D> texture;
        if (FAILED(device.CreateTexture2D(&desc, nullptr, texture.GetAddressOf()))) {
            for (mfxU16 created = 0; created < index; ++created) resource(handles[created])->Release();
            return MFX_ERR_MEMORY_ALLOC;
        }
        handles[index] = texture.Detach();
    }
    response->AllocId = request->AllocId;
    response->NumFrameActual = count;
    response->mids = handles.release();
    return MFX_ERR_NONE;
}

mfxStatus MFX_CDECL GpuInput::free(mfxHDL, mfxFrameAllocResponse* response) {
    if (!response) return MFX_ERR_NULL_PTR;
    if (response->mids) {
        for (mfxU16 i = 0; i < response->NumFrameActual; ++i) resource(response->mids[i])->Release();
        delete[] response->mids;
        response->mids = nullptr;
        response->NumFrameActual = 0;
    }
    return MFX_ERR_NONE;
}

mfxStatus MFX_CDECL GpuInput::lock(mfxHDL, mfxMemId, mfxFrameData*) { return MFX_ERR_UNSUPPORTED; }
mfxStatus MFX_CDECL GpuInput::unlock(mfxHDL, mfxMemId, mfxFrameData*) { return MFX_ERR_UNSUPPORTED; }

mfxStatus MFX_CDECL GpuInput::getHandle(mfxHDL, mfxMemId id, mfxHDL* handle) {
    if (!id || !handle) return MFX_ERR_INVALID_HANDLE;
    auto* view = reinterpret_cast<mfxHDLPair*>(handle);
    view->first = id;
    view->second = nullptr; // Every texture has a single array slice.
    return MFX_ERR_NONE;
}
}
