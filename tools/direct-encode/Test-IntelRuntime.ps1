# Query the installed Intel oneVPL implementation without a Windows SDK or WDK.
param(
    [switch]$EncodeSyntheticFrame,
    [ValidateSet('BGRA', 'BGRAShared', 'NV12Shared')]
    [string]$SyntheticFormat = 'BGRA',
    [switch]$BindExternalDevice
)

$ErrorActionPreference = 'Stop'

if ([IntPtr]::Size -ne 8) {
    throw 'Run this probe in 64-bit Windows PowerShell.'
}

Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;

public static class IntelRuntimeProbe
{
    // mfxVariant x64 layout. The 64-bit union begins at offset 8.
    [StructLayout(LayoutKind.Explicit, Size = 16)]
    private struct Variant
    {
        [FieldOffset(0)] public ushort Version;
        [FieldOffset(4)] public int Type;
        [FieldOffset(8)] public uint UInt32;
    }

    // Relevant fields of mfxVideoParam, checked against the oneVPL 2.17 x64 headers.
    [StructLayout(LayoutKind.Explicit, Size = 208)]
    private struct VideoParam
    {
        [FieldOffset(14)] public ushort AsyncDepth;
        [FieldOffset(80)] public uint FourCC;
        [FieldOffset(84)] public ushort Width;
        [FieldOffset(86)] public ushort Height;
        [FieldOffset(92)] public ushort CropWidth;
        [FieldOffset(94)] public ushort CropHeight;
        [FieldOffset(96)] public uint FrameRateNumerator;
        [FieldOffset(100)] public uint FrameRateDenominator;
        [FieldOffset(110)] public ushort PicStruct;
        [FieldOffset(112)] public ushort ChromaFormat;
        [FieldOffset(116)] public uint CodecId;
        [FieldOffset(126)] public ushort TargetUsage;
        [FieldOffset(130)] public ushort GopRefDist;
        [FieldOffset(136)] public ushort RateControlMethod;
        [FieldOffset(142)] public ushort TargetKbps;
        [FieldOffset(186)] public ushort IOPattern;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct TextureDesc
    {
        public uint Width, Height, MipLevels, ArraySize, Format;
        public uint SampleCount, SampleQuality, Usage, BindFlags, CpuAccessFlags, MiscFlags;
    }

    [StructLayout(LayoutKind.Explicit, Size = 248)]
    private struct ImportedTexture
    {
        [FieldOffset(0)] public uint SurfaceType;
        [FieldOffset(4)] public uint SurfaceFlags;
        [FieldOffset(8)] public uint StructSize;
        [FieldOffset(184)] public IntPtr Texture;
    }

    [StructLayout(LayoutKind.Explicit, Size = 72)]
    private struct Bitstream
    {
        [FieldOffset(40)] public IntPtr Data;
        [FieldOffset(48)] public uint DataOffset;
        [FieldOffset(52)] public uint DataLength;
        [FieldOffset(56)] public uint MaxLength;
    }

    [UnmanagedFunctionPointer(CallingConvention.StdCall)]
    private delegate int CreateTexture2D(IntPtr device, ref TextureDesc desc, IntPtr initialData, out IntPtr texture);

    [UnmanagedFunctionPointer(CallingConvention.Cdecl)]
    private delegate int ImportFrameSurface(IntPtr memory, int component, ref ImportedTexture external, out IntPtr surface);

    [UnmanagedFunctionPointer(CallingConvention.Cdecl)]
    private delegate int ReleaseFrameSurface(IntPtr surface);

