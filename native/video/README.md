# Windows capture and hardware encode

Build for Windows 11 x64 with CMake 3.20+, a C++20 compiler, and official oneVPL 2.17 headers. Install the Intel graphics driver and its hardware runtime on the Windows host. The executable loads `libvpl.dll` from Windows System32.

```powershell
cmake -S native/video -B out/native-video -A x64 -DVPL_INCLUDE_DIR=C:/src/libvpl/api
cmake --build out/native-video --config Release
ctest --test-dir out/native-video -C Release --output-on-failure
.\out\native-video\Release\remview-capture.exe --list-monitors
```

The monitor list contains one GDI display name per active desktop source. Run the executable in the interactive desktop. Select the name shown for the intended monitor and set the display mode in Windows first. The current profile expects an SDR, unrotated desktop connected to Intel hardware.

```powershell
.\out\native-video\Release\remview-capture.exe --monitor '\\.\DISPLAY1' --fps 60 --bitrate-kbps 12000
```

Capture stdout contains repeated records of a four-byte unsigned big-endian length followed by one complete HEVC Annex B access unit. Consume stdout as a binary stream. The first record and recovery IDRs carry VPS, SPS, and PPS. Diagnostics go to stderr. The output writer uses three fixed-size compressed buffers. Capture skips work before encoding if all buffers are occupied.

| Argument | Behavior |
| --- | --- |
| `--monitor NAME` | Capture that active GDI display on its DXGI adapter. |
| `--list-monitors` | Write active display names as UTF-8 text and exit. |
| `--fps N` | Set the target cadence from 1 to 240. The default is 60. Windows display refresh and desktop changes determine the cadence available to capture. |
| `--bitrate-kbps N` | Set the initial video bitrate from 100 to 60000 kbps. The default is 12000. |
| `--frames N` | Drain stdout and exit after N unique encoded access units. |
| `--idle-timeout-ms MS` | Exit once no new access unit has been queued for this interval. Exit status 3 indicates a finite capture missed its frame count. |

Pipe `idr` or `bitrate <kbps>` to stdin as newline-terminated commands. A request takes effect at the next eligible desktop frame. The encoder verifies parameters after a bitrate reset. On Arc it starts a new coded sequence on the existing encoder and preserves the negotiated buffer size. It requests a general maximum frame size equal to 20 ms of the selected bitrate to leave room for transport overhead. The runtime can exceed that hint. When the runtime declines the in-place reset, the capture process creates a new encoder and sends an IDR with headers. Exit status 75 indicates a display or device transition that requires the host to re-enumerate the monitor and restart capture. The host owns stream-format signaling and the generation associated with a capture restart. A cursor already present in the acquired image is preserved. Separate hardware cursor composition is pending.

DisplayConfig resolves the selected GDI source and target. The D3D11 device uses the matching DXGI output's rendering adapter LUID, which may differ from the DisplayConfig LUID on an indirect display. The encoder binds to that device. The first path tests a shared-only import of the original BGRA texture. When the hardware rejects that path, it uses D3D11 video processing to write limited-range BT.709 AYUV directly into a renderable input texture registered with the oneVPL external video-memory allocator. Capture retains the DXGI lease until the encoder or conversion completes its source read. The encoder is configured for REXT, 8-bit 4:4:4, and one in-flight input. The output path checks the SPS chroma and sample precision. [Desktop Duplication API](https://learn.microsoft.com/en-us/windows/win32/direct3ddxgi/desktop-dup-api) · [ReleaseFrame](https://learn.microsoft.com/en-us/windows/win32/api/dxgi1_2/nf-dxgi1_2-idxgioutputduplication-releaseframe) · [Intel surface sharing](https://intel.github.io/libvpl/latest/programming_guide/VPL_prg_surface_sharing.html) · [Intel encode parameters](https://intel.github.io/libvpl/latest/API_ref/VPL_structs_encode.html)

## Inspect a Windows capture

Run the test with FFmpeg and FFprobe on `PATH`. The test parses the framed stdout and writes an Annex B file. It checks the codec, pixel format, color tags, and SPS chroma. Start a changing test pattern on the selected display before requesting multiple frames.

```powershell
.\native\video\Test-Capture.ps1 `
  -CaptureExe .\out\native-video\Release\remview-capture.exe `
  -Monitor '\\.\DISPLAY1' -Fps 60 -Frames 60 -OutputPath "$env:TEMP\remview-1080p60.hevc"
```

Use the capture's `unique`, `DXGI-accumulated`, and drop counters to assess actual throughput. The stdout record contains the encoded access unit only. Capture timestamps are sent into the encoder and checked on completion. The timing summary records p95 acquire wait, capture bookkeeping, GPU source read, and hardware encode times with peak access unit size and stdout queue occupancy. Use a GPU trace and the chroma pattern in the [hardware encoder specification](../../docs/specs/hardware-encoder.md) for full qualification.

The [live Arc results](../../tools/direct-encode/results.md#desktop-duplication-and-hevc-on-intel-arc) record the measured bitstream, chroma, and pacing. The portable framing test runs on Linux with `cmake -S native/video -B out/native-video` followed by `cmake --build out/native-video` and `ctest --test-dir out/native-video --output-on-failure`.

The same build produces `remview-player.exe`. Launch it through the runtime viewer's `--native-player` option. It consumes the length-prefixed access units on stdin, uses the Intel D3D11 hardware decoder, and converts its AYUV surface to the swap-chain back buffer. The two-buffer flip-discard swap chain has a frame-latency waitable object and maximum frame latency of one. The player currently accepts a constant resolution and 8-bit SDR 4:4:4 per session.
