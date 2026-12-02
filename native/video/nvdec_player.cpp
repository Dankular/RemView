#include "nvdec_player.h"
#include "dxgi_capture.h"
#include "player_common.h"

#include <d3dcompiler.h>
#include <ffnvcodec/dynlink_loader.h>

#include <chrono>
#include <cstdio>
#include <cstring>
#include <exception>
#include <memory>

namespace remview {
namespace {
using Clock = std::chrono::steady_clock;

void checkCu(CudaFunctions& cu, CUresult result, const char* operation) {
    if (result == CUDA_SUCCESS) return;
    const char* text = nullptr;
    if (cu.cuGetErrorString) cu.cuGetErrorString(result, &text);
    throw std::runtime_error(std::string(operation) + " returned CUDA status " + std::to_string(int(result)) +
                             (text ? std::string(": ") + text : std::string()));
}

ComPtr<IDXGIAdapter1> nvidiaAdapter() {
    ComPtr<IDXGIFactory1> factory;
    checkDx(CreateDXGIFactory1(IID_PPV_ARGS(factory.GetAddressOf())), "Create DXGI factory");
    for (UINT index = 0;; ++index) {
        ComPtr<IDXGIAdapter1> adapter;
        if (factory->EnumAdapters1(index, adapter.GetAddressOf()) == DXGI_ERROR_NOT_FOUND) return {};
        DXGI_ADAPTER_DESC1 desc{};
        checkDx(adapter->GetDesc1(&desc), "Describe DXGI adapter");
        if (desc.VendorId == 0x10DE && !(desc.Flags & DXGI_ADAPTER_FLAG_SOFTWARE)) return adapter;
    }
}

constexpr char shaderSource[] = R"(
Texture2D<float> planeY : register(t0);
Texture2D<float> planeU : register(t1);
Texture2D<float> planeV : register(t2);
cbuffer Frame : register(b0) { uint2 size; float sharpen; float pad; };

float4 vs(uint id : SV_VertexID, out float2 uv : TEXCOORD0) : SV_Position {
    uv = float2((id << 1) & 2, id & 2);
    return float4(uv * float2(2, -2) + float2(-1, 1), 0, 1);
}

float lumaAt(int2 p) {
    p = clamp(p, int2(0, 0), int2(size) - 1);
    return planeY.Load(int3(p, 0)) * 255.0;
}

float4 ps(float4 pos : SV_Position, float2 uv : TEXCOORD0) : SV_Target {
    int2 p = int2(pos.xy);
    float y = lumaAt(p);
    if (sharpen > 0) {
        float blur = (lumaAt(p + int2(-1, 0)) + lumaAt(p + int2(1, 0)) + lumaAt(p + int2(0, -1)) + lumaAt(p + int2(0, 1)) + 4 * y) * 0.125;
        y += sharpen * (y - blur);
    }
    float u = planeU.Load(int3(p, 0)) * 255.0;
    float v = planeV.Load(int3(p, 0)) * 255.0;
    // Limited-range BT.709 YCbCr to full-range RGB, matching the capture side's conversion.
    float ey = (y - 16.0) / 219.0;
    float eu = (u - 128.0) / 224.0;
    float ev = (v - 128.0) / 224.0;
    float3 rgb = float3(ey + 1.5748 * ev, ey - 0.1873 * eu - 0.4681 * ev, ey + 1.8556 * eu);
    return float4(saturate(rgb), 1);
}
)";

LRESULT CALLBACK windowProc(HWND hwnd, UINT msg, WPARAM wp, LPARAM lp) {
    if (msg == WM_DESTROY) { PostQuitMessage(0); return 0; }
    return DefWindowProcW(hwnd, msg, wp, lp);
}

// Three R8 planes shared with CUDA, converted to RGB by one pixel-shader pass into a flip-model swap chain.
class Presenter {
public:
    Presenter(CudaFunctions& cu, IDXGIAdapter1& adapter, UINT width, UINT height) : cu_(cu), width_(width), height_(height) {
        constexpr D3D_FEATURE_LEVEL levels[]{D3D_FEATURE_LEVEL_11_1, D3D_FEATURE_LEVEL_11_0};
        checkDx(D3D11CreateDevice(&adapter, D3D_DRIVER_TYPE_UNKNOWN, nullptr, D3D11_CREATE_DEVICE_BGRA_SUPPORT, levels,
                                  ARRAYSIZE(levels), D3D11_SDK_VERSION, device_.GetAddressOf(), nullptr, context_.GetAddressOf()),
                "Create viewer D3D11 device");
        ComPtr<IDXGIFactory2> factory;
        checkDx(adapter.GetParent(IID_PPV_ARGS(factory.GetAddressOf())), "Get presentation factory");

        WNDCLASSW cls{};
        cls.hInstance = GetModuleHandleW(nullptr);
        cls.lpfnWndProc = windowProc;
        cls.lpszClassName = L"RemViewNativePlayback";
        cls.hCursor = LoadCursor(nullptr, IDC_ARROW);
        if (!RegisterClassW(&cls) && GetLastError() != ERROR_CLASS_ALREADY_EXISTS)
            throw DxError("Register viewer window", HRESULT_FROM_WIN32(GetLastError()));
        window_.reset(CreateWindowW(cls.lpszClassName, L"RemoteView", WS_OVERLAPPEDWINDOW, CW_USEDEFAULT, CW_USEDEFAULT,
                                    static_cast<int>(width), static_cast<int>(height), nullptr, nullptr, cls.hInstance, nullptr));
        if (!window_) throw DxError("Create viewer window", HRESULT_FROM_WIN32(GetLastError()));

        DXGI_SWAP_CHAIN_DESC1 swap{};
        swap.Width = width;
        swap.Height = height;
        swap.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
        swap.SampleDesc.Count = 1;
        swap.BufferUsage = DXGI_USAGE_RENDER_TARGET_OUTPUT;
        swap.BufferCount = 2;
        swap.Flags = DXGI_SWAP_CHAIN_FLAG_FRAME_LATENCY_WAITABLE_OBJECT;
        swap.SwapEffect = DXGI_SWAP_EFFECT_FLIP_DISCARD;
        checkDx(factory->CreateSwapChainForHwnd(device_.Get(), window_.get(), &swap, nullptr, nullptr, swap_.GetAddressOf()),
                "Create flip-model presentation swap chain");
        ComPtr<IDXGISwapChain2> paced;
        checkDx(swap_.As(&paced), "Get waitable swap chain");
        checkDx(paced->SetMaximumFrameLatency(1), "Limit presentation queue");
        frameReady_.reset(paced->GetFrameLatencyWaitableObject());
        if (!frameReady_) throw std::runtime_error("Waitable swap chain returned no frame event");
        ComPtr<ID3D11Texture2D> back;
        checkDx(swap_->GetBuffer(0, IID_PPV_ARGS(back.GetAddressOf())), "Get flip-model back buffer");
        checkDx(device_->CreateRenderTargetView(back.Get(), nullptr, target_.GetAddressOf()), "Create back-buffer view");

        D3D11_TEXTURE2D_DESC plane{};
        plane.Width = width;
        plane.Height = height;
        plane.MipLevels = plane.ArraySize = 1;
        plane.Format = DXGI_FORMAT_R8_UNORM;
        plane.SampleDesc.Count = 1;
        plane.Usage = D3D11_USAGE_DEFAULT;
        plane.BindFlags = D3D11_BIND_SHADER_RESOURCE;
        for (int i = 0; i < 3; ++i) {
            checkDx(device_->CreateTexture2D(&plane, nullptr, planes_[i].GetAddressOf()), "Allocate decoded plane texture");
            checkDx(device_->CreateShaderResourceView(planes_[i].Get(), nullptr, views_[i].GetAddressOf()), "Create plane view");
            checkCu(cu_, cu_.cuGraphicsD3D11RegisterResource(&resources_[i], planes_[i].Get(), CU_GRAPHICS_REGISTER_FLAGS_NONE),
                    "Register plane texture with CUDA");
        }

        ComPtr<ID3DBlob> vs, ps, errors;
        auto compile = [&](const char* entry, const char* profile, ComPtr<ID3DBlob>& blob) {
            if (FAILED(D3DCompile(shaderSource, sizeof(shaderSource) - 1, nullptr, nullptr, nullptr, entry, profile, 0, 0,
                                  blob.GetAddressOf(), errors.ReleaseAndGetAddressOf()))) {
                throw std::runtime_error(std::string("Compile display shader: ") +
                                         (errors ? static_cast<const char*>(errors->GetBufferPointer()) : "unknown error"));
            }
        };
        compile("vs", "vs_5_0", vs);
        compile("ps", "ps_5_0", ps);
        checkDx(device_->CreateVertexShader(vs->GetBufferPointer(), vs->GetBufferSize(), nullptr, vs_.GetAddressOf()), "Create vertex shader");
        checkDx(device_->CreatePixelShader(ps->GetBufferPointer(), ps->GetBufferSize(), nullptr, ps_.GetAddressOf()), "Create pixel shader");
        D3D11_BUFFER_DESC constants{};
        constants.ByteWidth = 16;
        constants.Usage = D3D11_USAGE_DEFAULT;
        constants.BindFlags = D3D11_BIND_CONSTANT_BUFFER;
        checkDx(device_->CreateBuffer(&constants, nullptr, constants_.GetAddressOf()), "Create shader constants");
        ShowWindow(window_.get(), SW_SHOWNOACTIVATE);
    }

