# RemoteView runtime

Build the host, viewer, and optional signaling service from the repository root with Go 1.24 or later.

```sh
go -C runtime build -o ../out/remview ./cmd/remview
go -C runtime build -o ../out/remview-signaling ./cmd/remview-signaling
go -C runtime test -race ./...
```

Use paths ending in `.exe` when building on Windows. The transport tests open local UDP and TLS sockets and start local STUN and TURN fixtures.

## Direct UDP

Use a fresh identity file per connection. Each endpoint gives its printed fingerprint to the other through a trusted channel.

```sh
remview identity --out host.pem
remview identity --out viewer.pem
```

In the examples, the two listen addresses are on the same machine. For a LAN session, use each endpoint's actual LAN IP and provide the matching peer address on the opposite endpoint.

```sh
remview host --listen 127.0.0.1:17600 --peer 127.0.0.1:17601 \
  --identity host.pem --peer-fingerprint VIEWER_SHA256 --input fixture.au

remview viewer --listen 127.0.0.1:17601 --peer 127.0.0.1:17600 \
  --identity viewer.pem --peer-fingerprint HOST_SHA256 --output received.hevc
```

A fixture file contains a four-byte big-endian access-unit length followed by the complete Annex B HEVC access unit, repeated for every frame. The runtime verifies the first IDR, the VPS/SPS/PPS, and the 8-bit 4:4:4 SPS geometry. You can check a file with `remview inspect --input fixture.au`. Set matching `--width`, `--height`, and `--fps` on the host and suitable limits on the viewer when using a different profile.

For Windows hardware capture, replace `--input fixture.au` with `--capture remview-capture.exe --monitor '\\.\DISPLAY1'`. Discover the appropriate output with `remview-capture.exe --list-monitors`. The capture process accepts the runtime's bitrate and IDR commands on stdin. See the [native capture build](../native/video/README.md).

For native Windows playback on Intel or NVIDIA hardware, use `--native-player remview-player.exe` on the viewer in place of `--output`. The native child consumes length-prefixed HEVC and uses oneVPL on Intel or NVDEC on NVIDIA (Intel first, then NVDEC when Intel is unavailable). The Intel path decodes to 8-bit AYUV video memory, and uses a D3D11 video processor and two-buffer waitable flip-discard swap chain to show the stream. This version supports a constant resolution per session. Its present-call counter measures submitted pictures.

When streaming from the native capture process, the host adds a 26-byte HEVC suffix SEI to IDRs with the requested display sharpening strength. The strength increases as the encoder target falls below 12 Mbps at 1080p60, scaled by pixel rate. The native viewer applies the hint in the existing D3D11 conversion when the adapter supports edge enhancement. Use `--no-sharpen` on the viewer for an unfiltered comparison.

The viewer can write Annex B HEVC to a new file or send it to `--player ffplay` for diagnostic presentation. The optional `--hwaccel` argument selects a decoder supported by the installed player. Verify the actual decoder and presentation path separately.

## WSS and ICE

Configure the service with a TLS certificate for its hostname and distinct high-entropy tokens for the host and viewer. Save the tokens in private files on their respective endpoints. Provide their SHA-256 digests to the signaling service.

```sh
remview-signaling --listen 127.0.0.1:17690 --cert server.pem --key server-key.pem \
  --host host --viewer viewer --host-token-sha256 HOST_TOKEN_SHA256 \
  --viewer-token-sha256 VIEWER_TOKEN_SHA256
```

Replace each endpoint's direct addressing and fingerprint flags with the corresponding WSS options. The service authorizes one known host and viewer per exchange. WSS closes after pairing. Active connections use peer consent and DTLS teardown, with service-side revocation pending. `--signal-ca` trusts a private CA for the connection. A publicly trusted service certificate uses the system trust store.

```sh
remview host --identity host.pem --input fixture.au \
  --signal wss://signal.example.net/v1/signaling --device host --peer-device viewer \
  --signal-token-file host.token

remview viewer --identity viewer.pem --output received.hevc \
  --signal wss://signal.example.net/v1/signaling --device viewer --peer-device host \
  --signal-token-file viewer.token
```

With no ICE options file, the endpoints gather local UDP candidates. Use `--ice-config` on each endpoint to configure STUN or TURN. Keep the file private when it contains TURN credentials. `RelayOnly` requires a working authenticated UDP TURN server.

```json
{
  "Servers": [
    {"URL": "stun:stun.example.net:3478"},
    {"URL": "turn:turn.example.net:3478?transport=udp", "Username": "user", "Password": "password"}
  ],
  "RelayOnly": false,
  "IncludeLoopback": false
}
```

## Linux controllers

Native forwarding requires a wired `/dev/hidrawN` endpoint at the viewer and an accessible `/dev/uhid` at the host. The host authorizes the exact report descriptor as well as the USB vendor and product IDs.

```sh
remview pad-info --hidraw /dev/hidraw0
```

Add `--hidraw /dev/hidraw0` to the viewer. Add `--uhid /dev/uhid --pad-id 054c:0ce6 --pad-descriptor-sha256 DIGEST` to the host. Take the ID and digest from a controller that you trust. Native records carry input, output, and feature transactions in both directions.

For the normalized Xbox-compatible path, use `--evdev /dev/input/eventN` on the viewer and `--uinput /dev/uinput` on the host. This mode carries axes, buttons, and ordered button transitions. It releases them on timeout and ends the virtual attachment. Xbox force feedback over this normalized network mode remains open.

## Windows chroma fixture

Build the client-area pattern and run it on the selected display. The `--evidence` prefix creates a reference BMP and a desktop screenshot of the visible window, each 640 × 360 pixels.

```powershell
cmake -S native/pattern -B out/chroma-pattern
cmake --build out/chroma-pattern --config Release
.\out\chroma-pattern\Release\remview-pattern.exe --evidence "$env:TEMP\remview-chroma"
```

The local Windows observation preserved all 192,864 alternating-color positions in the three tiles. The captured RGB palette differed from the generated palette. REA recorded zero changed pixels in the position comparison under `ev_d4d6ab6bab38fde8769a7b81630e9dcae3c371c52a6b62901378f85b5220edfe` and recorded the raw RGB difference under `ev_064912812adf292e37e66330bb449475c0bac1562476777a6c4cfae544f89299`.

## Qualification scope

Local fixtures have exercised 1080p60 and 1080p120 4:4:4 with exact decoded pixels over WSS, ICE, and DTLS. Local tests also cover STUN, TURN, authentication failure, packet loss recovery, and controller teardown. The Linux controller tests use synthetic devices inside runsc. In a Windows loopback test, the host sent one Intel Arc hardware-encoded 1080p 4:4:4 frame over pinned DTLS and the viewer's received stream decoded successfully. Sustained capture, a second physical endpoint, the Windows UdeCx controller driver, and hardware controller feedback require separate qualification.
