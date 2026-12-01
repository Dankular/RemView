# Direct GPU game streaming

This document records the direct IddCx texture experiment and its original qualification milestone. The [technical specifications](../../specs/README.md) now define the Windows DXGI production path, HEVC 4:4:4 profile, and transport.

## Goal

Build a Windows game-streaming host and client using VirtualDrivers’ Virtual Display Driver, a BUD-inspired UDP protocol, and a custom virtual USB gamepad driver. Keep the original desktop texture in GPU memory through hardware encoder submission. Make the display loop’s overhead measurable.

## Display and encoder

Start from [VirtualDrivers revision `d7244969`](https://github.com/VirtualDrivers/Virtual-Display-Driver/tree/d7244969b2aa8bb38e76d79505eda217996cefea). Use the existing monitor configuration, render adapter selection, and IddCx frame acquisition. Add the encoder handoff at the [successful acquire branch in `SwapChainProcessor::RunCore()`](https://github.com/VirtualDrivers/Virtual-Display-Driver/blob/d7244969b2aa8bb38e76d79505eda217996cefea/Virtual%20Display%20Driver%20%28HDR%29/MttVDD/Driver.cpp#L3380-L3404).

The loop acquires a surface, submits its original D3D11 texture to a hardware encoder on the same adapter when capacity is available, and notifies IddCx of frame processing. Raw pixels stay on that texture through submission. Use preallocated submission state and compressed output buffers. If the encoder is busy, skip submission and acknowledge the frame promptly. Process completed bitstreams, collect detailed diagnostics, and send packets outside the display loop. The streaming service receives compressed bytes and frame metadata.

Start with H.264 SDR on the Intel Arc 130V, using the [oneVPL D3D11 surface import API](https://intel.github.io/libvpl/latest/programming_guide/VPL_prg_surface_sharing.html). Request shared import only and check the import mode returned by the runtime. Verify that the encoder can import the real IddCx texture and that the input read completes or is ordered before Windows can reuse the surface. Verify that ordering independently of the [IddCx frame completion](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/iddcx/nf-iddcx-iddcxswapchainfinishedprocessingframe) callback, which acknowledges GPU submission. If the texture, H.264 input format, or synchronization contract is unsupported, surface that result and leave direct streaming unavailable on that configuration. On mode changes or device removal, retire the encoder state only after outstanding surface use is safe. Intel Arc is the first target. NVIDIA validation and 10-bit HDR are later stages.

## Transport and gamepad

Use authenticated WebSocket signaling to exchange session parameters and endpoint candidates. Use [ICE with STUN](https://www.rfc-editor.org/rfc/rfc8445) to establish a direct UDP path and [TURN](https://www.rfc-editor.org/rfc/rfc8656) for relay fallback. Bind the peers’ DTLS certificates to the authorized pairing session before accepting media or input.

Use sequence numbers, ACKs, RTT estimates, and keepalives. Pace sends and lower the encoder’s rate when queueing or persistent loss rises. Give video packets a delivery deadline. Give input priority, with reliable button transitions and periodic full-state snapshots. Sequence the transitions and snapshots together so stale data cannot restore an old button or axis state. Send a neutral report on disconnect or input timeout. The Windows host service submits reports through a restricted local interface to the custom [KMDF/UdeCx](https://learn.microsoft.com/en-us/windows-hardware/drivers/usbcon/writing-a-ude-client-driver) gamepad driver. The initial target is a standard USB HID gamepad. XInput compatibility requires its own test target.

## First milestone

Prove direct texture encoding before integrating networking or input. On the Windows 11 host with the Intel Arc 130V, encode a continuously changing 1080p60 SDR pattern for ten minutes. Capture these measurements alongside an upstream driver baseline on the same hardware.

- Confirm that encoder input references the acquired texture. Use a GPU trace to look for raw-frame staging, readback, or application-side texture copies.
- Target at most 0.5 ms p95 of CPU work in the active per-frame loop. Measure acquire, submission, and acknowledgement separately. Exclude the idle event wait and report GPU encode latency separately.
- Deliver a sustained 60 fps under normal load. Report skipped frames and queue depth. Stall the downstream consumer and verify that the display loop keeps acknowledging frames and that the bitstream queue stays bounded.
- Decode a pattern with visible frame identifiers and check for corrupt, repeated, or out-of-order frames after backpressure and a display mode change. Track surface reuse and encoder completion independently.

After the local encode gate passes, add a client and the controller path over LAN. Test packet loss, reordering, reconnect, button tap delivery, and neutral-on-disconnect before enabling WAN discovery and relay fallback.
