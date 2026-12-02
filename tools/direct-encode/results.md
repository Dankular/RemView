# Intel Arc direct-encode qualification

Windows 11 25H2, build 26200. Intel Arc 130V, graphics driver 32.0.101.8974. The standalone probe uses the Windows system oneVPL dispatcher and a generated texture. It does not install a display driver, read display contents, or establish the IddCx surface behavior.

| Check | Observed result |
|---|---|
| Intel hardware D3D11 H.264 session | Opened successfully using oneVPL API 2.17 |
| oneVPL memory interface | Available, status 0 |
| 1080p60 H.264 format query | Preserved RGB4 with 4:4:4 input and NV12 with 4:2:0 input. The RGB4 query with 4:2:0 input was adjusted. |
| Regular BGRA synthetic texture | Shared-only import returned `MFX_ERR_MEMORY_ALLOC` (-4) |
| Share-enabled NV12 synthetic texture | Shared-only import returned `MFX_ERR_MEMORY_ALLOC` (-4) |
| Share-enabled BGRA alongside an externally bound device | Process exited with code 9 after entering the import step. An earlier WSL launch timed out. No encode result was produced. |
| Portable frame-state tests | Five passed, covering admission, accepted and busy submissions, accepted input without immediate output, and stale completions |
| Local upstream driver build | Windows MSBuild reached the project and failed with MSB4019 because the MSVC 14.51 props file was missing. |
| Hosted Windows x64 baseline | Five portable tests passed. The workflow built `MttVDD.dll` for x86-64 and included the INF, settings, and a CI test-signed catalog. [Windows x64 job](https://github.com/Dankular/RemView/actions/runs/46618530239/job/142541842140) |

The initial workflow also ran upstream's ARM64 job, which reported a missing InfVerif DLL and a linker code-generation error. RemView CI targets x64 for the Intel Arc milestone. The published x64 artifacts are development packages with a CI test certificate.

Run `Test-IntelRuntime.ps1` in 64-bit Windows PowerShell for a capability report. To run the synthetic shared-import diagnostic, add `-EncodeSyntheticFrame` and select `-SyntheticFormat BGRA`, `BGRAShared`, or `NV12Shared` in separate processes. Use the result's `Stage` and `Status` to distinguish capability queries from an actual encoded bitstream. A reported import error is evidence for the tested synthetic configuration only.

The original IddCx texture, safe surface reuse, sustained encode rate, and the 0.5 ms p95 target remain unverified. The direct encoder is not integrated into the display driver at this stage.

## Desktop Duplication and HEVC on Intel Arc

The Windows capture CLI was cross-built for x64 with MinGW and Intel oneVPL 2.17 headers, then run in the Windows 11 interactive desktop with the system oneVPL dispatcher. The captured output was the internal `\\.\DISPLAY1` panel at 1920×1080 and an actual 60 Hz. Both Desktop Duplication and oneVPL used Arc adapter LUID `00000000:0002DC0B`.

| Check | Observed result |
|---|---|
| Indirect displays | Both active DisplayLink GDI names resolved to DXGI outputs on Intel's rendering adapter even though their DisplayConfig source and target LUID differed. `DuplicateOutput1` returned `DXGI_ERROR_UNSUPPORTED`, and the legacy SDR call reached the desktop texture on both. |
| RGB4 input | HEVC REXT 8-bit 4:4:4 Query, Init, and readback succeeded. Shared-only import of the actual BGRA texture returned `MFX_ERR_MEMORY_ALLOC` (-4). |
| AYUV fallback investigation | oneVPL-owned AYUV had `BindFlags=0x208` and rejected a video-processor output view. A separate shareable AYUV render target also returned -4 from shared-only import. |
| Production AYUV path | BGRA converted to limited-range BT.709 AYUV in one D3D11 video-processor pass. The writable AYUV GPU texture was passed directly to oneVPL as external video memory. The allocator rejects CPU mapping. |
| HEVC bitstream | FFprobe identified `hevc`, `Rext`, `yuv444p`, 1920×1080, limited range, BT.709 primaries, transfer, and matrix. `trace_headers` confirmed `chroma_format_idc=3`, both bit-depth-minus-8 values equal to zero, `video_full_range_flag=0`, and color IDs all equal to one. |
| Frame-size hint | The Arc runtime retained general `MaxFrameSize` and cleared the separate I/P frame hints. At 12, 6, and 3 Mbps it retained limits of 60,000, 30,000, and 15,000 bytes. The same 1:1 chroma fixture produced IDRs of 54,958, 28,902, and 13,955 bytes respectively. The hint permits encoder overshoot. |
| Separate low-delay BRC experiment | The runtime accepted `LowDelayBRC=ON`, but the capped fixture attempt returned `MFX_ERR_GPU_HANG` (-21) on sync. The successful cases used the general `MaxFrameSize` hint with the runtime default for `LowDelayBRC`. |
| 1:1 chroma at 12 Mbps | The visible source had Cb and Cr parity differences of 86 and 78 in all three tiles and zero luma difference. Decoded capped HEVC retained Cb/Cr differences of 84.6/78.2 for vertical stripes, 85.5/77.6 for horizontal stripes, and 79.6/75.9 for the checkerboard, with zero luma difference. The test crop was 640×360 at screen pixel (640,348). |
| Short motion sample | 120 complete access units in 4.235 s including initialization, with 114 distinct decoded fixture IDs, 6 consecutive repeats, and 151 skipped fixture IDs. Encoder and stdout backpressure drops were zero. DXGI reported 112 accumulated frames. The maximum access unit was 55,331 bytes. Capture bookkeeping, source read and encode p95 were 0.05 ms, 3.65 ms and 9.60 ms. |

The active panel was running at 60 Hz. The moving sample falls short of a sustained 60 unique fps baseline. The ten-minute 120 Hz acceptance run, GPUView resource proof, access-lost recovery across a live host session, and client hardware decode and presentation remain unverified here.

### Physical 100 Hz run with a 120 fps capture ceiling

Windows listed DISPLAY16 and DISPLAY17 at 1920×1080. Both advertised 50, 60 and 100 Hz, with 100 Hz the maximum across all listed modes. DISPLAY16 switched from 60 to 100 Hz for this run and returned to 60 Hz afterward. A visible Win32 fixture updated a binary frame counter after each DwmFlush. The Arc encoded 600 HEVC 4:4:4 access units at a nominal 120 fps and 12 Mbps. All 600 decoded marker IDs were distinct. Elapsed time including initialization was 8.047 s (74.6 unique frames/s). DXGI reported 189 accumulated frames, and the application counted seven cadence drops, two output backlog drops and zero encoder-busy drops. Source-read and encode p95 were 3.00 and 9.35 ms respectively. These measurements cover host capture and encode. A true 120 Hz run needs an active output offering that mode.

### Matching capture to the physical 60 Hz mode

Two runs on DISPLAY16 used the same compositor-paced marker, Arc HEVC 4:4:4, 12 Mbps, and a 600-frame limit. The original software timestamp limiter dropped 19 updates. With that limiter bypassed at the confirmed 60/1 Hz source rate, it dropped zero. Across the final 569 decoded marker transitions, skipped IDs fell from 23 to 8 and repeated IDs went from zero to three. Total elapsed time including setup fell from 12.413 to 11.850 seconds. The revised run had a 104-ID jump between the first two frames and hardware encode p95 of 13.85 ms. This short host-side comparison measures capture continuity and includes encoder startup in the total.

### Freshness of the first encoded desktop frame at 60 Hz

On the same Arc path, a zero-time DXGI reacquire immediately before first hardware submission still delivered marker IDs 97 and 230 in the first two decoded pictures. Moving the reacquire after first hardware completion and encoding a fresh IDR when a newer desktop was ready produced IDs 195 and 197. That run delivered 600 distinct decoded marker IDs. Across the final 569 transitions it skipped three fixture IDs and repeated none. The 12.163 s total includes initialization. This measures first-picture freshness and continuity on one host. It does not measure connection-to-first-picture latency or Parsec performance.

### 600-frame Windows encrypted loopback on DISPLAY16 at 60 Hz

The moving Win32 marker ran on the physical 1080p monitor. The native Arc capture process fed the Go host, and a separate Windows viewer wrote the pinned-DTLS stream. At a 12 Mbps configured ceiling, the original viewer received 147/600 frames. Pacing changes alone yielded 212/600 in one run. The final combination of bounded pacing, encoder reset with a new coded sequence, and a 20 ms frame-size hint yielded 598/600 and 567/600 in consecutive runs. Host frame expirations were 0 and 13 respectively. The first recording decoded to 598 HEVC BT.709 yuv444p pictures with 597 distinct marker IDs. The 12.305 s and 12.341 s capture totals include initialization. These are short, same-machine runs with adaptive bitrate and no presentation timing.

A separate 360-frame Arc test issued rate changes from 12 to 9.6 and then 11 Mbps during capture. oneVPL read back both requested values on the same AYUV encoder with its original 750,000-byte buffer.

### Recovery, GPU waiting and viewer reassembly at 60 Hz

One instrumented 600-frame run delivered 552 frames. The host rejected three inputs at a full queue and another 29 while waiting for an IDR. Changing the local encoder retry interval from 250 ms to 50 ms at 60 fps delivered 597 in the next run with one input rejected awaiting an IDR. The viewer's network request throttle stayed at 250 ms. These are individual runs on a changing desktop.

A GPU completion event avoided CPU polling, but source-read p95 rose to 4.80–5.80 ms across three short runs versus 3.45 ms in the preceding query-based run. The host retains the D3D11 query and caches the output view for the encoder's existing AYUV surface. The event experiment delivered 593, 483 and 577 frames; the 483-frame run coincided with a race-suite invocation.

For the viewer, `go test ./session -run '^$' -bench BenchmarkVideoFragmentInsert -count=3` measures an unaligned 1,120-byte fragment with no overlap. Three 500 ms samples on WSL x86-64 fell from 3,178–3,287 ns to 127–142 ns per insert using 64-bit coverage masks and one payload copy. A separate test checks partial overlaps, repeated bytes, and conflicts.

With the query-based wait, cached output view, shorter local IDR retry, pooled loss sample, and word-wise reassembly, the next Windows loopback recording decoded to 586/600 pictures at 1920×1080 yuv444p. The sender reported zero packet losses, seven frame expirations, three full-queue rejections, and four inputs rejected awaiting IDR. Source-read p95 was 3.15 ms. The deadline and queue policy can therefore discard pictures even on a loss-free run.

### Native Intel viewer and two-monitor 60 Hz playback

A hardware-only oneVPL probe decoded the previous 600-picture Arc recording into 600 AYUV D3D11 textures (array size one, zero CPU access flags). The first input produced the first output. Decode submission through synchronization and handle inspection measured 3.23 ms median and 5.56 ms p95 in offline replay. A separate playback probe submitted all 600 to DXGI.

The integrated viewer accepts length-prefixed frames through `--native-player remview-player.exe`. In an encrypted Windows loopback session with the source on DISPLAY16 and playback positioned on DISPLAY17, the host captured 600 frames, the receiver reassembled 598, and the native player made 584 successful Present calls. The viewer counted 14 frames dropped while its bounded presentation queue was full or awaiting a recovery IDR. Both endpoints exited successfully. No DXGI displayed-frame statistic was available for this run. A successful Present call alone cannot establish time on screen.

### Adaptive display sharpening on Intel Arc

A single-monitor 1080p60 encrypted loopback run at a 3 Mbps host target requested 18% of the positive edge-enhancement range. The Arc driver reported a default of 44 and maximum of 64. Reading the stream filter back on the active video processor returned enabled at level 48. Both processes exited successfully. Of 180 captured pictures, the receiver reassembled 154, the native player decoded 138 and submitted 122 to DXGI. This run verifies the rate hint and GPU filter state. Image-quality improvement and the effect on frame latency still require a controlled A/B comparison.

### Nominal 60 Hz cadence on DISPLAY1

Windows reported 14274000/237888 Hz (about 60.003 Hz). With a 60 fps target the strict refresh comparison enabled the software limiter and discarded 33 of 633 acquired changes. With a 100 ppm tolerance the same 600-frame Arc loopback fixture reported zero cadence drops, five DXGI-accumulated frames, 595 pictures reassembled, 581 decoded, and 563 Present calls. The previous run had 562 Present calls. These single runs demonstrate the capture decision only. At a 30 fps target on the same panel the limiter remained active and discarded 140 of 290 acquired changes.

## NVIDIA NVENC and NVDEC qualification

Windows 11 Pro 10.0.22631. GeForce RTX 4060, driver 32.0.16.1692, as the only hardware adapter. The captured output was `\\.\DISPLAY1`, 3440×1440 at an actual 49.987 Hz (the panel's mode), so every unique-frame figure below is bounded by 50 Hz. The system had no oneVPL dispatcher (`libvpl.dll` failed to load with 0x8007007E), so no Intel path ran. The source was the live interactive desktop, which was playing video in a browser during the runs. Encode and read times therefore carry background load. The NVENC capture path uses the BGRA copy registered as ARGB, because NVIDIA's D3D11 video processor refused BGRA to limited-range BT.709 AYUV.

| Check | Observed result |
|---|---|
| HEVC bitstream | `Test-Capture.ps1` passed unchanged on 30 frames. FFprobe reported `hevc`, `Rext`, `yuv444p`, 3440×1440, limited range and BT.709 primaries, transfer and matrix. Its `trace_headers` check confirmed `chroma_format_idc = 3`. |
| NVDEC against software decode | The NVDEC presented back buffer and FFmpeg's software decode of the same access unit differed by at most 1 level per channel across the fixture (mean 0.01) and across a sparse whole-frame sample. This held at 12, 30 and 60 Mbps. |
| 1:1 chroma fixture (`remview-pattern --evidence`), screen reference | The fixture's own `-screen.bmp` was the reference. The three 196×328 tiles alternate pink and green on every pixel (parity of x, y, and x+y). The fixture was found in the NVDEC output by template matching, at screen pixel (1400,528). The share of pixels that landed on the correct colour class was 99.6/98.3/96.8% at 12 Mbps, 99.9/99.6/98.9% at 30 Mbps and 100.0/100.0/99.8% at 60 Mbps, per tile. Inverted-class shares were at most 3.2%. Mean per-channel error over the whole 640×360 fixture was 22.5, 15.6 and 8.4. Each stream had four access units, and the one-frame VBV limits each picture to roughly one frame of the configured rate. The fixture is the hardest possible chroma pattern, so the figures show what each rate allows. They show that chroma is full resolution and in phase, not a quality target. |
| Bitrate reset and IDR recovery | The capture process received `bitrate 4000`, `idr` and `bitrate 20000` over stdin during a 420-frame run. IDRs with VPS, SPS and PPS appeared at access units 0, 65, 139 and 214, that is, at the start, after each requested bitrate change and after the explicit command. All 420 pictures decoded with no FFmpeg warnings. P-frame mean size corresponded to 7.6 Mbps before the reset (content-limited under the 12 Mbps ceiling), 4.0 and 3.7 Mbps after the reset to 4 Mbps, and 11.5 Mbps after the raise to 20 Mbps (content-limited). |
| 120 fps ceiling | With a 120 fps target on the 50 Hz panel, 600 unique frames were encoded in 12.09 s. NVENC reported zero busy, cadence and backlog drops. Source-read and encode p95 were 8.15 and 9.80 ms under video load (3.55–4.25 ms and 4.2–5.75 ms in quieter runs). A true 120 Hz source was not available. |

### 600-frame Windows encrypted loopback with the NVDEC player

The loopback used the Go host with `--capture remview-capture.exe` and the viewer with `--native-player remview-player.exe`, over pinned DTLS on 127.0.0.1, at 3440×1440 and a 12 Mbps ceiling. The player's Intel session failed to open, and its auto mode used NVDEC, printing `Decoder: NVIDIA NVDEC`. The host captured 600 frames and sent 598 (two expirations). The viewer reassembled 598 and delivered 586 to the player, with 12 dropped while its bounded presentation queue was full or awaiting an IDR. NVDEC decoded and presented all 586: inputs 586, decoded 586, first output on input 1, present calls 586, and zero pictures superseded after decode. Both processes exited with status 0. Elapsed capture time was 12.04 s. Capture encode and source-read p95 were 5.75 and 3.55 ms.

### Marker continuity through the encrypted loopback

A second loopback run wrote the received stream to a file instead of the player. The moving marker was a 16-bit binary counter redrawn after each `DwmFlush` (about 50 Hz here). The host captured 600 frames and sent 561 (30 expirations, one full-queue rejection and eight rejections awaiting an IDR), and the viewer received 561. FFprobe reported `hevc`, `Rext`, `yuv444p`, `tv`, BT.709. All 561 pictures decoded and contained 552 distinct marker IDs. Across the 560 transitions there were nine repeats, 51 skipped IDs, a largest forward jump of 36 and no backward jumps. The first two decoded IDs were 196 and 197, so the first picture was fresh. These are short same-machine runs with adaptive bitrate and no presentation timing. Frame loss differs from run to run (598 and 561 delivered), as in the Arc loopback runs above.

### Not measured on NVIDIA

The Intel runtime path was not re-run in this session because no Intel adapter or oneVPL dispatcher was present. A 120 Hz source, the ten-minute acceptance run, sustained display statistics, a second physical endpoint, and DXGI displayed-frame counts remain unverified.
