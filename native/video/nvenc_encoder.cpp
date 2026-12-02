#include "nvenc_encoder.h"
#include "ayuv_conversion.h"

#include <ffnvcodec/nvEncodeAPI.h>

#include <algorithm>
#include <chrono>
#include <cstdio>
#include <cstring>
#include <thread>

namespace remview {
namespace {
using Clock = std::chrono::steady_clock;

class NvError : public std::runtime_error {
public:
    NvError(const char* operation, NVENCSTATUS code, const char* detail)
        : std::runtime_error(std::string(operation) + " returned NVENC status " + std::to_string(code) +
                             (detail && *detail ? std::string(": ") + detail : std::string())) {}
};

using CreateInstance = NVENCSTATUS(NVENCAPI*)(NV_ENCODE_API_FUNCTION_LIST*);
using MaxVersion = NVENCSTATUS(NVENCAPI*)(uint32_t*);

class Library {
public:
    Library() : dll_(LoadLibraryExW(L"nvEncodeAPI64.dll", nullptr, LOAD_LIBRARY_SEARCH_SYSTEM32)) {
        if (!dll_) throw DxError("Load NVIDIA encode runtime (nvEncodeAPI64.dll)", HRESULT_FROM_WIN32(GetLastError()));
    }
    Library(const Library&) = delete;
    Library& operator=(const Library&) = delete;
    ~Library() { FreeLibrary(dll_); }
    template<typename Function>
    Function symbol(const char* name) const {
        const auto raw = GetProcAddress(dll_, name);
        if (!raw) throw std::runtime_error(std::string("NVIDIA encode runtime is missing ") + name);
        Function entry;
        static_assert(sizeof(entry) == sizeof(raw));
        std::memcpy(&entry, &raw, sizeof(entry));
        return entry;
    }
private:
    HMODULE dll_;
};

// Fill a versioned NVENC struct.
template<typename T>
T versioned(uint32_t version) {
    T value{};
    value.version = version;
    return value;
}
}

struct NvencEncoder::Impl {
    DxgiCapture& capture;
    const D3D11_TEXTURE2D_DESC source;
    const unsigned fps;
    unsigned bitrate;
    Library library;
    NV_ENCODE_API_FUNCTION_LIST api{};
    void* encoder = nullptr;
    NV_ENC_CONFIG config{};
    NV_ENC_INITIALIZE_PARAMS init{};
    ComPtr<ID3D11Texture2D> input; // Texture NVENC reads: AYUV from the video processor, or a BGRA copy.
    ComPtr<ID3D11Query> copyDone;  // Orders the BGRA copy before NVENC reads it.
    bool directBgra = false;
    NV_ENC_REGISTERED_PTR registered = nullptr;
    NV_ENC_OUTPUT_PTR bitstream = nullptr;
    std::unique_ptr<AyuvConversion> conversion;

    [[noreturn]] void fail(NVENCSTATUS status, const char* operation) const {
        if (status == NV_ENC_ERR_DEVICE_NOT_EXIST) throw DxError(operation, DXGI_ERROR_DEVICE_REMOVED);
        throw NvError(operation, status, encoder ? api.nvEncGetLastErrorString(encoder) : nullptr);
    }
    void require(NVENCSTATUS status, const char* operation) const {
        if (status != NV_ENC_SUCCESS) fail(status, operation);
    }

    Impl(DxgiCapture& cap, const D3D11_TEXTURE2D_DESC& desc, unsigned cadence, unsigned rate)
        : capture(cap), source(desc), fps(cadence), bitrate(rate) {
        if (source.Format != DXGI_FORMAT_B8G8R8A8_UNORM || source.Width < 145 || source.Height < 49 ||
            source.Width > 8192 || source.Height > 8192 || source.Width % 2 || source.Height % 2 ||
            source.SampleDesc.Count != 1 || source.ArraySize != 1 || source.Usage != D3D11_USAGE_DEFAULT ||
            source.CPUAccessFlags || (source.MiscFlags & D3D11_RESOURCE_MISC_HW_PROTECTED) != 0 ||
            capture.description.Rotation != DXGI_MODE_ROTATION_IDENTITY) {
            throw std::runtime_error("Capture requires an unrotated SDR BGRA GPU texture (at least 145x49, even dimensions) with no CPU access");
        }
        try {
            open();
        } catch (...) {
            release();
            throw;
        }
    }
    ~Impl() { release(); }