    ~Presenter() {
        if (swap_) {
            DXGI_FRAME_STATISTICS stats{};
            UINT last{};
            if (SUCCEEDED(swap_->GetFrameStatistics(&stats)) && SUCCEEDED(swap_->GetLastPresentCount(&last))) {
                std::fprintf(stderr, "DXGI last-submitted-id=%u last-displayed-id=%u refresh-count=%u\n",
                             last, stats.PresentCount, stats.PresentRefreshCount);
            }
        }
        for (auto resource : resources_) if (resource) cu_.cuGraphicsUnregisterResource(resource);
    }

    // Copies three planes from CUDA device memory and presents them. `source` is the first plane's address.
    void present(CUdeviceptr source, size_t pitch, size_t planeStride, unsigned left, unsigned top, unsigned detail) {
        MSG msg{};
        while (PeekMessageW(&msg, nullptr, 0, 0, PM_REMOVE)) {
            if (msg.message == WM_QUIT) throw std::runtime_error("Viewer window closed");
            TranslateMessage(&msg);
            DispatchMessageW(&msg);
        }
        if (WaitForSingleObject(frameReady_.get(), 2000) != WAIT_OBJECT_0)
            throw std::runtime_error("Presentation queue did not become ready");

        checkCu(cu_, cu_.cuGraphicsMapResources(3, resources_, nullptr), "Map plane textures for CUDA");
        CUresult copy = CUDA_SUCCESS;
        for (int i = 0; i < 3 && copy == CUDA_SUCCESS; ++i) {
            CUarray array{};
            copy = cu_.cuGraphicsSubResourceGetMappedArray(&array, resources_[i], 0, 0);
            if (copy != CUDA_SUCCESS) break;
            CUDA_MEMCPY2D job{};
            job.srcMemoryType = CU_MEMORYTYPE_DEVICE;
            job.srcDevice = source + i * planeStride + size_t(top) * pitch + left;
            job.srcPitch = pitch;
            job.dstMemoryType = CU_MEMORYTYPE_ARRAY;
            job.dstArray = array;
            job.WidthInBytes = width_;
            job.Height = height_;
            copy = cu_.cuMemcpy2D(&job);
        }
        const auto unmap = cu_.cuGraphicsUnmapResources(3, resources_, nullptr);
        checkCu(cu_, copy, "Copy decoded planes into display textures");
        checkCu(cu_, unmap, "Unmap plane textures from CUDA");

        struct { UINT width, height; float sharpen, pad; } frame{width_, height_, detail * 0.02f, 0};
        context_->UpdateSubresource(constants_.Get(), 0, nullptr, &frame, 0, 0);
        const D3D11_VIEWPORT viewport{0, 0, float(width_), float(height_), 0, 1};
        ID3D11ShaderResourceView* views[]{views_[0].Get(), views_[1].Get(), views_[2].Get()};
        ID3D11RenderTargetView* target = target_.Get();
        context_->OMSetRenderTargets(1, &target, nullptr);
        context_->RSSetViewports(1, &viewport);
        context_->IASetPrimitiveTopology(D3D11_PRIMITIVE_TOPOLOGY_TRIANGLELIST);
        context_->VSSetShader(vs_.Get(), nullptr, 0);
        context_->PSSetShader(ps_.Get(), nullptr, 0);
        ID3D11Buffer* buffer = constants_.Get();
        context_->PSSetConstantBuffers(0, 1, &buffer);
        context_->PSSetShaderResources(0, 3, views);
        context_->Draw(3, 0);
        ID3D11ShaderResourceView* none[3]{};
        context_->PSSetShaderResources(0, 3, none);
        checkDx(swap_->Present(0, 0), "Present decoded picture");
    }

private:
    CudaFunctions& cu_;
    UINT width_, height_;
    std::unique_ptr<std::remove_pointer_t<HWND>, decltype(&DestroyWindow)> window_{nullptr, DestroyWindow};
    std::unique_ptr<void, decltype(&CloseHandle)> frameReady_{nullptr, CloseHandle};
    ComPtr<ID3D11Device> device_;
    ComPtr<ID3D11DeviceContext> context_;
    ComPtr<IDXGISwapChain1> swap_;
    ComPtr<ID3D11RenderTargetView> target_;
    ComPtr<ID3D11Texture2D> planes_[3];
    ComPtr<ID3D11ShaderResourceView> views_[3];
    CUgraphicsResource resources_[3]{};
    ComPtr<ID3D11VertexShader> vs_;
    ComPtr<ID3D11PixelShader> ps_;
    ComPtr<ID3D11Buffer> constants_;
};

struct CudaContext {
    CudaFunctions* cu = nullptr;
    CUcontext context{};
    ~CudaContext() {
        if (cu && context) cu->cuCtxDestroy(context);
    }
};

class Playback {
public:
    explicit Playback(bool sharpen) : sharpen_(sharpen) {
        if (cuda_load_functions(&cu_, nullptr) < 0 || !cu_) throw std::runtime_error("Load the NVIDIA CUDA driver (nvcuda.dll)");
        if (cuvid_load_functions(&cuvid_, nullptr) < 0 || !cuvid_) throw std::runtime_error("Load the NVIDIA decoder runtime (nvcuvid.dll)");
        adapter_ = nvidiaAdapter();
        if (!adapter_) throw std::runtime_error("No NVIDIA hardware adapter is present");
        checkCu(*cu_, cu_->cuInit(0), "Initialize CUDA");
        CUdevice device{};
        checkCu(*cu_, cu_->cuD3D11GetDevice(&device, adapter_.Get()), "Match the NVIDIA adapter to a CUDA device");
        checkCu(*cu_, cu_->cuCtxCreate(&context_.context, 0, device), "Create CUDA context");
        context_.cu = cu_;
    }
    ~Playback() {
        presenter_.reset();
        if (decoder_) cuvid_->cuvidDestroyDecoder(decoder_);
        if (parser_) cuvid_->cuvidDestroyVideoParser(parser_);
        context_ = {};
        cuvid_free_functions(&cuvid_);
        cuda_free_functions(&cu_);
    }

