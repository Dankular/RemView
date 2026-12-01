#include "vpl_encoder.h"
#include "gpu_input.h"
#include "vpl_module.h"

#include <vpl/mfxdispatcher.h>
#include <vpl/mfxvideo.h>

#include <algorithm>
#include <chrono>
#include <cstdio>
#include <cstring>
#include <thread>
#include <utility>

namespace remview {
namespace {
using Clock = std::chrono::steady_clock;

class MfxError : public std::runtime_error {
public:
    MfxError(const char* operation, mfxStatus code)
        : std::runtime_error(std::string(operation) + " returned oneVPL status " + std::to_string(code)) {}
};

[[noreturn]] void failMfx(mfxStatus status, const char* operation) {
    if (status == MFX_ERR_DEVICE_LOST) throw DxError(operation, DXGI_ERROR_DEVICE_REMOVED);
    if (status == MFX_ERR_GPU_HANG) throw DxError(operation, DXGI_ERROR_DEVICE_RESET);
    throw MfxError(operation, status);
}

void requireMfx(mfxStatus status, const char* operation) {
    if (status < MFX_ERR_NONE) failMfx(status, operation);
}

struct VplApi {
    Module module;
#define REMVIEW_VPL_ENTRY(name) decltype(&::name) name = module.symbol<decltype(&::name)>(#name)
    REMVIEW_VPL_ENTRY(MFXLoad);
    REMVIEW_VPL_ENTRY(MFXUnload);
    REMVIEW_VPL_ENTRY(MFXCreateConfig);
    REMVIEW_VPL_ENTRY(MFXSetConfigFilterProperty);
    REMVIEW_VPL_ENTRY(MFXEnumImplementations);
    REMVIEW_VPL_ENTRY(MFXDispReleaseImplDescription);
    REMVIEW_VPL_ENTRY(MFXCreateSession);
    REMVIEW_VPL_ENTRY(MFXClose);
    REMVIEW_VPL_ENTRY(MFXQueryVersion);
    REMVIEW_VPL_ENTRY(MFXVideoCORE_SetHandle);
    REMVIEW_VPL_ENTRY(MFXVideoCORE_SetFrameAllocator);
    REMVIEW_VPL_ENTRY(MFXVideoCORE_GetHandle);
    REMVIEW_VPL_ENTRY(MFXVideoCORE_SyncOperation);
    REMVIEW_VPL_ENTRY(MFXVideoENCODE_Query);
    REMVIEW_VPL_ENTRY(MFXVideoENCODE_Init);
    REMVIEW_VPL_ENTRY(MFXVideoENCODE_GetVideoParam);
    REMVIEW_VPL_ENTRY(MFXVideoENCODE_EncodeFrameAsync);
    REMVIEW_VPL_ENTRY(MFXVideoENCODE_Reset);
    REMVIEW_VPL_ENTRY(MFXVideoENCODE_Close);
#undef REMVIEW_VPL_ENTRY
};

class Session {
public:
    explicit Session(ID3D11Device& device) : loader_(api.MFXLoad()) {
        if (!loader_) throw std::runtime_error("MFXLoad returned no loader");
        try {
            filter("mfxImplDescription.Impl", MFX_IMPL_TYPE_HARDWARE);
            filter("mfxImplDescription.VendorID", 0x8086);
            filter("mfxImplDescription.AccelerationMode", MFX_ACCEL_MODE_VIA_D3D11);
            filter("mfxImplDescription.mfxEncoderDescription.encoder.CodecID", MFX_CODEC_HEVC);
            select(deviceLuid(device));
            requireMfx(api.MFXVideoCORE_SetHandle(handle, MFX_HANDLE_D3D11_DEVICE, &device), "Bind monitor D3D11 device");
            mfxHDL boundDevice = nullptr;
            requireMfx(api.MFXVideoCORE_GetHandle(handle, MFX_HANDLE_D3D11_DEVICE, &boundDevice), "Read encoder D3D11 device");
            if (boundDevice != &device || !sameLuid(deviceLuid(*static_cast<ID3D11Device*>(boundDevice)), deviceLuid(device))) {
                throw std::runtime_error("The oneVPL session and DXGI monitor use different D3D11 devices");
            }
            mfxVersion version{};
            requireMfx(api.MFXQueryVersion(handle, &version), "Read oneVPL API version");
            if (version.Major < 2) throw std::runtime_error("The Intel implementation requires oneVPL API 2.x");
            std::fprintf(stderr, "oneVPL Intel D3D11 HEVC API %u.%u\n", version.Major, version.Minor);
        } catch (...) {
            close();
            api.MFXUnload(loader_);
            throw;
        }
    }
    ~Session() {
        close();
        api.MFXUnload(loader_);
    }
    void closeEncoder() {
        if (std::exchange(open, false)) api.MFXVideoENCODE_Close(handle);
    }
    VplApi api;
    mfxSession handle = nullptr;
    bool open = false;
private:
    void close() {
        closeEncoder();
        if (handle) api.MFXClose(std::exchange(handle, nullptr));
    }
    void filter(const char* property, mfxU32 value) {
        const mfxConfig config = api.MFXCreateConfig(loader_);
        if (!config) throw std::runtime_error("MFXCreateConfig returned no configuration");
        mfxVariant variant{};
        variant.Version.Version = MFX_VARIANT_VERSION;
        variant.Type = MFX_VARIANT_TYPE_U32;
        variant.Data.U32 = value;
        requireMfx(api.MFXSetConfigFilterProperty(config, reinterpret_cast<const mfxU8*>(property), variant), property);
    }
    void select(LUID adapter) {
        for (mfxU32 index = 0; ; ++index) {
            mfxHDL description = nullptr;
            const auto status = api.MFXEnumImplementations(loader_, index, MFX_IMPLCAPS_IMPLDESCSTRUCTURE, &description);
            if (status == MFX_ERR_NOT_FOUND) break;
            requireMfx(status, "Enumerate Intel HEVC implementations");
            if (!description) throw std::runtime_error("oneVPL returned an empty Intel HEVC implementation");
            api.MFXDispReleaseImplDescription(loader_, description);
            mfxHDL extended = nullptr;
            const auto extendedStatus = api.MFXEnumImplementations(loader_, index, MFX_IMPLCAPS_DEVICE_ID_EXTENDED, &extended);
            if (extendedStatus == MFX_ERR_NONE && extended) {
                const auto& identity = *static_cast<mfxExtendedDeviceId*>(extended);
                LUID runtimeLuid{};
                static_assert(sizeof(identity.DeviceLUID) == sizeof(runtimeLuid));
                std::memcpy(&runtimeLuid, identity.DeviceLUID, sizeof(runtimeLuid));
                const bool wrongLuid = identity.LUIDValid && !sameLuid(adapter, runtimeLuid);
                api.MFXDispReleaseImplDescription(loader_, extended);
                if (wrongLuid) continue;
            }
            requireMfx(api.MFXCreateSession(loader_, index, &handle), "Create Intel D3D11 HEVC session");
            return;
        }
        throw std::runtime_error("No Intel hardware D3D11 HEVC implementation is available for the selected adapter");
    }
    mfxLoader loader_;
};

struct SurfaceRelease {
    void operator()(mfxFrameSurface1* surface) const {
        if (surface && surface->FrameInterface) surface->FrameInterface->Release(surface);
    }
};
using Surface = std::unique_ptr<mfxFrameSurface1, SurfaceRelease>;

unsigned align16(unsigned value) { return (value + 15u) & ~15u; }

struct Parameters {
    mfxVideoParam value{};
    mfxExtCodingOption2 options2{};
    mfxExtCodingOption3 options3{};
    mfxExtVideoSignalInfo signal{};
    mfxExtBuffer* extensions[3]{&options2.Header, &options3.Header, &signal.Header};

