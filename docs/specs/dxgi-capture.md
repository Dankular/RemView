# DXGI capture specification

## Reference evidence

Parsec documents Desktop Duplication, GPU-resident desktop capture, and GPU color conversion in its Windows pipeline. In Parsec `150-104a`, REA identified the application DLL separately from the display driver. The app imports `CreateDXGIFactory1`, `CreateDXGIFactory2`, and `D3D11CreateDevice`, and contains DXGI capture error strings. Both display-driver artifacts register a Windows display device through UMDF and IddCx. The current RemView build uses the upstream VDD frame loop, which acquires and acknowledges surfaces while leaving frame processing open. [Parsec engineering write-up](https://parsec.app/blog/description-of-parsec-technology-b2738dcc3842) · [Upstream frame loop](https://github.com/VirtualDrivers/Virtual-Display-Driver/blob/d7244969b2aa8bb38e76d79505eda217996cefea/Virtual%20Display%20Driver%20%28HDR%29/MttVDD/Driver.cpp#L3265-L3404) · [Artifact evidence](README.md)

## Production path

VirtualDrivers’ VDD owns the identity, supported modes, and lifetime of the virtual monitor. The capture and encoder components run together in a Windows process associated with the interactive desktop. The service handles pairing and streams compressed packets. The source is initially a single selected monitor on Windows 11 x64.

1. Resolve the selected monitor to its display target and adapter LUID using Windows display configuration. Enumerate the corresponding `IDXGIAdapter` and `IDXGIOutput`, then create the D3D11 device with that adapter. Verify the adapter LUID at capture and encoder initialization.
2. Use `IDXGIOutput5::DuplicateOutput1` to request backend-supported RGB formats, including `DXGI_FORMAT_B8G8R8A8_UNORM` for SDR. When `DuplicateOutput1` is unavailable, use `DuplicateOutput` for the SDR BGRA path. Record the actual `DXGI_FORMAT`, dimensions, rotation, and frame metadata. [Microsoft Desktop Duplication](https://learn.microsoft.com/en-us/windows/win32/direct3ddxgi/desktop-dup-api) · [DuplicateOutput1](https://learn.microsoft.com/en-us/windows/win32/api/dxgi1_5/nf-dxgi1_5-idxgioutput5-duplicateoutput1)
3. Wait for duplication frames using `AcquireNextFrame` with a bounded 5 ms wait. Check the stop request before each wait and when it returns. On a successful acquire, use the `IDXGIResource` as an `ID3D11Texture2D` and submit on the existing device. When encoder capacity is unavailable, acknowledge the acquisition and resume capture. Keep the queue bounded to the most recent eligible work.
4. Match each successful acquire with exactly one `ReleaseFrame`. Keep source access within the duplication lease and ensure the final source read finishes or is ordered before release. A COM reference by itself does not extend the lease. If the encoder requires a full-resolution format transform, complete the source read in that same-GPU transform and let the encoder retain its own output texture. The capture thread performs no bitstream delivery or network waits. [ReleaseFrame lifetime](https://learn.microsoft.com/en-us/windows/desktop/api/DXGI1_2/nf-dxgi1_2-idxgioutputduplication-releaseframe)

### Frame contract

A frame carries capture generation, strictly increasing frame number within that generation, QPC timestamp and counter frequency, adapter LUID, dimensions, rotation, actual pixel format and color state, an `ID3D11Texture2D` lease, and pointer metadata. Use `LastPresentTime` for a changed desktop image. Treat pointer-only and elapsed-timeout returns as separate events. A cursor already drawn into the source requires no additional blend. Otherwise provide the cursor shape and position for composition in the existing GPU render pass when a cursor is requested. Preserve Windows’ masking of protected content.

### Pacing and recovery

In change-driven mode, submit the latest changed image at or below the negotiated cadence. In constant-FPS mode, re-present the last decoded frame at the client when the desktop is static. Send a fresh frame when there is a real change or when recovery requires an independent frame. Report repeats separately from unique frames for all performance claims.

On `DXGI_ERROR_ACCESS_LOST`, display removal, mode change, adapter change, or device loss, stop submissions, safely retire the outstanding lease, and replace capture state. Increment the generation and send a new format message before publishing video from it. Display disconnection or protected desktop access enters a waiting state until an authorized display is available. Use event-driven rediscovery with bounded retry backoff.

The direct IddCx-to-encoder experiment is an alternate measurement path. It must prove safe surface reuse and a material latency advantage under the same workload before adoption. The existing IddCx completion call alone establishes submission, not input-read completion. [IddCx completion contract](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/iddcx/nf-iddcx-iddcxswapchainfinishedprocessingframe)

## Acceptance evidence

- Prove a 1080p60 hardware baseline, then sustain at least 99% of **120 unique frames per second** over ten minutes at 1080p on a continuously changing test pattern. Measure 144 Hz and 240 Hz as separate capability profiles. Mode advertisement and repeated frames do not count toward unique throughput. [Parsec frame statistics](https://support.parsec.app/hc/en-us/articles/32381603663636-Stream-Overlay-Stats-and-Logging) · [Parsec’s 240 FPS experiment](https://parsec.app/blog/parsec-game-streaming-total-latency-at-240-frames-per-second-c0818cc0daa5)
- Measure active capture-loop work against **0.5 ms p95** and record acquire wait, source-read completion, encoder time, dropped frames, and queue depth independently. A 120 Hz frame interval is 8.33 ms. Sample Windows GPU/CPU activity with ETW and inspect resource use with GPUView. Prove the source texture is read by the encoder or one necessary same-GPU conversion pass. [GPUView](https://learn.microsoft.com/en-us/windows-hardware/drivers/display/using-gpuview)
- Exercise unplug, mode change, device loss, pointer-only updates, encoder stalls, and a static desktop. Use rendered frame IDs to detect repeats, corruption, or output from an old generation.