    void open() {
        uint32_t maximum = 0;
        if (library.symbol<MaxVersion>("NvEncodeAPIGetMaxSupportedVersion")(&maximum) != NV_ENC_SUCCESS ||
            maximum < ((NVENCAPI_MAJOR_VERSION << 4) | NVENCAPI_MINOR_VERSION)) {
            throw std::runtime_error("The installed NVIDIA driver is older than NVENC API " +
                                     std::to_string(NVENCAPI_MAJOR_VERSION) + "." + std::to_string(NVENCAPI_MINOR_VERSION));
        }
        api.version = NV_ENCODE_API_FUNCTION_LIST_VER;
        require(library.symbol<CreateInstance>("NvEncodeAPICreateInstance")(&api), "Load NVENC function table");

        auto session = versioned<NV_ENC_OPEN_ENCODE_SESSION_EX_PARAMS>(NV_ENC_OPEN_ENCODE_SESSION_EX_PARAMS_VER);
        session.deviceType = NV_ENC_DEVICE_TYPE_DIRECTX;
        session.device = capture.device.Get();
        session.apiVersion = NVENCAPI_VERSION;
        require(api.nvEncOpenEncodeSessionEx(&session, &encoder), "Open NVENC session on the capture D3D11 device");

        uint32_t guidCount = 0;
        require(api.nvEncGetEncodeGUIDCount(encoder, &guidCount), "Count NVENC codecs");
        std::vector<GUID> guids(guidCount);
        require(api.nvEncGetEncodeGUIDs(encoder, guids.data(), guidCount, &guidCount), "List NVENC codecs");
        const bool hasHevc = std::any_of(guids.begin(), guids.begin() + guidCount,
                                         [](const GUID& g) { return IsEqualGUID(g, NV_ENC_CODEC_HEVC_GUID); });
        if (!hasHevc) throw std::runtime_error("This NVIDIA GPU has no hardware HEVC encoder");
        auto query = [&](NV_ENC_CAPS cap) {
            auto param = versioned<NV_ENC_CAPS_PARAM>(NV_ENC_CAPS_PARAM_VER);
            param.capsToQuery = cap;
            int value = 0;
            require(api.nvEncGetEncodeCaps(encoder, NV_ENC_CODEC_HEVC_GUID, &param, &value), "Query NVENC HEVC capability");
            return value;
        };
        if (!query(NV_ENC_CAPS_SUPPORT_YUV444_ENCODE)) {
            throw std::runtime_error("This NVIDIA GPU cannot hardware-encode HEVC 4:4:4; the profile is unavailable");
        }
        if (source.Width > unsigned(query(NV_ENC_CAPS_WIDTH_MAX)) || source.Height > unsigned(query(NV_ENC_CAPS_HEIGHT_MAX))) {
            throw std::runtime_error("The capture size exceeds the NVENC HEVC limit on this GPU");
        }

        auto preset = versioned<NV_ENC_PRESET_CONFIG>(NV_ENC_PRESET_CONFIG_VER);
        preset.presetCfg.version = NV_ENC_CONFIG_VER;
        require(api.nvEncGetEncodePresetConfigEx(encoder, NV_ENC_CODEC_HEVC_GUID, NV_ENC_PRESET_P1_GUID,
                                                 NV_ENC_TUNING_INFO_ULTRA_LOW_LATENCY, &preset), "Read NVENC low-latency preset");
        config = preset.presetCfg;
        config.profileGUID = NV_ENC_HEVC_PROFILE_FREXT_GUID;
        config.gopLength = NVENC_INFINITE_GOPLENGTH;
        config.frameIntervalP = 1; // Display order, no B-frames.
        applyRate(config, bitrate);
        config.rcParams.rateControlMode = NV_ENC_PARAMS_RC_CBR;
        config.rcParams.multiPass = NV_ENC_MULTI_PASS_DISABLED;
        config.rcParams.enableAQ = 0;
        config.rcParams.enableLookahead = 0;
        config.rcParams.zeroReorderDelay = 1;
        auto& hevc = config.encodeCodecConfig.hevcConfig;
        hevc.chromaFormatIDC = 3;
        hevc.inputBitDepth = NV_ENC_BIT_DEPTH_8;
        hevc.outputBitDepth = NV_ENC_BIT_DEPTH_8;
        hevc.idrPeriod = NVENC_INFINITE_GOPLENGTH;
        hevc.repeatSPSPPS = 0; // Headers are requested explicitly with every IDR.
        hevc.maxNumRefFramesInDPB = 1;
        hevc.hevcVUIParameters.videoSignalTypePresentFlag = 1;
        hevc.hevcVUIParameters.videoFormat = NV_ENC_VUI_VIDEO_FORMAT_UNSPECIFIED;
        hevc.hevcVUIParameters.videoFullRangeFlag = 0;
        hevc.hevcVUIParameters.colourDescriptionPresentFlag = 1;
        hevc.hevcVUIParameters.colourPrimaries = NV_ENC_VUI_COLOR_PRIMARIES_BT709;
        hevc.hevcVUIParameters.transferCharacteristics = NV_ENC_VUI_TRANSFER_CHARACTERISTIC_BT709;
        hevc.hevcVUIParameters.colourMatrix = NV_ENC_VUI_MATRIX_COEFFS_BT709;

        init = versioned<NV_ENC_INITIALIZE_PARAMS>(NV_ENC_INITIALIZE_PARAMS_VER);
        init.encodeGUID = NV_ENC_CODEC_HEVC_GUID;
        init.presetGUID = NV_ENC_PRESET_P1_GUID;
        init.tuningInfo = NV_ENC_TUNING_INFO_ULTRA_LOW_LATENCY;
        init.encodeWidth = init.darWidth = init.maxEncodeWidth = source.Width;
        init.encodeHeight = init.darHeight = init.maxEncodeHeight = source.Height;
        init.frameRateNum = fps;
        init.frameRateDen = 1;
        init.enablePTD = 1;
        init.encodeConfig = &config;
        require(api.nvEncInitializeEncoder(encoder, &init), "Initialize NVENC HEVC 4:4:4 encoder");

        D3D11_TEXTURE2D_DESC desc{};
        desc.Width = source.Width;
        desc.Height = source.Height;
        desc.MipLevels = 1;
        desc.ArraySize = 1;
        desc.SampleDesc.Count = 1;
        desc.Usage = D3D11_USAGE_DEFAULT;
        desc.BindFlags = D3D11_BIND_RENDER_TARGET | D3D11_BIND_SHADER_RESOURCE;
        try {
            conversion = std::make_unique<AyuvConversion>(capture, source.Width, source.Height, fps, source.Format);
            desc.Format = DXGI_FORMAT_AYUV;
            std::fputs("Using one same-device D3D11 BGRA-to-AYUV conversion per submitted frame\n", stderr);
        } catch (const std::exception& error) {
            // Some drivers (NVIDIA) expose no video-processor path to AYUV; NVENC converts RGB to 4:4:4 itself.
            std::fprintf(stderr, "AYUV conversion unavailable (%s); using NVENC RGB input conversion\n", error.what());
            directBgra = true;
            desc.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
            const D3D11_QUERY_DESC eventQuery{D3D11_QUERY_EVENT, 0};
            checkDx(capture.device->CreateQuery(&eventQuery, copyDone.GetAddressOf()), "Create copy completion query");
        }
        checkDx(capture.device->CreateTexture2D(&desc, nullptr, input.GetAddressOf()), "Allocate NVENC input texture");

        auto reg = versioned<NV_ENC_REGISTER_RESOURCE>(NV_ENC_REGISTER_RESOURCE_VER);
        reg.resourceType = NV_ENC_INPUT_RESOURCE_TYPE_DIRECTX;
        reg.width = source.Width;
        reg.height = source.Height;
        reg.resourceToRegister = input.Get();
        reg.bufferFormat = directBgra ? NV_ENC_BUFFER_FORMAT_ARGB : NV_ENC_BUFFER_FORMAT_AYUV;
        reg.bufferUsage = NV_ENC_INPUT_IMAGE;
        require(api.nvEncRegisterResource(encoder, &reg), "Register input texture with NVENC");
        registered = reg.registeredResource;

        auto output = versioned<NV_ENC_CREATE_BITSTREAM_BUFFER>(NV_ENC_CREATE_BITSTREAM_BUFFER_VER);
        require(api.nvEncCreateBitstreamBuffer(encoder, &output), "Create NVENC bitstream buffer");
        bitstream = output.bitstreamBuffer;
        std::fprintf(stderr, "NVENC HEVC REXT 8-bit 4:4:4 BT.709 %ux%u %u fps, input %s, %u kbps, one in-flight input\n",
                     source.Width, source.Height, fps, directBgra ? "ARGB" : "AYUV", bitrate);
    }