    void run() {
        CUVIDPARSERPARAMS params{};
        params.CodecType = cudaVideoCodec_HEVC;
        params.ulMaxNumDecodeSurfaces = 1;
        params.ulClockRate = 90000;
        params.ulMaxDisplayDelay = 0; // Low latency: emit each picture as soon as it decodes.
        params.pUserData = this;
        params.pfnSequenceCallback = [](void* self, CUVIDEOFORMAT* format) -> int {
            return static_cast<Playback*>(self)->guarded([&] { return static_cast<Playback*>(self)->onSequence(*format); }, 0);
        };
        params.pfnDecodePicture = [](void* self, CUVIDPICPARAMS* picture) -> int {
            return static_cast<Playback*>(self)->guarded([&] { return static_cast<Playback*>(self)->onDecode(*picture); }, 0);
        };
        params.pfnDisplayPicture = [](void* self, CUVIDPARSERDISPINFO* info) -> int {
            return static_cast<Playback*>(self)->guarded([&] { return static_cast<Playback*>(self)->onDisplay(*info); }, 0);
        };
        checkCu(*cu_, cuvid_->cuvidCreateVideoParser(&parser_, &params), "Create HEVC parser");

        std::vector<uint8_t> bytes;
        while (readAccessUnit(bytes)) {
            const int hint = sharpenHint(bytes);
            if (sharpen_ && hint >= 0) detail_ = static_cast<unsigned>(hint);
            ++inputs_;
            const auto before = decoded_;
            CUVIDSOURCEDATAPACKET packet{};
            packet.payload = bytes.data();
            packet.payload_size = static_cast<unsigned long>(bytes.size());
            packet.flags = CUVID_PKT_ENDOFPICTURE;
            const auto status = cuvid_->cuvidParseVideoData(parser_, &packet);
            if (error_) std::rethrow_exception(error_);
            checkCu(*cu_, status, "Parse and decode HEVC access unit");
            if (decoded_ == before) throw std::runtime_error("Decoder returned no completed picture");
        }
        if (!decoded_) throw std::runtime_error("No video received");
        CUVIDSOURCEDATAPACKET end{};
        end.flags = CUVID_PKT_ENDOFSTREAM;
        cuvid_->cuvidParseVideoData(parser_, &end);
        if (error_) std::rethrow_exception(error_);
        std::fprintf(stderr, "Display present-calls=%llu superseded-after-decode=0\n", decoded_);
        std::fprintf(stderr, "Native viewer inputs=%llu decoded=%llu first-output-on-input=%llu\n", inputs_, decoded_, firstOutput_);
        if (decoded_ != inputs_) throw std::runtime_error("Decoder output count differs from access unit count");
    }

private:
    template<typename F>
    int guarded(F&& body, int failure) noexcept {
        try {
            return body();
        } catch (...) {
            if (!error_) error_ = std::current_exception();
            return failure;
        }
    }

