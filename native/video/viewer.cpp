#include "nvdec_player.h"
#include "player_common.h"
#include "presenter.h"
#include "vpl_module.h"
#include <vpl/mfxdispatcher.h>
#include <vpl/mfxvideo.h>
#include <algorithm>
#include <array>
#include <chrono>
#include <cstdio>
#include <cwchar>
#include <fcntl.h>
#include <io.h>
#include <mutex>
#include <thread>
#include <vector>

namespace remview {
namespace {
using Clock = std::chrono::steady_clock;
void checkMfx(mfxStatus status, const char* op) {
    if (status < 0) throw std::runtime_error(std::string(op) + " returned " + std::to_string(status));
}

struct Api {
    Module module;
#define ENTRY(fn) decltype(&::fn) fn = module.symbol<decltype(&::fn)>(#fn)
    ENTRY(MFXLoad);
    ENTRY(MFXUnload);
    ENTRY(MFXCreateConfig);
    ENTRY(MFXSetConfigFilterProperty);
    ENTRY(MFXCreateSession);
    ENTRY(MFXVideoDECODE_DecodeHeader);
    ENTRY(MFXVideoDECODE_Init);
    ENTRY(MFXVideoDECODE_DecodeFrameAsync);
    ENTRY(MFXVideoCORE_SyncOperation);
    ENTRY(MFXVideoDECODE_Close);
    ENTRY(MFXClose);
#undef ENTRY
};

struct Release {
        void operator()(mfxFrameSurface1* surface) const { surface->FrameInterface->Release(surface); }
    };
using Surface = std::unique_ptr<mfxFrameSurface1, Release>;

class DisplayWorker {
public:
    DisplayWorker() : wake_(CreateEventW(nullptr, FALSE, FALSE, nullptr), CloseHandle) {
        if (!wake_) throw DxError("Create display wake event", HRESULT_FROM_WIN32(GetLastError()));
        worker_ = std::thread([this] { run(); });
    }
    ~DisplayWorker() { stop(); }