    Parameters(mfxU32 fourcc, unsigned width, unsigned height, unsigned fps, unsigned bitrate) {
        options2.Header = {MFX_EXTBUFF_CODING_OPTION2, sizeof(options2)};
        options3.Header = {MFX_EXTBUFF_CODING_OPTION3, sizeof(options3)};
        signal.Header = {MFX_EXTBUFF_VIDEO_SIGNAL_INFO, sizeof(signal)};
        value.ExtParam = extensions;
        value.NumExtParam = ARRAYSIZE(extensions);
        value.AsyncDepth = 1;
        value.IOPattern = MFX_IOPATTERN_IN_VIDEO_MEMORY;
        value.mfx.CodecId = MFX_CODEC_HEVC;
        value.mfx.CodecProfile = MFX_PROFILE_HEVC_REXT;
        value.mfx.TargetUsage = MFX_TARGETUSAGE_BEST_SPEED;
        value.mfx.GopRefDist = 1;
        value.mfx.GopPicSize = static_cast<mfxU16>(fps * 2);
        value.mfx.IdrInterval = 1;
        value.mfx.NumRefFrame = 1;
        value.mfx.RateControlMethod = MFX_RATECONTROL_VBR;
        setRate(bitrate);
        auto& frame = value.mfx.FrameInfo;
        frame.FourCC = fourcc;
        frame.ChromaFormat = MFX_CHROMAFORMAT_YUV444;
        frame.BitDepthLuma = 8;
        frame.BitDepthChroma = 8;
        frame.PicStruct = MFX_PICSTRUCT_PROGRESSIVE;
        frame.Width = static_cast<mfxU16>(align16(width));
        frame.Height = static_cast<mfxU16>(align16(height));
        frame.CropW = static_cast<mfxU16>(width);
        frame.CropH = static_cast<mfxU16>(height);
        frame.FrameRateExtN = fps;
        frame.FrameRateExtD = 1;
        options2.LookAheadDepth = 0;
        options3.TargetChromaFormatPlus1 = MFX_CHROMAFORMAT_YUV444 + 1;
        options3.TargetBitDepthLuma = 8;
        options3.TargetBitDepthChroma = 8;
        signal.VideoFormat = 5;
        signal.ColourDescriptionPresent = 1;
        signal.ColourPrimaries = 1;
        signal.TransferCharacteristics = 1;
        signal.MatrixCoefficients = 1;
    }
    void setRate(unsigned bitrate) {
        value.mfx.TargetKbps = static_cast<mfxU16>(bitrate);
        value.mfx.MaxKbps = static_cast<mfxU16>(bitrate);
        value.mfx.BufferSizeInKB = static_cast<mfxU16>(std::max(128u, bitrate / 16));
        value.mfx.InitialDelayInKB = value.mfx.BufferSizeInKB / 2;
        // Budget 20 ms of payload to leave deadline margin for pacing, ACKs and driver overshoot.
        options2.MaxFrameSize = bitrate * 5u / 2u;
        options3.MaxFrameSizeI = bitrate * 5u / 2u;
        options3.MaxFrameSizeP = bitrate * 5u / 2u;
    }
    void validate(mfxU32 fourcc, unsigned width, unsigned height, unsigned fps) const {
        const auto& frame = value.mfx.FrameInfo;
        if (value.mfx.CodecId != MFX_CODEC_HEVC || value.mfx.CodecProfile != MFX_PROFILE_HEVC_REXT ||
            frame.FourCC != fourcc || frame.ChromaFormat != MFX_CHROMAFORMAT_YUV444 ||
            (frame.BitDepthLuma != 0 && frame.BitDepthLuma != 8) ||
            (frame.BitDepthChroma != 0 && frame.BitDepthChroma != 8) ||
            options3.TargetChromaFormatPlus1 != MFX_CHROMAFORMAT_YUV444 + 1 ||
            options3.TargetBitDepthLuma != 8 || options3.TargetBitDepthChroma != 8 ||
            frame.Width < width || frame.Height < height || frame.CropW != width || frame.CropH != height ||
            frame.CropX != 0 || frame.CropY != 0 || uint64_t{frame.FrameRateExtD} * fps != frame.FrameRateExtN ||
            frame.FrameRateExtD == 0 || value.IOPattern != MFX_IOPATTERN_IN_VIDEO_MEMORY || value.AsyncDepth != 1 ||
            value.mfx.GopRefDist != 1 || value.mfx.EncodedOrder || options2.LookAheadDepth != 0 ||
            signal.VideoFullRange != 0 || !signal.ColourDescriptionPresent || signal.ColourPrimaries != 1 ||
            signal.TransferCharacteristics != 1 || signal.MatrixCoefficients != 1) {
            throw std::runtime_error("oneVPL changed the required low-delay HEVC 8-bit 4:4:4 BT.709 configuration");
        }
    }
};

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
        const auto deadline = Clock::now() + std::chrono::seconds(2);
        while ((result = context_->GetData(completion_.Get(), nullptr, 0, D3D11_ASYNC_GETDATA_DONOTFLUSH)) == S_FALSE) {
            if (Clock::now() > deadline) {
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

struct VplEncoder::Impl {
    DxgiCapture& capture;
    std::unique_ptr<GpuInput> gpuInput;
    Session session;
    const D3D11_TEXTURE2D_DESC source;
    const unsigned fps;
    unsigned bitrate;
    mfxU32 fourcc = 0;
    mfxMemoryInterface* memory = nullptr;
    mfxFrameInfo encoderSurfaceInfo{};
    std::unique_ptr<AyuvConversion> conversion;

    Impl(DxgiCapture& cap, const D3D11_TEXTURE2D_DESC& desc, unsigned cadence, unsigned rate)
        : capture(cap), session(*cap.device.Get()), source(desc), fps(cadence), bitrate(rate) {
        if (source.Format != DXGI_FORMAT_B8G8R8A8_UNORM || source.Width < 16 || source.Height < 16 ||
            source.Width > 8192 || source.Height > 8192 || source.Width % 2 || source.Height % 2 ||
            source.SampleDesc.Count != 1 || source.ArraySize != 1 || source.Usage != D3D11_USAGE_DEFAULT ||
            source.CPUAccessFlags || (source.MiscFlags & D3D11_RESOURCE_MISC_HW_PROTECTED) != 0 ||
            capture.description.Rotation != DXGI_MODE_ROTATION_IDENTITY) {
            throw std::runtime_error("Capture requires an unrotated SDR BGRA GPU texture with even dimensions and no CPU access");
        }
    }

    void initialize(mfxU32 format) {
        Parameters requested(format, source.Width, source.Height, fps, bitrate);
        Parameters queried(format, source.Width, source.Height, fps, bitrate);
        requireMfx(session.api.MFXVideoENCODE_Query(session.handle, &requested.value, &queried.value), "Query HEVC 4:4:4 profile");
        queried.validate(format, source.Width, source.Height, fps);
        std::fprintf(stderr, "Rate-control query requested general/I/P frame cap %u/%u/%u bytes, reported %u/%u/%u bytes\n",
                     requested.options2.MaxFrameSize, requested.options3.MaxFrameSizeI, requested.options3.MaxFrameSizeP,
                     queried.options2.MaxFrameSize, queried.options3.MaxFrameSizeI, queried.options3.MaxFrameSizeP);
        requireMfx(session.api.MFXVideoENCODE_Init(session.handle, &queried.value), "Initialize HEVC 4:4:4 encoder");
        session.open = true;
        verifyCurrent(format);
        fourcc = format;
    }

    void verifyCurrent(mfxU32 format) {
        Parameters actual(format, source.Width, source.Height, fps, bitrate);
        actual.value.mfx = {};
        actual.value.AsyncDepth = 0;
        actual.value.IOPattern = 0;
        actual.options2 = {};
        actual.options2.Header = {MFX_EXTBUFF_CODING_OPTION2, sizeof(actual.options2)};
        actual.options3 = {};
        actual.options3.Header = {MFX_EXTBUFF_CODING_OPTION3, sizeof(actual.options3)};
        actual.signal = {};
        actual.signal.Header = {MFX_EXTBUFF_VIDEO_SIGNAL_INFO, sizeof(actual.signal)};
        requireMfx(session.api.MFXVideoENCODE_GetVideoParam(session.handle, &actual.value), "Read initialized HEVC parameters");
        actual.validate(format, source.Width, source.Height, fps);
        encoderSurfaceInfo = actual.value.mfx.FrameInfo;
        const size_t bufferBytes = static_cast<size_t>(actual.value.mfx.BufferSizeInKB) *
                                  std::max<mfxU16>(1, actual.value.mfx.BRCParamMultiplier) * 1000;
        if (bufferBytes > bitstreamCapacity) throw std::runtime_error("oneVPL requested more than the bounded bitstream capacity");
        std::fprintf(stderr, "HEVC REXT 8-bit 4:4:4 BT.709 %ux%u %u fps, input %.4s, %u kbps, encoder buffer %zu bytes, "
                     "general/I/P frame cap %u/%u/%u bytes\n",
                     source.Width, source.Height, fps, reinterpret_cast<const char*>(&format),
                     unsigned(actual.value.mfx.TargetKbps) * std::max<mfxU16>(1, actual.value.mfx.BRCParamMultiplier), bufferBytes,
                     actual.options2.MaxFrameSize, actual.options3.MaxFrameSizeI, actual.options3.MaxFrameSizeP);
    }

    Surface importShared(ID3D11Texture2D& texture) {
        mfxSurfaceD3D11Tex2D external{};
        external.SurfaceInterface.Header.SurfaceType = MFX_SURFACE_TYPE_D3D11_TEX2D;
        external.SurfaceInterface.Header.SurfaceFlags = MFX_SURFACE_FLAG_IMPORT_SHARED;
        external.SurfaceInterface.Header.StructSize = sizeof(external);
        external.texture2D = &texture;
        mfxFrameSurface1* raw = nullptr;
        const auto status = memory->ImportFrameSurface(memory, MFX_SURFACE_COMPONENT_ENCODE,
                                                       &external.SurfaceInterface.Header, &raw);
        Surface surface(raw);
        if (status != MFX_ERR_NONE || external.SurfaceInterface.Header.SurfaceFlags != MFX_SURFACE_FLAG_IMPORT_SHARED ||
            !surface || !surface->FrameInterface) {
            throw MfxError("Import the desktop texture in shared-only mode", status);
        }
        return surface;
    }

    Surface selectSharedPath(FrameLease& frame) {
        try {
            initialize(MFX_FOURCC_RGB4);
            mfxHDL memoryHandle = nullptr;
            requireMfx(session.api.MFXVideoCORE_GetHandle(session.handle, MFX_HANDLE_MEMORY_INTERFACE, &memoryHandle),
                       "Query oneVPL surface import interface");
            memory = static_cast<mfxMemoryInterface*>(memoryHandle);
            if (!memory || !memory->ImportFrameSurface) throw std::runtime_error("Shared D3D11 import is unavailable");
            auto surface = importShared(*frame.texture.Get());
            std::fputs("Using shared-only DXGI BGRA encoder input\n", stderr);
            return surface;
        } catch (const std::exception& error) {
            session.closeEncoder();
            std::fprintf(stderr, "Direct BGRA qualification failed: %s\n", error.what());
        }
        gpuInput = std::make_unique<GpuInput>(*capture.device.Get());
        requireMfx(session.api.MFXVideoCORE_SetFrameAllocator(session.handle, gpuInput->allocator()), "Register GPU-only AYUV allocator");
        initialize(MFX_FOURCC_AYUV);
        gpuInput->configure(encoderSurfaceInfo);
        conversion = std::make_unique<AyuvConversion>(capture, source.Width, source.Height, fps, source.Format);
        std::fputs("Using one same-device D3D11 BGRA-to-AYUV conversion per submitted frame\n", stderr);
        return {};
    }

    std::span<const uint8_t> encode(FrameLease& frame, std::span<uint8_t> output, uint64_t timestamp, bool forceIdr, EncodeTiming& timing) {
        // Keep the application reference through encode completion and close on all error paths before the lease unwinds.
        Surface sharedSurface;
        try {
            if (fourcc == 0) sharedSurface = selectSharedPath(frame);
            else if (!conversion) sharedSurface = importShared(*frame.texture.Get());
            mfxFrameSurface1* surface = sharedSurface.get();
            const auto sourceStart = Clock::now();
            if (conversion) {
                conversion->convert(*frame.texture.Get(), gpuInput->texture());
                frame.release();
                timing.sourceRead = Clock::now() - sourceStart;
                surface = &gpuInput->surface();
            }
            surface->Data.TimeStamp = timestamp;
            mfxEncodeCtrl control{};
            if (forceIdr) control.FrameType = MFX_FRAMETYPE_I | MFX_FRAMETYPE_IDR | MFX_FRAMETYPE_REF;
            mfxBitstream bitstream{};
            bitstream.Data = output.data();
            bitstream.MaxLength = static_cast<mfxU32>(output.size());
            mfxSyncPoint sync = nullptr;
            const auto encodeStart = Clock::now();
            const auto status = session.api.MFXVideoENCODE_EncodeFrameAsync(session.handle, &control, surface, &bitstream, &sync);
            if (status == MFX_WRN_DEVICE_BUSY && !sync && !surface->Data.Locked) return {};
            if (status != MFX_ERR_NONE) failMfx(status, "Encode one low-delay HEVC access unit");
            if (!sync) throw std::runtime_error("oneVPL accepted the input without a completion token");
            const auto completion = session.api.MFXVideoCORE_SyncOperation(session.handle, sync, 2000);
            if (completion != MFX_ERR_NONE) failMfx(completion, "Complete low-delay HEVC input read");
            if (surface->Data.Locked) throw std::runtime_error("oneVPL retained the input after encode completion");
            timing.hardwareEncode = Clock::now() - encodeStart;
            if (!conversion) timing.sourceRead = Clock::now() - sourceStart;
            sharedSurface.reset();
            frame.release();
            if (bitstream.DataOffset > output.size() || bitstream.DataLength > output.size() - bitstream.DataOffset ||
                bitstream.DataLength == 0 || bitstream.TimeStamp != timestamp) {
                throw std::runtime_error("oneVPL returned an invalid or mismatched HEVC access unit");
            }
            return output.subspan(bitstream.DataOffset, bitstream.DataLength);
        } catch (...) {
            // Close consumes or retires any input retained after a failed/deferred submit.
            session.closeEncoder();
            throw;
        }
    }
};

VplEncoder::VplEncoder(DxgiCapture& capture, const D3D11_TEXTURE2D_DESC& source, unsigned fps, unsigned bitrate)
    : impl_(std::make_unique<Impl>(capture, source, fps, bitrate)) {}
VplEncoder::~VplEncoder() = default;

std::span<const uint8_t> VplEncoder::encode(FrameLease& frame, std::span<uint8_t> output, uint64_t timestamp90k,
                                           bool forceIdr, EncodeTiming& timing) {
    return impl_->encode(frame, output, timestamp90k, forceIdr, timing);
}

bool VplEncoder::resetBitrate(unsigned bitrateKbps) {
    auto& encoder = *impl_;
    if (!encoder.session.open) return false;
    Parameters current(encoder.fourcc, encoder.source.Width, encoder.source.Height, encoder.fps, encoder.bitrate);
    requireMfx(encoder.session.api.MFXVideoENCODE_GetVideoParam(encoder.session.handle, &current.value), "Read parameters before bitrate reset");
    current.value.mfx.TargetKbps = static_cast<mfxU16>(bitrateKbps);
    current.value.mfx.MaxKbps = static_cast<mfxU16>(bitrateKbps);
    current.options2.MaxFrameSize = bitrateKbps * 5u / 2u;
    mfxExtEncoderResetOption reset{};
    reset.Header = {MFX_EXTBUFF_ENCODER_RESET_OPTION, sizeof(reset)};
    reset.StartNewSequence = MFX_CODINGOPTION_ON;
    mfxExtBuffer* extensions[]{&current.options2.Header, &current.options3.Header, &current.signal.Header, &reset.Header};
    current.value.ExtParam = extensions;
    current.value.NumExtParam = ARRAYSIZE(extensions);
    const auto status = encoder.session.api.MFXVideoENCODE_Reset(encoder.session.handle, &current.value);
    if (status != MFX_ERR_NONE) {
        std::fprintf(stderr, "In-place bitrate reset returned oneVPL status %d\n", status);
        return false;
    }
    encoder.bitrate = bitrateKbps;
    encoder.verifyCurrent(encoder.fourcc);
    return true;
}
}