    int onSequence(const CUVIDEOFORMAT& format) {
        if (format.codec != cudaVideoCodec_HEVC || format.chroma_format != cudaVideoChromaFormat_444 ||
            format.bit_depth_luma_minus8 != 0 || format.bit_depth_chroma_minus8 != 0) {
            throw std::runtime_error("Viewer requires 8-bit 4:4:4 HEVC");
        }
        const unsigned width = format.display_area.right - format.display_area.left;
        const unsigned height = format.display_area.bottom - format.display_area.top;
        if (!width || !height || width > 8192 || height > 8192 || format.display_area.left < 0 || format.display_area.top < 0)
            throw std::runtime_error("Viewer requires 8-bit 4:4:4 output with a valid crop");
        if (decoder_) {
            if (width != width_ || height != height_ || format.coded_height != codedHeight_)
                throw std::runtime_error("Native viewer dimensions changed during playback");
            return format.min_num_decode_surfaces;
        }
        CUVIDDECODECAPS caps{};
        caps.eCodecType = cudaVideoCodec_HEVC;
        caps.eChromaFormat = cudaVideoChromaFormat_444;
        caps.nBitDepthMinus8 = 0;
        checkCu(*cu_, cuvid_->cuvidGetDecoderCaps(&caps), "Query NVDEC HEVC 4:4:4 capability");
        if (!caps.bIsSupported || !(caps.nOutputFormatMask & (1u << cudaVideoSurfaceFormat_YUV444)))
            throw std::runtime_error("This NVIDIA GPU cannot hardware-decode HEVC 4:4:4");
        if (width > caps.nMaxWidth || height > caps.nMaxHeight)
            throw std::runtime_error("The stream size exceeds the NVDEC HEVC 4:4:4 limit on this GPU");

        CUVIDDECODECREATEINFO info{};
        info.ulWidth = format.coded_width;
        info.ulHeight = format.coded_height;
        info.ulNumDecodeSurfaces = std::max<unsigned>(format.min_num_decode_surfaces, 2);
        info.CodecType = cudaVideoCodec_HEVC;
        info.ChromaFormat = cudaVideoChromaFormat_444;
        info.ulCreationFlags = cudaVideoCreate_PreferCUVID;
        info.bitDepthMinus8 = 0;
        info.ulIntraDecodeOnly = 0;
        info.ulMaxWidth = format.coded_width;
        info.ulMaxHeight = format.coded_height;
        info.OutputFormat = cudaVideoSurfaceFormat_YUV444;
        info.DeinterlaceMode = cudaVideoDeinterlaceMode_Weave;
        info.ulTargetWidth = format.coded_width;
        info.ulTargetHeight = format.coded_height;
        info.ulNumOutputSurfaces = 2;
        checkCu(*cu_, cuvid_->cuvidCreateDecoder(&decoder_, &info), "Create NVDEC HEVC 4:4:4 decoder");
        width_ = width;
        height_ = height;
        left_ = format.display_area.left;
        top_ = format.display_area.top;
        codedHeight_ = format.coded_height;
        std::fprintf(stderr, "NVDEC HEVC 4:4:4 8-bit %ux%u (coded %ux%u), %u decode surfaces\n", width, height,
                     format.coded_width, format.coded_height, unsigned(info.ulNumDecodeSurfaces));
        return info.ulNumDecodeSurfaces;
    }