    // A one-frame VBV keeps the low-delay bound the Intel path expresses as a 20 ms maximum frame size.
    void applyRate(NV_ENC_CONFIG& target, unsigned kbps) const {
        const uint32_t bits = kbps * 1000u;
        target.rcParams.averageBitRate = bits;
        target.rcParams.maxBitRate = bits;
        target.rcParams.vbvBufferSize = std::max(bits / fps, 1u);
        target.rcParams.vbvInitialDelay = target.rcParams.vbvBufferSize;
    }

    void release() noexcept {
        if (!encoder) return;
        if (bitstream) api.nvEncDestroyBitstreamBuffer(encoder, bitstream);
        if (registered) api.nvEncUnregisterResource(encoder, registered);
        api.nvEncDestroyEncoder(encoder);
        encoder = nullptr;
        bitstream = nullptr;
        registered = nullptr;
    }

    void copyFrame(ID3D11Texture2D& texture) {
        capture.context->CopyResource(input.Get(), &texture);
        capture.context->End(copyDone.Get());
        capture.context->Flush();
        const auto deadline = Clock::now() + std::chrono::seconds(2);
        HRESULT result;
        while ((result = capture.context->GetData(copyDone.Get(), nullptr, 0, D3D11_ASYNC_GETDATA_DONOTFLUSH)) == S_FALSE) {
            if (Clock::now() > deadline) {
                checkDx(capture.device->GetDeviceRemovedReason(), "Read copy device state");
                throw std::runtime_error("The GPU did not complete the ordered source read within two seconds");
            }
            std::this_thread::yield();
        }
        checkDx(result, "Wait for GPU source-read completion");
    }

