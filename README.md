# RemoteView

RemoteView is a Windows project for low-latency game and desktop streaming with remote gamepad input. This repository is `Dankular/RemView`.

## Architecture

| Component | Role |
| --- | --- |
| Virtual display | VirtualDrivers’ Virtual Display Driver provides the Windows virtual monitor, display modes, and IddCx frame loop. Its source is included here as the display component. [Upstream VDD](https://github.com/VirtualDrivers/Virtual-Display-Driver) |
| Video | RemoteView’s design captures the selected virtual monitor with DXGI and passes GPU-resident textures into hardware HEVC 4:4:4 encoding. Intel Arc is the first target. |
| Network | RemoteView’s planned UDP transport uses authenticated peer discovery, DTLS, selective retransmission, and encoder bitrate feedback. |
| Input | RemoteView’s planned KMDF/UdeCx driver presents a remote controller to Windows as a virtual USB gamepad. |

## Current milestone

Windows x64 CI builds the upstream display-driver baseline and runs five portable frame-state tests. The Intel Arc probe has verified oneVPL 2.17 and a D3D11 H.264 session. We are qualifying the GPU surface handoff and a **1080p120 HEVC 4:4:4** profile, starting with 1080p60 and a **0.5 ms p95** active capture-loop target. [Intel Arc results](tools/direct-encode/results.md)

The [technical specifications](docs/specs/README.md) cover DXGI capture, hardware encoding, DTLS sessions, and the BUD-inspired UDP transport.

## Development

```sh
git clone --recurse-submodules https://github.com/Dankular/RemView.git
cd RemView
cmake -S tests/direct-encode -B out/direct-encode-tests -DCMAKE_BUILD_TYPE=Release
cmake --build out/direct-encode-tests --config Release
ctest --test-dir out/direct-encode-tests -C Release --output-on-failure
```

The [Windows build workflow](.github/workflows/ci-validation.yml) publishes a test-signed x64 driver package. See the [design](docs/superpowers/specs/2026-12-01-direct-gpu-streaming-design.md) and [Intel Arc implementation plan](docs/superpowers/plans/2026-12-01-intel-arc-direct-encode.md) for build and validation details.

## Upstream attribution

The display component comes from the VirtualDrivers project and Microsoft’s original IddCx sample. Upstream documentation covers standalone VDD releases, configuration, and contributor credits. [Upstream VDD documentation](https://github.com/VirtualDrivers/Virtual-Display-Driver/blob/d7244969b2aa8bb38e76d79505eda217996cefea/README.md) · [MIT license](LICENSE)