    void submit(Surface surface, unsigned detail) {
        std::lock_guard lock(mutex_);
        if (error_) std::rethrow_exception(error_);
        if (pending_) ++superseded_;
        pending_ = std::move(surface);
        pendingDetail_ = detail;
        SetEvent(wake_.get());
    }
    void stop() {
        if (!worker_.joinable()) return;
        {
            std::lock_guard lock(mutex_);
            stopping_ = true;
        }
        SetEvent(wake_.get());
        worker_.join();
    }
    void finish() {
        stop();
        if (error_) std::rethrow_exception(error_);
        std::fprintf(stderr, "Display present-calls=%llu superseded-after-decode=%llu\n", presented_, superseded_);
    }
private:
    void run() noexcept {
        try {
            HANDLE event = wake_.get();
            for (;;) {
                const auto result = MsgWaitForMultipleObjects(1, &event, FALSE, INFINITE, QS_ALLINPUT);
                if (result == WAIT_FAILED) throw DxError("Wait for decoded surface", HRESULT_FROM_WIN32(GetLastError()));
                MSG msg{};
                while (PeekMessageW(&msg, nullptr, 0, 0, PM_REMOVE)) {
                    if (msg.message == WM_QUIT) throw std::runtime_error("Viewer window closed");
                    TranslateMessage(&msg);
                    DispatchMessageW(&msg);
                }
                Surface next;
                unsigned detail;
                {
                    std::lock_guard lock(mutex_);
                    next = std::move(pending_);
                    detail = pendingDetail_;
                    if (!next && stopping_) break;
                    if (stopping_) SetEvent(event);
                }
                if (next) display(*next, detail);
            }
        } catch (...) {
            std::lock_guard lock(mutex_);
            error_ = std::current_exception();
            pending_.reset();
        }
        display_.reset(); // Destroy the window on its owner thread.
    }
    void display(mfxFrameSurface1& surface, unsigned detail) {
        mfxHDL handle{};
        mfxResourceType type{};
        checkMfx(surface.FrameInterface->GetNativeHandle(&surface, &handle, &type), "Get native decode surface");
        if (type != MFX_RESOURCE_DX11_TEXTURE || !handle) throw std::runtime_error("Decoder output requires a D3D11 texture");
        auto& texture = *static_cast<ID3D11Texture2D*>(handle);
        D3D11_TEXTURE2D_DESC desc{};
        texture.GetDesc(&desc);
        if (desc.Format != DXGI_FORMAT_AYUV || desc.ArraySize != 1 || desc.CPUAccessFlags)
            throw std::runtime_error("Unexpected decoder texture layout");
        if (!display_) {
            const auto& info = surface.Info;
            const UINT fps = info.FrameRateExtD ? std::max(1u, info.FrameRateExtN / info.FrameRateExtD) : 60;
            display_ = std::make_unique<Presenter>(texture, info.CropW, info.CropH, fps);
            width_ = info.CropW;
            height_ = info.CropH;
        }
        if (surface.Info.CropW != width_ || surface.Info.CropH != height_)
            throw std::runtime_error("Native viewer dimensions changed during playback");
        display_->present(texture, detail);
        ++presented_;
    }
    std::mutex mutex_;
    Surface pending_;
    unsigned pendingDetail_{};
    std::exception_ptr error_;
    bool stopping_ = false;
    unsigned long long presented_{}, superseded_{};
    std::unique_ptr<void, decltype(&CloseHandle)> wake_;
    std::unique_ptr<Presenter> display_;
    UINT width_{}, height_{};
    std::thread worker_;
};

class Playback {
public:
    ~Playback() {
        display_.stop();
        if (initialized_) api_.MFXVideoDECODE_Close(session_);
        if (session_) api_.MFXClose(session_);
        if (loader_) api_.MFXUnload(loader_);
    }
    // Opens the Intel hardware decode session. Throws when no Intel hardware HEVC decoder is available.
    void open() {
        loader_ = api_.MFXLoad();
        if (!loader_) throw std::runtime_error("Cannot load oneVPL runtime");
        filter("mfxImplDescription.Impl", MFX_IMPL_TYPE_HARDWARE);
        filter("mfxImplDescription.VendorID", 0x8086);
        filter("mfxImplDescription.AccelerationMode", MFX_ACCEL_MODE_VIA_D3D11);
        filter("mfxImplDescription.mfxDecoderDescription.decoder.CodecID", MFX_CODEC_HEVC);
        checkMfx(api_.MFXCreateSession(loader_, 0, &session_), "Create Intel hardware decoder");
    }
    void run(bool sharpen) {
        std::vector<mfxU8> bytes;
        while (readAccessUnit(bytes)) {
            if (const int hint = sharpenHint(bytes); sharpen && hint >= 0) detail_ = static_cast<unsigned>(hint);
            mfxBitstream bs{};
            bs.Data = bytes.data();
            bs.DataLength = bs.MaxLength = static_cast<mfxU32>(bytes.size());
            bs.DataFlag = MFX_BITSTREAM_COMPLETE_FRAME;
            if (!initialized_) initialize(bs);
            ++inputs_;
            do {
                const auto before = bs.DataLength;
                if (!decode(&bs) && bs.DataLength == before)
                    throw std::runtime_error("Decoder requires more bytes for a complete access unit");
            } while (bs.DataLength);
        }
        if (!initialized_) throw std::runtime_error("No video received");
        while (decode(nullptr)) {}
        display_.finish();
        std::fprintf(stderr, "Native viewer inputs=%llu decoded=%llu first-output-on-input=%llu\n",
                     inputs_, decoded_, firstOutput_);
        if (decoded_ != inputs_) throw std::runtime_error("Decoder output count differs from access unit count");
    }
private:
    void filter(const char* key, mfxU32 value) {
        auto config = api_.MFXCreateConfig(loader_);
        if (!config) throw std::runtime_error("Cannot create decoder filter");
        mfxVariant v{};
        v.Version.Version = MFX_VARIANT_VERSION;
        v.Type = MFX_VARIANT_TYPE_U32;
        v.Data.U32 = value;
        checkMfx(api_.MFXSetConfigFilterProperty(config, reinterpret_cast<const mfxU8*>(key), v), key);
    }
    void initialize(mfxBitstream header) {
        mfxVideoParam p{};
        p.mfx.CodecId = MFX_CODEC_HEVC;
        checkMfx(api_.MFXVideoDECODE_DecodeHeader(session_, &header, &p), "Read decoder SPS");
        checkProfile(p.mfx.FrameInfo);
        p.IOPattern = MFX_IOPATTERN_OUT_VIDEO_MEMORY;
        p.AsyncDepth = 1;
        checkMfx(api_.MFXVideoDECODE_Init(session_, &p), "Initialize GPU decode");
        initialized_ = true;
    }
    static void checkProfile(const mfxFrameInfo& info) {
        if (info.FourCC != MFX_FOURCC_AYUV || info.ChromaFormat != MFX_CHROMAFORMAT_YUV444 ||
            info.BitDepthLuma != 8 || info.BitDepthChroma != 8 || !info.CropW || !info.CropH ||
            info.CropX || info.CropY || info.Width > 8192 || info.Height > 8192)
            throw std::runtime_error("Viewer requires 8-bit 4:4:4 AYUV output with a top-left crop");
    }
    bool decode(mfxBitstream* bs) {
        const auto deadline = Clock::now() + std::chrono::seconds(2);
        for (;;) {
            mfxFrameSurface1* raw = nullptr;
            mfxSyncPoint sync{};
            const auto status = api_.MFXVideoDECODE_DecodeFrameAsync(session_, bs, nullptr, &raw, &sync);
            std::unique_ptr<mfxFrameSurface1, Release> surface(raw);
            if (status == MFX_ERR_MORE_DATA) return false;
            checkMfx(status, "Decode HEVC picture");
            if (sync && raw) {
                const auto completed = api_.MFXVideoCORE_SyncOperation(session_, sync, 2000);
                if (completed != MFX_ERR_NONE) throw std::runtime_error("Decoder synchronization returned " + std::to_string(completed));
                checkProfile(surface->Info);
                if (!decoded_) {
                    mfxHDL deviceHandle{};
                    mfxHandleType type{};
                    checkMfx(surface->FrameInterface->GetDeviceHandle(raw, &deviceHandle, &type), "Get shared decoder device");
                    if (type != MFX_HANDLE_D3D11_DEVICE || !deviceHandle)
                        throw std::runtime_error("Expected Intel D3D11 decoder device");
                    ComPtr<ID3D11Multithread> protection;
                    auto* device = static_cast<ID3D11Device*>(deviceHandle);
                    if (device->GetCreationFlags() & D3D11_CREATE_DEVICE_SINGLETHREADED)
                        throw std::runtime_error("Decoder created a single-threaded D3D11 device");
                    checkDx(device->QueryInterface(IID_PPV_ARGS(protection.GetAddressOf())), "Get GPU context protection");
                    protection->SetMultithreadProtected(TRUE);
                    firstOutput_ = inputs_;
                }
                ++decoded_;
                display_.submit(std::move(surface), detail_);
                return true;
            }
            if ((status != MFX_WRN_VIDEO_PARAM_CHANGED && status != MFX_WRN_DEVICE_BUSY) || Clock::now() >= deadline)
                throw std::runtime_error("Decoder returned no completed picture");
            if (status == MFX_WRN_DEVICE_BUSY) Sleep(1);
        }
    }
    Api api_;
    mfxLoader loader_{};
    mfxSession session_{};
    bool initialized_ = false;
    DisplayWorker display_;
    unsigned detail_{};
    unsigned long long inputs_{}, decoded_{}, firstOutput_{};
};
}
}

