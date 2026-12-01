# Query the installed Intel oneVPL implementation without a Windows SDK or WDK.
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
    private static extern int MFXClose(IntPtr session);

    public sealed class Result
    {
        public string ApiVersion { get; set; }
        public bool IntelD3D11AvcSession { get; set; }
        public int MemoryInterfaceStatus { get; set; }
        public bool MemoryInterfaceAvailable { get; set; }
    }

    public static Result Run()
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
            try
            {
                uint version;
                Check(MFXQueryVersion(session, out version), "MFXQueryVersion");
                IntPtr memory;
                int status = MFXVideoCORE_GetHandle(session, 1001, out memory); // MFX_HANDLE_MEMORY_INTERFACE
                return new Result {
                    ApiVersion = (version >> 16) + "." + (version & 0xffff),
                    IntelD3D11AvcSession = true,
                    MemoryInterfaceStatus = status,
                    MemoryInterfaceAvailable = status == 0 && memory != IntPtr.Zero,
                };
            }
            finally { MFXClose(session); }
        }
        finally { MFXUnload(loader); }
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

[IntelRuntimeProbe]::Run() | ConvertTo-Json -Compress
