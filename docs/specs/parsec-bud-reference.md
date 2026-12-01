# Parsec BUD on Windows, build 150-104a

The official portable ZIP retrieved on 2026-12-01 matched the supplied archive byte for byte (SHA-256 `f3060956a2bca1347765443f6a4e8884a10e845b7bcfbf5bf53dee1eae2d7fee`). Its streaming library is `parsecd-150-104a.dll`, SHA-256 `8c8c4299ddf503b2c25c0905b0a0820f3e8238c252e9ace37bf25964ef4a8f6f`. All addresses below are RVAs in that DLL. REA MCP disassembled byte-for-byte excerpts at their original virtual addresses. These findings describe static Windows send and receive paths. Deployment on other channels, runtime profile choice and live peer interoperability remain unverified. [Windows portable package](https://builds.parsec.app/package/parsec-flat-windows.zip)

## Inner packet, before encryption

| Byte offset | Encoding | Evidence from writer and reader |
| --- | --- | --- |
| 0 | u8 | Writer emits version 1. Receiver requires 1 and at least seven bytes. |
| 1 | u8 | Kind and flags. Accepted combinations at the common flag check are `01`, `21`, `02`, `12` and `08` (hex). |
| 2 | u8 | Channel index, 0 through 18 inclusive. |
| 3–6 | u32, big-endian | Per-fragment sequence number in the data writer. The feedback writer also places a number here. Receiver excludes `ffffffff`. |
| 7 onward | Kind-specific | Fragment bytes and metadata, or a per-channel feedback vector. |

The fragment producer at `0x3d430` starts the first body with four big-endian bytes derived from the message length and can append caller-provided prefix bytes. It emits kind `01` while bytes remain and `21` on the final fragment, including a single-fragment message. The seven-byte common header alone therefore understates first-fragment overhead.

The feedback writer at `0x3c670` emits exactly **83 plaintext bytes**. Bytes `7 + 4*i` through `10 + 4*i` encode channel entry `i` in big-endian order for all 19 channels. The receiver at `0x3cbe0` advances stored per-channel progress when the received value is greater. The data-receipt branch calls this writer at `0x3caee`. The worker also calls it with kind `08` at `0x3ce35`. The channel-to-media assignments and the full state transition for `12` remain unresolved.

## Encrypted send path

The writer at `0x3beb0` caps its plaintext input at **1,200 bytes**, including the inner header. On the examined direct send path, the socket buffer length is plaintext length `N + 29`, giving a maximum of **1,229 UDP payload bytes**, before UDP and IP headers. This is a ceiling for that writer. A negotiated path can use smaller packets.

| UDP payload offset | Value written by this path |
| --- | --- |
| 0–2 | Literal `17 fe fd` |
| 3–10 | Eight-byte network-order counter value |
| 11–12 | Network-order 16-bit value. At `0x3bf5e` the writer passes `(N + 29) + 16` to the conversion routine. Its meaning to the peer remains unverified. |
| 13–28 | 16-byte crypto output area |
| 29 onward | Encrypted body output |

The literal prefix resembles a DTLS application-data record. The observed arithmetic at offsets 11–12 warrants a matched packet trace before treating it as a standard DTLS record-length field. RemoteView uses its own DTLS framing. [RemoteView session specification](dtls-session.md)

## Congestion and timing thresholds

At `0x3d869` the unsigned window must **exceed 100**. At `0x3d896` the routine divides the diagnostic operand `dz` by `cwindow` in single precision. It takes the congestion branch only if that ratio **exceeds** the selected row’s third float. Equality at either boundary skips the branch.

| Row index | Timing multiplier | Timing additive term | Congestion ratio threshold |
| --- | ---: | ---: | ---: |
| 0 | 0 | 0 | 0 |
| 1 | 1.1 | 20 | 0.15 |
| 2 | 1.5 | 50 | 0.35 |

These are the first three 12-byte rows at RVA `0x32b060`, shown rounded from little-endian binary32. The queue scanner at `0x3c58a` reads the first two columns and compares timing values against `multiplier × sample + additive term`. The ACK-processing path at `0x3cb68` updates an integer timing estimate using 90% of its previous value and 10% of the new elapsed-time sample scaled by 1,000, then truncates the result. The runtime default row, timing units and physical meaning of `dz` remain unverified. In particular, 0.15 and 0.35 cannot yet be interpreted as link packet-loss rates.

## Implementation map

| RVAs | Role in this build | RemoteView comparison |
| --- | --- | --- |
| `0x3baa0`, `0x3bb90`, `0x3d6f0` | Channel queue setup, connection initialization, cleanup | Session and channel lifecycle |
| `0x3d430`, `0x3c230` | Send-side fragmentation and receive-side insertion. Sequence-indexed slot calculations use modulo 4,000. | Video fragmentation and reassembly |
| `0x3c0d0`, `0x3beb0`, `0x3c780` | Packet write, encrypted socket output, receive dispatch | DTLS application records and packet dispatch |
| `0x3c670`, `0x3c3a0`, `0x3cc80` | Channel feedback serialization, queued packet scan and send, BUD worker | ACK tracking, retry and pacing loop |
| `0x3d800` | Window and ratio decision | Congestion feedback to encoder rate control |

RemoteView v1 uses a 28-byte inner header with a 64-bit selective ACK mask. Parsec amortizes per-channel progress across a dedicated 83-byte feedback packet. Comparing their overhead requires counting data fragments, feedback packets, retries and encrypted bytes across the same workload. A header-size difference alone cannot predict frame latency. [RemoteView wire format and tuning](bud-transport.md)

## REA evidence

| Instruction range starts at RVA | Finding | REA evidence ID |
| --- | --- | --- |
| `0x3c94f` | Inner header validation | `ev_98208051afbec273ea8ac09bfdcbca2fc08243fa068bbc185df928a50422e044` |
| `0x3d58e` | Data writer and final flag | `ev_cfd2d1bf40db8b5c1791d86a6abd08b5abadae9c2ee87112900fc93e1b9318a0` |
| `0x3c670` | Feedback vector and length | `ev_eb351e3a10c5830c05d258c7f766c622c2aae8243790de2b30a9485cda8200f3` |
| `0x3beb0`, `0x3bf2d` | Plaintext cap and encrypted envelope | `ev_6a9abb5e5323e32fad0ff27c536b31a22a8cd8bc43aca5081386665cf4dbebba`, `ev_559bf2b8f71517874331b235b27130716b10a73ecef5ab4d89ae9c366c1fdf17` |
| `0x3d830` | Congestion comparison and table addressing | `ev_e25066e3e9f128b08abc93379afd297a77c2dafd94cf5f51911725d32b23a342` |