    [DllImport("libvpl.dll", CallingConvention = CallingConvention.Cdecl), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern IntPtr MFXLoad();

    [DllImport("libvpl.dll", CallingConvention = CallingConvention.Cdecl), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern void MFXUnload(IntPtr loader);

    [DllImport("libvpl.dll", CallingConvention = CallingConvention.Cdecl), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern IntPtr MFXCreateConfig(IntPtr loader);

    [DllImport("libvpl.dll", CallingConvention = CallingConvention.Cdecl, CharSet = CharSet.Ansi, ExactSpelling = true), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern int MFXSetConfigFilterProperty(IntPtr config, string name, Variant value);

    [DllImport("libvpl.dll", CallingConvention = CallingConvention.Cdecl), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern int MFXCreateSession(IntPtr loader, uint index, out IntPtr session);

    [DllImport("libvpl.dll", CallingConvention = CallingConvention.Cdecl), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern int MFXQueryVersion(IntPtr session, out uint version);

    [DllImport("libvpl.dll", CallingConvention = CallingConvention.Cdecl), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern int MFXVideoCORE_GetHandle(IntPtr session, int type, out IntPtr handle);

    [DllImport("libvpl.dll", CallingConvention = CallingConvention.Cdecl), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern int MFXVideoENCODE_Query(IntPtr session, ref VideoParam input, ref VideoParam output);

    [DllImport("d3d11.dll"), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern int D3D11CreateDevice(IntPtr adapter, int driverType, IntPtr software, uint flags,
        IntPtr featureLevels, uint featureLevelCount, uint sdkVersion, out IntPtr device, IntPtr featureLevel, IntPtr immediateContext);

    [DllImport("libvpl.dll", CallingConvention = CallingConvention.Cdecl), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern int MFXVideoCORE_SetHandle(IntPtr session, int type, IntPtr handle);

    [DllImport("libvpl.dll", CallingConvention = CallingConvention.Cdecl), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern int MFXVideoENCODE_Init(IntPtr session, ref VideoParam input);

    [DllImport("libvpl.dll", CallingConvention = CallingConvention.Cdecl), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern int MFXVideoENCODE_EncodeFrameAsync(IntPtr session, IntPtr control, IntPtr surface,
        ref Bitstream bitstream, out IntPtr syncPoint);

    [DllImport("libvpl.dll", CallingConvention = CallingConvention.Cdecl), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern int MFXVideoCORE_SyncOperation(IntPtr session, IntPtr syncPoint, uint timeoutMs);

    [DllImport("libvpl.dll", CallingConvention = CallingConvention.Cdecl), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern int MFXVideoENCODE_Close(IntPtr session);

    [DllImport("libvpl.dll", CallingConvention = CallingConvention.Cdecl), DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    private static extern int MFXClose(IntPtr session);

    public sealed class Result
    {
        public string ApiVersion { get; set; }
        public bool IntelD3D11AvcSession { get; set; }
        public int MemoryInterfaceStatus { get; set; }
        public bool MemoryInterfaceAvailable { get; set; }
        public FormatResult[] AvcFormats { get; set; }
        public int? EarlyDeviceBindStatus { get; set; }
        public EncodeResult SyntheticFrame { get; set; }
    }

    public sealed class FormatResult
    {
        public string InputFourCC { get; set; }
        public int QueryStatus { get; set; }
        public string OutputFourCC { get; set; }
        public bool FormatPreserved { get; set; }
    }

    public sealed class EncodeResult
    {
        public string Texture { get; set; }
        public string Stage { get; set; }
        public int Status { get; set; }
        public uint ImportFlags { get; set; }
        public uint BitstreamBytes { get; set; }
    }

    public static Result Run(bool encodeSyntheticFrame, string syntheticFormat, bool bindExternalDevice)
    {
        IntPtr loader = MFXLoad();
        if (loader == IntPtr.Zero) throw new InvalidOperationException("MFXLoad returned null.");

        try
        {
            SetUInt32Filter(loader, "mfxImplDescription.Impl", 2); // MFX_IMPL_TYPE_HARDWARE
            SetUInt32Filter(loader, "mfxImplDescription.VendorID", 0x8086);
            SetUInt32Filter(loader, "mfxImplDescription.AccelerationMode", 0x0300); // D3D11
            SetUInt32Filter(loader, "mfxImplDescription.mfxEncoderDescription.encoder.CodecID", 0x20435641); // AVC

            IntPtr session;
            Check(MFXCreateSession(loader, 0, out session), "MFXCreateSession (Intel D3D11 AVC)");
            IntPtr externalDevice = IntPtr.Zero;
            try
            {
                int? bindStatus = null;
                if (bindExternalDevice)
                {
                    Check(D3D11CreateDevice(IntPtr.Zero, 1, IntPtr.Zero, 0x0820, IntPtr.Zero, 0, 7,
                        out externalDevice, IntPtr.Zero, IntPtr.Zero), "D3D11CreateDevice");
                    bindStatus = MFXVideoCORE_SetHandle(session, 3, externalDevice);
                }
                uint version;
                Check(MFXQueryVersion(session, out version), "MFXQueryVersion");
                IntPtr memory;
                int status = MFXVideoCORE_GetHandle(session, 1001, out memory); // MFX_HANDLE_MEMORY_INTERFACE
                return new Result {
                    ApiVersion = (version >> 16) + "." + (version & 0xffff),
                    IntelD3D11AvcSession = true,
                    MemoryInterfaceStatus = status,
                    MemoryInterfaceAvailable = status == 0 && memory != IntPtr.Zero,
                    AvcFormats = new[] { QueryFormat(session, "RGB4", 1), QueryFormat(session, "RGB4", 3),
                        QueryFormat(session, "NV12", 1) },
                    EarlyDeviceBindStatus = bindStatus,
                    SyntheticFrame = encodeSyntheticFrame && status == 0 && memory != IntPtr.Zero
                        ? EncodeSynthetic(session, memory, syntheticFormat == "NV12Shared" ? 103u : 87u,
                            syntheticFormat != "BGRA") : null,
                };
            }
            finally
            {
                MFXClose(session);
                if (externalDevice != IntPtr.Zero) Marshal.Release(externalDevice);
            }
        }
        finally { MFXUnload(loader); }
    }

    private static FormatResult QueryFormat(IntPtr session, string name, ushort chroma)
    {
        uint fourcc = BitConverter.ToUInt32(System.Text.Encoding.ASCII.GetBytes(name), 0);
        var input = AvcParams(fourcc, chroma);
        var output = new VideoParam { CodecId = input.CodecId };
        int status = MFXVideoENCODE_Query(session, ref input, ref output);
        return new FormatResult {
            InputFourCC = name + "/" + (chroma == 1 ? "4:2:0" : "4:4:4"),
            QueryStatus = status,
            OutputFourCC = output.FourCC == 0 ? null : System.Text.Encoding.ASCII.GetString(BitConverter.GetBytes(output.FourCC)),
            FormatPreserved = status >= 0 && output.FourCC == fourcc && output.ChromaFormat == chroma,
        };
    }

    private static VideoParam AvcParams(uint fourcc, ushort chroma)
    {
        return new VideoParam {
            AsyncDepth = 1, FourCC = fourcc, Width = 1920, Height = 1088, CropWidth = 1920, CropHeight = 1080,
            FrameRateNumerator = 60, FrameRateDenominator = 1, PicStruct = 1, ChromaFormat = chroma,
            CodecId = 0x20435641, TargetUsage = 4, GopRefDist = 1, RateControlMethod = 1, TargetKbps = 12000, IOPattern = 1,
        };
    }

    private static EncodeResult EncodeSynthetic(IntPtr session, IntPtr memory, uint format, bool sharedTexture)
    {
        const uint sharedImport = 0x0010;
        bool bgra = format == 87; // DXGI_FORMAT_B8G8R8A8_UNORM
        var result = new EncodeResult { Texture = (bgra ? "BGRA" : "NV12") + (sharedTexture ? "/shared" : "/standard") };
        IntPtr device = IntPtr.Zero;
        IntPtr texture = IntPtr.Zero;
        IntPtr surface = IntPtr.Zero;
        IntPtr buffer = IntPtr.Zero;
        bool encoderOpen = false;

        try
        {
            var parameters = bgra ? AvcParams(0x34424752, 3) : AvcParams(0x3231564e, 1);
            result.Stage = "EncodeInit";
            Console.Error.WriteLine(result.Texture + " " + result.Stage);
            result.Status = MFXVideoENCODE_Init(session, ref parameters);
            if (result.Status < 0) return result;
            encoderOpen = true;

            // Use the device that the runtime actually bound to this session.
            result.Stage = "GetD3D11Device";
            Console.Error.WriteLine(result.Texture + " " + result.Stage);
            result.Status = MFXVideoCORE_GetHandle(session, 3, out device); // MFX_HANDLE_D3D11_DEVICE
            if (result.Status != 0 || device == IntPtr.Zero) return result;

            result.Stage = "CreateTexture2D";
            Console.Error.WriteLine(result.Texture + " " + result.Stage);
            var desc = new TextureDesc {
                Width = 1920, Height = 1080, MipLevels = 1, ArraySize = 1, Format = format, SampleCount = 1,
                BindFlags = bgra ? 0x28u : 0x608u, MiscFlags = sharedTexture ? 2u : 0u,
            };
            // ID3D11Device slot 5 is CreateTexture2D after IUnknown, CreateBuffer and CreateTexture1D.
            var createTexture = (CreateTexture2D)Marshal.GetDelegateForFunctionPointer(
                Marshal.ReadIntPtr(Marshal.ReadIntPtr(device), 5 * IntPtr.Size), typeof(CreateTexture2D));
            result.Status = createTexture(device, ref desc, IntPtr.Zero, out texture);
            if (result.Status < 0) return result;

            result.Stage = "ImportShared";
            Console.Error.WriteLine(result.Texture + " " + result.Stage);
            var source = new ImportedTexture { SurfaceType = 2, SurfaceFlags = sharedImport, StructSize = 248, Texture = texture };
            var import = (ImportFrameSurface)Marshal.GetDelegateForFunctionPointer(
                Marshal.ReadIntPtr(memory, 16), typeof(ImportFrameSurface));
            result.Status = import(memory, 1, ref source, out surface);
            result.ImportFlags = source.SurfaceFlags;
            if (result.Status != 0 || result.ImportFlags != sharedImport || surface == IntPtr.Zero) return result;

            result.Stage = "EncodeFrame";
            Console.Error.WriteLine(result.Texture + " " + result.Stage);
            const int compressedBufferBytes = 4 * 1024 * 1024;
            buffer = Marshal.AllocHGlobal(compressedBufferBytes);
            var bitstream = new Bitstream { Data = buffer, MaxLength = compressedBufferBytes };
            IntPtr sync;
            result.Status = MFXVideoENCODE_EncodeFrameAsync(session, IntPtr.Zero, surface, ref bitstream, out sync);
            if (result.Status == -10) { // MFX_ERR_MORE_DATA, drain the single submitted input.
                result.Status = MFXVideoENCODE_EncodeFrameAsync(session, IntPtr.Zero, IntPtr.Zero, ref bitstream, out sync);
            }
            if (result.Status != 0 || sync == IntPtr.Zero) return result;

            result.Stage = "SyncOperation";
            Console.Error.WriteLine(result.Texture + " " + result.Stage);
            result.Status = MFXVideoCORE_SyncOperation(session, sync, 5000);
            if (result.Status != 0) return result;
            result.BitstreamBytes = bitstream.DataLength;
            result.Stage = result.BitstreamBytes > 0 ? "Completed" : "EmptyBitstream";
            if (surface != IntPtr.Zero)
            {
                ReleaseSurface(surface);
                surface = IntPtr.Zero;
            }
            return result;
        }
        finally
        {
            if (encoderOpen) MFXVideoENCODE_Close(session);
            if (surface != IntPtr.Zero)
            {
                ReleaseSurface(surface);
            }
            if (buffer != IntPtr.Zero) Marshal.FreeHGlobal(buffer);
            if (texture != IntPtr.Zero) Marshal.Release(texture);
            if (device != IntPtr.Zero) Marshal.Release(device);
        }
    }

    private static void ReleaseSurface(IntPtr surface)
    {
        var release = (ReleaseFrameSurface)Marshal.GetDelegateForFunctionPointer(
            Marshal.ReadIntPtr(Marshal.ReadIntPtr(surface), 24), typeof(ReleaseFrameSurface));
        release(surface);
    }

    private static void SetUInt32Filter(IntPtr loader, string name, uint value)
    {
        IntPtr config = MFXCreateConfig(loader);
        if (config == IntPtr.Zero) throw new InvalidOperationException("MFXCreateConfig returned null.");
        Check(MFXSetConfigFilterProperty(config, name,
            new Variant { Version = 0x0101, Type = 5, UInt32 = value }), name);
    }

    private static void Check(int status, string operation)
    {
        if (status != 0) throw new InvalidOperationException(operation + " returned " + status + ".");
    }
}
'@

[IntelRuntimeProbe]::Run($EncodeSyntheticFrame.IsPresent, $SyntheticFormat, $BindExternalDevice.IsPresent) |
    ConvertTo-Json -Compress -Depth 4
