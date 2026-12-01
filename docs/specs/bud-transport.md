# BUD-inspired UDP transport specification

## Reference evidence and scope

Parsec’s engineering talk describes sequence numbers, typed packets, windows, ACKs, RTT estimation, keepalives, fast resend, timer-based resend, and selective reliability. The Windows `150-104a` DLL contains `bud_write_packet`, `bud_thread`, NAT, and encoder bitrate markers. This specification defines **RemoteView UDP v1**, its own packet format and tuning, based on those architectural principles. The Windows portable build exposes a seven-byte inner BUD header, a per-channel feedback vector and profile-indexed congestion thresholds. See the [Parsec binary reference](parsec-bud-reference.md) for offsets, values and evidence. [Parsec engineering talk](https://www.slideshare.net/slideshow/building-a-udp-protocol-for-cloud-gaming/73546584) · [Parsec stats](https://support.parsec.app/hc/en-us/articles/32381603663636-Stream-Overlay-Stats-and-Logging) · [Artifact evidence](README.md)

## Packet framing

One packet occupies one authenticated DTLS application record. Integers use network byte order. Signed values use two’s complement. Lengths count bytes. Every reserved field must be zero. The fixed header is 28 bytes. A 1,152-byte record permits at most 1,124 payload bytes. The current path may impose a smaller limit. [DTLS session](dtls-session.md)

| Offset | Type | Field | Meaning |
| --- | --- | --- | --- |
| 0 | `u16` | `magic` | `0x5256`, ASCII `RV` |
| 2 | `u8` | `version` | `1` |
| 3 | `u8` | `kind` | Payload kind from the table below |
| 4 | `u8` | `flags` | Bit 0 is `ACK_VALID`. Bits 1–7 reserved. |
| 5 | `u8` | `reserved` | Zero |
| 6 | `u16` | `payload_bytes` | Exact bytes following the header |
| 8 | `u32` | `packet_no` | Direction-local record number, starts at 1 and increments for each send, including retries |
| 12 | `u32` | `ack_largest` | Greatest valid peer packet number accepted so far |
| 16 | `u64` | `ack_mask` | Bit `i` acknowledges `ack_largest - 1 - i` for `i=0..63` |
| 24 | `u16` | `ack_delay_us` | Delay between receipt of `ack_largest` and sending the ACK, saturating at 65,535 |
| 26 | `u16` | `reserved` | Zero |

With `ACK_VALID` clear, all ACK fields must be zero. The largest acknowledged packet is implicit. Sample ACK-only packet `9` acknowledges `16`, `15`, and `13` with 250 µs delay.

```text
52 56 01 00 01 00 00 00 00 00 00 09 00 00 00 10
00 00 00 00 00 00 00 05 00 fa 00 00
```

| Kind | Payload | Direction | Delivery |
| --- | --- | --- | --- |
| `0x00` | ACK, empty | Both | No retry and no ACK elicitation |
| `0x01` | Control | Both | Reliable ordered logical message per direction |
| `0x02` | Video fragment | Host to viewer | Deadline-limited selective retry |
| `0x03` | Gamepad snapshot | Viewer to host | Latest state wins, no retry |
| `0x04` | Gamepad button edge | Viewer to host | Reliable ordered logical event |
| `0x05` | Opus audio | Host to viewer | Deadline-limited playback, no resend |
| `0x06` | Keepalive, empty | Both | ACK-eliciting probe, no retry |

All kinds except ACK elicit an ACK. Piggyback if an ordinary packet is ready. Otherwise send an ACK within 2 ms or after eight newly accepted ACK-eliciting packets, whichever happens sooner. Keepalive is sent after 500 ms of no outbound traffic. End the application session after five seconds with no valid inbound traffic, alongside the stricter ICE consent and security rules when applicable.

Reject bad sizes, reserved fields, invalid direction, unknown kinds, and ACKs for unsent packet numbers. Process validated ACK metadata even if local video pressure requires discarding a valid video payload. Bound receive history to the most recent 2,048 packet numbers. Discard duplicates and numbers older than the history. Negotiate a new association before packet, message, edge, or generation counters would exceed `0xffffff00`. Fresh DTLS associations restart all transport counters. ACK masks are selective, never cumulative.

## Control payloads

Control begins with `u32 message_no`, `u8 opcode`, then the opcode’s fields. Each direction starts control numbering at 1. Buffer up to 64 out-of-order control messages and apply a message once, in order. A packet with a gap outside that bounded reliable receive window is a protocol error. Retries keep `message_no` and obtain a new `packet_no`.

| Opcode | Body, in wire order | Rule |
| --- | --- | --- |
| `0x01 HELLO` | `u16 max_width`, `u16 max_height`, `u16 max_fps`, `u16 capabilities` | Each side sends this first. Capability bits 0, 1, and 2 mean hardware HEVC 4:4:4 video, gamepad, and Opus. Accept only capabilities authorized by pairing and advertised by both peers. Remaining bits are reserved. |
| `0x02 FORMAT` | `u32 generation`, `u16 width`, `u16 height`, `u32 fps_num`, `u32 fps_den`, `u8 codec`, `u8 chroma`, `u8 bits_per_component`, `u8 color` | Host chooses format within both peers’ capabilities. For v1, codec `1` is HEVC, chroma `3` is 4:4:4, precision is `8`, and color `1` is limited-range BT.709. Dimensions and rate terms are positive, and the rate must fit both HELLO limits. Generation begins at 1 and advances for each replacement. |
| `0x03 FORMAT_ACK` | `u32 generation`, `u8 status` | Viewer replies with `0` accepted or `1` unsupported. A transport ACK confirms receipt only. The host starts that generation after status `0` and sends an IDR with parameter sets. |
| `0x04 REQUEST_IDR` | `u32 generation` | Viewer detected a broken decode chain. Coalesce duplicate requests and issue at most one every 250 ms until recovery. |
| `0x05 CLOSE` | `u8 reason` | `0` normal, `1` timeout, `2` protocol error, `3` unavailable media. Disable input immediately. The sender may wait up to one measured RTT for delivery before releasing transport state. |

An unsupported format ends that video session. A new profile requires explicit renegotiation. Keep control message bytes small and send each complete control payload in one packet.

## Video and audio payloads

Video fragments start with this 28-byte prefix.

| Type | Field | Meaning |
| --- | --- | --- |
| `u32` | `generation` | Accepted format generation |
| `u32` | `frame_no` | Starts at 1 within each generation and increments once per encoded access unit |
| `u64` | `capture_us` | Host-monotonic microseconds since the start of this association |
| `u32` | `frame_bytes` | Full HEVC Annex B access unit size, from 1 byte to 4 MiB |
| `u32` | `offset` | Start of this fragment inside the access unit |
| `u8` | `frame_flags` | Bit 0 indicates an IDR. Bit 1 indicates VPS/SPS/PPS are present. |
| `u8`, `u16` | `reserved` | Zero |

The rest is fragment data, at most 1,096 bytes with the full record budget. Fragments for a frame use the same size, flags, and capture timestamp metadata. Require nonempty data within the declared access unit. Ignore identical repeated fragments and reject inconsistent overlaps. Keep at most three incomplete frames and 12 MiB of reassembly data per session. Expire partial frames after 50 ms from first receipt or sooner if a new generation arrives. Host pacing expires transmissions 50 ms after capture, including queued or retransmitted fragments. Timeouts use local clocks. The peer capture timestamp tracks media progress and does not assume clock synchronization.

Apply inter-frame dependencies in frame order. If an expired or malformed access unit leaves a decode gap, discard dependent units and request a fresh IDR. Present the newest completely decoded frame at the next display opportunity. Track unique presentations separately from repeats. [Hardware encoder](hardware-encoder.md)

Audio is optional. The Opus payload begins with a `u32` source sample counter at 48 kHz, starting at zero, followed by one complete 10 ms stereo Opus packet. The counter increments by 480 per packet, with modular arithmetic for this timestamp only. Use an initial 20 ms receiver jitter target and Opus loss concealment. Drop late audio. Audio shares the paced path and uses its own playout queue independent of video. [Opus](https://www.rfc-editor.org/rfc/rfc6716)

## Gamepad payloads

These messages carry normalized controller state. The [native USB controller design](native-usb-controllers.md) defines the separate capability needed for device-specific reports and feedback.

The first session supports one gamepad. A snapshot is 22 bytes in wire order.

```text
u32 snapshot_no, u32 edge_watermark, u16 buttons,
i16 left_x, i16 left_y, i16 right_x, i16 right_y,
u16 left_trigger, u16 right_trigger
```

A button edge is `u32 edge_no`, `u8 button`, `u8 down`, with `down` equal to `0` or `1`. Snapshot and edge sequences start at 1. `edge_watermark` is the most recent edge included in the snapshot, or `0` before the first edge. Button indices 0–14 are A, B, X, Y, left bumper, right bumper, Back, Start, Guide, left stick click, right stick click, D-pad up, down, left, and right. Bit 15 is reserved. Stick axes use the full signed range, with up and right positive and rest at zero. Unsigned triggers use `0` for rest and `65535` for full travel.

Send an initial neutral snapshot and continue periodic snapshots while input is enabled, at up to 125 Hz with at least one every 100 ms. Apply newer analog values immediately. Deliver edges in order and once, tracking a gap of up to 64 events. A snapshot’s button mask may reconcile state only when its watermark equals the last applied edge. An ahead-of-edge snapshot cannot erase a short press or release that is still in flight. A stale snapshot cannot restore old button state. Expiration of an undelivered reliable edge after 250 ms ends input for that session. Send a neutral report on loss of consent, disconnect, or after 250 ms without a fresh snapshot or edge. Begin a fresh authorized session before re-enabling suspended input.

## Selective delivery and congestion control

Track every send with its packet number, send time, payload identity, and deadline. Retries of reliable items keep their logical identity. Receipt of an ACK for any transmitted copy finishes that item. A receiver applies each logical control or button event at most once. Keep no more than 64 outstanding control messages and 64 edges per sender. The transport must expose local backpressure when a reliable window fills.

- Estimate RTT from ACK timing and subtract at most 2 ms of authenticated peer ACK delay. Initialize from the first sample, then use `SRTT = 7/8 * SRTT + 1/8 * sample` and `RTTVAR = 3/4 * RTTVAR + 1/4 * abs(oldSRTT - sample)`. Before a sample use 50 ms `SRTT` and 25 ms `RTTVAR`.
- A missing packet becomes eligible for fast retry after three newer packet numbers are acknowledged and a new attempt can still meet the logical deadline. Timer retry starts at `max(20 ms, SRTT + 4 * RTTVAR)`, with exponential backoff up to 500 ms. Reliable control expires after 2 seconds. A video fragment gets at most one retry, only if its remaining lifetime exceeds `SRTT / 2 + 2 ms` and the pacer has capacity. Skip expired video and recover references with an IDR when needed.
- Account for UDP payload bytes including DTLS and applicable relay framing. Pace aggregate traffic per direction, including retries. Reserve send order for control and input, then audio, then video. Accumulate up to four milliseconds of pacing credit, bounded between two and eight datagrams. Cap in-flight data at one estimated bandwidth-delay product, with an eight-datagram minimum to accommodate the ACK batch on short-RTT paths. A timed-out send leaves the in-flight estimate when marked lost. ACK-only traffic remains rate-limited by the ACK rules.
- Begin the video sender at 12 Mbps or the configured cap, whichever is lower. Evaluate once per 100 ms or one `SRTT`, whichever is longer. Pool sparse packet observations for up to one second. Evaluate the 2% loss threshold after at least 50 sent packets or two declared losses. Treat loss meeting that threshold or two consecutive windows with RTT over the recent 10-second minimum by 10 ms as congestion. Multiplicatively reduce the target to 80%. When sending was limited by the flight window or pacing credit and fresh ACKs arrived during a clean evaluation interval, increase by the greater of 5% or 0.25 Mbps, capped by peer and host policy. Skip increases during a feedback stall or an interval with a silence-triggered reduction. With data in flight and no new valid ACK for the greater of 20 ms or two `SRTT`, halve the target on each such interval and suspend video after five seconds of silence. Continue bounded recovery and control traffic. As bandwidth falls below the media profile’s usable range, lower cadence or renegotiate explicitly. This policy is a starting point for measured fairness and latency, not a measured Parsec algorithm. [UDP congestion guidance](https://www.rfc-editor.org/rfc/rfc8085)

Feed the resulting target to the encoder and reserve headroom for audio, control, and headers. Drop expired work at the pacer and bound all send queues by age and size. Record RTT, fast and timer retries, frame expirations, queue depth, bitrate target, actual send rate, and input delivery latency by direction.

## Acceptance evidence

- Decode the sample packet byte-for-byte, then test truncated headers, illegal lengths and masks, ACKs for future packets, duplication, and packet number limits. Verify that message and edge IDs remain stable across retries and delivery is idempotent.
- Replay loss, jitter, bursts, and reordering at controlled levels. Verify that short taps survive recoverable loss, old snapshots cannot reverse a release, and controller state returns to neutral after a failed link.
- Measure bitrate reduction, queue delay, and recovery on an emulated bottleneck shared with another flow. Verify intentional frame expiry, bounded memory, and IDR recovery after video loss.
- On the same hardware and link as the Parsec comparison, correlate stage timestamps with authorized UDP captures. Compare peer establishment, packet cadence and overhead, video presentation, control latency, and loss recovery. Packet captures can corroborate encrypted timing and sizes. Application packet semantics are verified against endpoint logs or a controlled RemoteView plaintext test fixture.
