# RemoteView technical specifications

RemoteView uses VirtualDrivers’ virtual monitor with a Windows DXGI capture and hardware encoding pipeline. The first qualified media profile targets **1080p120 HEVC 4:4:4 on Intel Arc**, after 1080p60 bring-up. The same hardware, test pattern, selected display mode, and link should be used for a fair Parsec comparison.

| Specification | Defines |
| --- | --- |
| [DXGI capture](dxgi-capture.md) | Monitor and adapter selection, frame lease, capture pacing, recovery, and measurement |
| [Hardware encoder](hardware-encoder.md) | Full-chroma HEVC negotiation, GPU surface handoff, rate control, and bitstream proof |
| [DTLS session](dtls-session.md) | Authorized pairing, ICE/STUN/TURN, mutual authentication, and session lifecycle |
| [BUD-inspired UDP transport](bud-transport.md) | RemoteView wire format, ACKs, retries, pacing, video, audio, and gamepad input |
| [Native USB controllers](native-usb-controllers.md) | Proposed Windows driver and wired qualification for Xbox and DualSense |

## Evidence ledger

The comparison used REA MCP package inventory, safe extraction, and PE resources. Import tables and string locations came from offline PE tools. The statements below are scoped to those artifacts and Parsec’s public engineering material.

| Reference | Findings | REA evidence |
| --- | --- | --- |
| Parsec VDD `0.45.0.0`, `mm.dll` | The INF binds `Root\Parsec\VDA` through UMDF and IddCx. The DLL includes a UMDF entry point, DXGI and D3D11 imports, and display lifecycle diagnostics. | `ev_c549a8b68aa8cf87b56883138cb2c310d36d07a33ddde1d9b4355b727250fecc` |
| RemView Windows x64 baseline, `MttVDD.dll` | The INF binds `Root\MttVDD` through UMDF and IddCx. The DLL has the same type of UMDF entry, DXGI and D3D11 imports. The corresponding upstream source acquires and acknowledges surfaces. [Build](https://github.com/Dankular/RemView/actions/runs/46619306712) | `ev_53e7bd2708b4a1b3bd8c189f529a3dd339e0c36b2cb0b376b71532443dc95de4` |
| Parsec Windows portable ZIP | REA verified separate entries for the loader, `parsecd-150-104a.dll`, the service, and the virtual USB installer. [Portable package](https://builds.parsec.app/package/parsec-flat-windows.zip) | `ev_b5515fc4c5f90cce783d36ef1760af84188d023a5b30cb5566a1663e2553164e` |
| Parsec `parsecd-150-104a.dll` | Imports D3D11, DXGI, Winsock, and XInput. Strings identify Intel, AMD, and NVIDIA encoder paths, `DTLS` and fingerprint verification, `bud_write_packet`, STUN, and HEVC 4:4:4 settings. | `ev_d59659d85a8ebdf013bd36e1b9bbaa3e34aecca728f16b34f0288efe0b1ae008` |
| Parsec USB adapter `parsecvusba.sys` in installer `0.3.10.0` | The INF registers a separate Windows USB driver for `Root\Parsec\VUSBA`. The binary exposes WDF binding and a `UdeCx` class string. | `ev_9cf5424185631978dd453b29abbfe954add5ccc5c4f7e17c8615deac7bc4617d` |

The reviewed VDD and portable archives were analyzed offline. There is no matched Parsec and RemoteView session capture for frame timing, configured encoder behavior, protocol state, or controller latency. Source and static evidence establish architecture, while the acceptance checks in each specification define what a live comparison must prove.

### Intel encode and congestion code in the supplied streaming DLL

For `parsecd-150-104a.dll` (SHA-256 `8c8c4299ddf503b2c25c0905b0a0820f3e8238c252e9ace37bf25964ef4a8f6f`), REA MCP disassembled selected x64 instruction ranges extracted byte-for-byte and mapped at their original virtual addresses. The PE import table and RIP-relative diagnostic strings identify the referenced routines.

- In the function labeled `mfxe_encode`, the success branch of the call at RVA `0x65782` loads the returned sync point and calls a second routine at RVA `0x657d8`, with `0xffffffff` in the third argument. The two error paths name `MFXVideoENCODE_EncodeFrameAsync` and `MFXVideoCORE_SyncOperation`. This Intel path waits for the submitted encode inside the same function. Thread overlap elsewhere and actual wait durations require runtime measurements. REA evidence `ev_c19b8524afbd3acc7b15e36404193fdcb18d243c5f5e22f898dccbc2dffdfa6e`.
- The congestion diagnostic labels its two integer operands `cwindow` and `dz`. The path at RVA `0x3d869` requires an unsigned window value above 100, then compares the floating-point ratio of the second operand to that window against a table entry. The diagnostic alone does not establish the units or identify either integer as packet loss. REA evidence `ev_b4360cfe4be6d9251c9bc2f2068d727dd45c881ac522c52a1843a96d0c5049c4`.
- At RVA `0x98af3` the binary passes 1 to a wrapper that calls the imported `timeBeginPeriod`. Its measured latency benefit and the scope of that timer request remain unknown. REA evidence `ev_e3732f5479ed4402d35dee34c24b8b8c36df620a7ad441581ee7aa1099e101fd` and `ev_f88875b11ae6b4219f1bdf58194ee273f667927b8bf86e6791951b9128ee0647`.

The D3D11 viewer path builds a `DXGI_SWAP_CHAIN_DESC1` with two buffers (RVA `0xefece`), `FLIP_DISCARD` (RVA `0xefed6`), and the frame-latency waitable-object flag (RVA `0xefeec`). It calls `GetFrameLatencyWaitableObject` and passes 1 to the swap-chain maximum-frame-latency setter at RVA `0xf00a5`. These are values from one Windows renderer in the supplied DLL. REA evidence `ev_4149221ba080c0b16525d7cc1a524afbd6b5bba6b2e4fc3f56d976c8212bf9e0`.

## Validation order

1. Compare Windows monitor mode and adapter identity, then trace DXGI capture and texture lifetime.
2. Confirm actual HEVC 4:4:4 headers and decoded chroma detail. Measure unique frame cadence and stage latency on the Intel hardware.
3. Qualify direct and relayed DTLS connections and endpoint authentication with authorized traffic captures.
4. Measure BUD-style pacing, selective recovery, and controller latency under repeatable loss and queueing. End-to-end claims require the same negotiated resolution, codec, chroma, and frame rate on both stacks.