int wmain(int argc, wchar_t** argv) try {
    bool sharpen = true;
    enum class Backend { Auto, Intel, Nvdec } backend = Backend::Auto;
    for (int i = 1; i < argc; ++i) {
        if (!std::wcscmp(argv[i], L"--no-sharpen")) sharpen = false;
        else if (!std::wcscmp(argv[i], L"--decoder") && i + 1 < argc) {
            ++i;
            if (!std::wcscmp(argv[i], L"auto")) backend = Backend::Auto;
            else if (!std::wcscmp(argv[i], L"intel")) backend = Backend::Intel;
            else if (!std::wcscmp(argv[i], L"nvdec")) backend = Backend::Nvdec;
            else throw std::runtime_error("Unknown decoder; use auto, intel, or nvdec");
        } else throw std::runtime_error("Usage: remview-player [--no-sharpen] [--decoder auto|intel|nvdec]");
    }
    if (_setmode(_fileno(stdin), _O_BINARY) == -1) throw std::runtime_error("Cannot open binary viewer input");
    if (backend != Backend::Nvdec) {
        // Intel hardware is the default when present. Opening the session reads nothing from stdin, so a
        // failed open in auto mode can fall through to NVDEC.
        // Only construction (which loads the dispatcher) and open() may fall back. Once run() starts, stdin is
        // being consumed and an error there must surface instead of restarting on another decoder.
        std::unique_ptr<remview::Playback> playback;
        try {
            playback = std::make_unique<remview::Playback>();
            playback->open();
        } catch (const std::exception& error) {
            if (backend == Backend::Intel || !remview::nvidiaAdapterPresent()) throw;
            std::fprintf(stderr, "Intel decoder unavailable (%s); trying NVDEC\n", error.what());
            playback.reset();
        }
        if (playback) {
            std::fputs("Decoder: Intel oneVPL\n", stderr);
            playback->run(sharpen);
            return 0;
        }
    }
    std::fputs("Decoder: NVIDIA NVDEC\n", stderr);
    remview::runNvdecPlayer(sharpen);
    return 0;
} catch (const std::exception& error) {
    std::fprintf(stderr, "%s\n", error.what());
    return 1;
}