    int onDecode(CUVIDPICPARAMS& picture) {
        checkCu(*cu_, cuvid_->cuvidDecodePicture(decoder_, &picture), "Decode HEVC picture");
        return 1;
    }

    int onDisplay(const CUVIDPARSERDISPINFO& info) {
        CUVIDPROCPARAMS proc{};
        proc.progressive_frame = info.progressive_frame;
        proc.top_field_first = info.top_field_first;
        CUdeviceptr frame{};
        unsigned pitch{};
        checkCu(*cu_, cuvid_->cuvidMapVideoFrame(decoder_, info.picture_index, &frame, &pitch, &proc), "Map decoded picture");
        struct Unmap {
            Playback& self;
            CUdeviceptr frame;
            ~Unmap() { self.cuvid_->cuvidUnmapVideoFrame(self.decoder_, frame); }
        } unmap{*this, frame};
        if (!presenter_) presenter_ = std::make_unique<Presenter>(*cu_, *adapter_.Get(), width_, height_);
        if (!decoded_) firstOutput_ = inputs_;
        presenter_->present(frame, pitch, size_t(pitch) * codedHeight_, left_, top_, detail_);
        ++decoded_;
        return 1;
    }

    bool sharpen_;
    CudaFunctions* cu_ = nullptr;
    CuvidFunctions* cuvid_ = nullptr;
    ComPtr<IDXGIAdapter1> adapter_;
    CudaContext context_;
    CUvideoparser parser_{};
    CUvideodecoder decoder_{};
    std::unique_ptr<Presenter> presenter_;
    std::exception_ptr error_;
    unsigned width_{}, height_{}, left_{}, top_{}, codedHeight_{}, detail_{};
    unsigned long long inputs_{}, decoded_{}, firstOutput_{};
};
}

bool nvidiaAdapterPresent() {
    try {
        return nvidiaAdapter() != nullptr;
    } catch (...) {
        return false;
    }
}

void runNvdecPlayer(bool sharpen) {
    Playback playback(sharpen);
    playback.run();
}
}
