# RemoteView

RemoteView is a Windows project for low-latency game and desktop streaming with remote gamepad input. This repository is `Dankular/RemView`.

## Architecture

| Component | Role |
| --- | --- |
| Virtual display | VirtualDrivers’ Virtual Display Driver provides the Windows virtual monitor, display modes, and IddCx frame loop. Its source is included here as the display component. [Upstream VDD](https://github.com/VirtualDrivers/Virtual-Display-Driver) |
| Video | The Windows capture tool selects a DXGI output and configures a hardware HEVC 4:4:4 encoder: Intel oneVPL or NVIDIA NVENC, chosen from the capture adapter. [Capture build and qualification](native/video/README.md) |
| Playback | The native Windows player decodes with oneVPL on Intel or NVDEC on NVIDIA and presents through a low-latency flip-model swap chain. `--decoder auto` tries Intel first and falls back to NVDEC. [Player decoders](native/video/README.md#player-decoders) |
| Network | The host and viewer support pinned DTLS 1.2 over direct UDP or ICE, with WSS pairing, local STUN/TURN coverage, and a BUD-inspired transport. [Runtime](runtime/README.md) |
| Input | The Linux bridge forwards raw HID reports and feedback through UHID, with an Xbox-style evdev/uinput fallback. Windows-host virtual USB support is in design. [Native USB design](docs/specs/native-usb-controllers.md) |

## Current milestone

Windows x64 CI builds the upstream display-driver baseline and runs five portable frame-state tests. The Intel Arc probe has verified oneVPL 2.17 and a D3D11 H.264 session. We are qualifying the GPU surface handoff and a **1080p120 HEVC 4:4:4** profile, starting with 1080p60 and a **0.5 ms p95** active capture-loop target. [Intel Arc results](tools/direct-encode/results.md)

NVIDIA is supported end to end on GeForce hardware with HEVC 4:4:4 (Pascal or later): NVENC on the capture side and NVDEC in the player. On an RTX 4060 at 3440×1440 the stream passes the repo's `Test-Capture.ps1` checks, NVDEC output matches software decode within one level, one-pixel chroma alternation survives with 97–100% of pixels on the correct colour, and a 600-frame encrypted loopback decoded and presented every delivered picture. The Intel path was not re-run there. [NVIDIA results](tools/direct-encode/results.md#nvidia-nvenc-and-nvdec-qualification)

The runtime has carried a lossless software-generated 1080p60 4:4:4 fixture through its complete WSS, ICE, and DTLS path. The decoded pixels matched the input. The Windows hardware stream and end-to-end latency remain qualification targets.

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

## Node network and remote input

A hub lists enrolled machines; pick one and drive its keyboard and mouse while video streams peer to peer. Input is injected through the `remview-hid` virtual HID driver, not `SendInput`.

```powershell
# on the hub machine (Linux or Windows)
remview-hub serve --data DIR --public-ip IP          # HTTPS 443 (default flag :8444), STUN/TURN UDP 3478, relay UDP 49152-49252
remview-hub node code --data DIR --id pc-host --name "Office PC" --host --controllers pc-view
# on each node
remview node enroll --hub https://IP --pin <hub fingerprint> --code <CODE>
remview node host --km --capture remview-capture.exe --monitor '\.\DISPLAY1'   # elevated, signed-in session
remview node connect --km                                                         # pick a machine; Ctrl+Alt+Shift+F12 releases input
```

`scripts/install-host-node.ps1` runs the host at logon. Designs and open items: [remote input](docs/specs/remote-input.md), [node registry](docs/specs/node-registry.md), [relay](docs/specs/relay.md).

## Client app

`client/` holds a Windows app (WPF, .NET 8) for picking a host and joining it: enroll with a pairing code, see which machines you may control and which are online, press Join. See [client/README.md](client/README.md). Build with `powershell clientuild.ps1`.
