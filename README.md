# RemoteView

RemoteView is a Windows project for low-latency game and desktop streaming with remote gamepad input. This repository is `Dankular/RemView`.

## Architecture

| Component | Role |
| --- | --- |
| Virtual display | VirtualDrivers’ Virtual Display Driver provides the Windows virtual monitor, display modes, and IddCx frame loop. Its source is included here as the display component. [Upstream VDD](https://github.com/VirtualDrivers/Virtual-Display-Driver) |
| Video | RemoteView’s design submits the original GPU texture from that frame loop to a hardware encoder. Intel Arc is the first target. |
| Network | RemoteView’s planned UDP transport uses authenticated peer discovery, DTLS, selective retransmission, and encoder bitrate feedback. |
| Input | RemoteView’s planned KMDF/UdeCx driver presents a remote controller to Windows as a virtual USB gamepad. |

## Current milestone

Windows x64 CI builds the upstream display-driver baseline and runs five portable frame-state tests. The Intel Arc probe has verified oneVPL 2.17 and a D3D11 H.264 session. Direct import of the original IddCx texture, safe reuse, and the target of **1080p60 with 0.5 ms p95 active frame-loop work** remain under qualification. [Intel Arc results](tools/direct-encode/results.md)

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