    std::span<const uint8_t> encode(FrameLease& frame, std::span<uint8_t> output, uint64_t timestamp, bool forceIdr, EncodeTiming& timing) {
        const auto sourceStart = Clock::now();
        if (conversion) {
            conversion->convert(*frame.texture.Get(), *input.Get());
        } else {
            copyFrame(*frame.texture.Get());
        }
        frame.release();
        timing.sourceRead = Clock::now() - sourceStart;

        auto map = versioned<NV_ENC_MAP_INPUT_RESOURCE>(NV_ENC_MAP_INPUT_RESOURCE_VER);
        map.registeredResource = registered;
        require(api.nvEncMapInputResource(encoder, &map), "Map AYUV input for NVENC");
        auto pic = versioned<NV_ENC_PIC_PARAMS>(NV_ENC_PIC_PARAMS_VER);
        pic.inputWidth = source.Width;
        pic.inputHeight = source.Height;
        pic.inputPitch = source.Width;
        pic.inputBuffer = map.mappedResource;
        pic.bufferFmt = map.mappedBufferFmt;
        pic.outputBitstream = bitstream;
        pic.pictureStruct = NV_ENC_PIC_STRUCT_FRAME;
        pic.inputTimeStamp = timestamp;
        if (forceIdr) pic.encodePicFlags = NV_ENC_PIC_FLAG_FORCEIDR | NV_ENC_PIC_FLAG_OUTPUT_SPSPPS;
        const auto encodeStart = Clock::now();
        const auto status = api.nvEncEncodePicture(encoder, &pic);
        api.nvEncUnmapInputResource(encoder, map.mappedResource);
        if (status == NV_ENC_ERR_ENCODER_BUSY) return {}; // Input already converted; the hardware retained nothing.
        if (status != NV_ENC_SUCCESS) fail(status, "Encode one low-delay HEVC access unit");

        auto lock = versioned<NV_ENC_LOCK_BITSTREAM>(NV_ENC_LOCK_BITSTREAM_VER);
        lock.outputBitstream = bitstream;
        require(api.nvEncLockBitstream(encoder, &lock), "Complete low-delay HEVC access unit");
        timing.hardwareEncode = Clock::now() - encodeStart;
        const auto size = lock.bitstreamSizeInBytes;
        const bool valid = size != 0 && size <= output.size() && lock.outputTimeStamp == timestamp;
        if (valid) std::memcpy(output.data(), lock.bitstreamBufferPtr, size);
        api.nvEncUnlockBitstream(encoder, bitstream);
        if (!valid) throw std::runtime_error("NVENC returned an invalid or mismatched HEVC access unit");
        return output.first(size);
    }

    bool reset(unsigned kbps) {
        if (!encoder) return false;
        auto next = config;
        applyRate(next, kbps);
        auto params = versioned<NV_ENC_RECONFIGURE_PARAMS>(NV_ENC_RECONFIGURE_PARAMS_VER);
        params.reInitEncodeParams = init;
        params.reInitEncodeParams.encodeConfig = &next;
        params.resetEncoder = 1;
        params.forceIDR = 1;
        const auto status = api.nvEncReconfigureEncoder(encoder, &params);
        if (status != NV_ENC_SUCCESS) {
            std::fprintf(stderr, "In-place bitrate reset returned NVENC status %d\n", int(status));
            return false;
        }
        config = next;
        bitrate = kbps;
        return true;
    }
};

NvencEncoder::NvencEncoder(DxgiCapture& capture, const D3D11_TEXTURE2D_DESC& source, unsigned fps, unsigned bitrate)
    : impl_(std::make_unique<Impl>(capture, source, fps, bitrate)) {}
NvencEncoder::~NvencEncoder() = default;

std::span<const uint8_t> NvencEncoder::encode(FrameLease& frame, std::span<uint8_t> output, uint64_t timestamp90k,
                                              bool forceIdr, EncodeTiming& timing) {
    return impl_->encode(frame, output, timestamp90k, forceIdr, timing);
}

bool NvencEncoder::resetBitrate(unsigned bitrateKbps) { return impl_->reset(bitrateKbps); }
}
