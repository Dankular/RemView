# Remote keyboard and mouse input

## Scope

A viewer controls a Windows host's keyboard and mouse over an established [RemoteView session](bud-transport.md). The host injects input through the `remview-hid` virtual HID driver (UMDF 2 + VHF), never `SendInput`. Windows hosts and viewers only. Capability bit `CapabilityKeyboardMouse = 1<<4` must be offered by both sides in HELLO.

## Wire format

Two packet kinds, viewer to host only. Integers are big-endian.

| Kind | Payload | Delivery |
| --- | --- | --- |
| `0x07` KM state | 41 bytes | Latest state wins, no retry |
| `0x08` KM edge | 7 bytes | Reliable ordered, 250 ms lifetime |

KM state: `u32 number`, `u32 edge_watermark`, `u8 modifiers` (bit n = usage `0xE0+n`), `15-byte key bitmap` (usages `0x00–0x77`, bits for `0x00–0x03` must be zero), `u8 buttons` (bits 0–4 left, right, middle, back, forward), then `i32` cumulative `x`, `y`, `wheel`, `pan`. Wheel and pan use 120 units per notch.

KM edge: `u32 edge_no` (from 1, contiguous), `u8 kind` (0 key, 1 button), `u8 code` (HID usage, or button index), `u8 down`.

## Semantics

- Motion is carried as running totals. The host applies the difference from the last total it saw, so a lost or reordered state packet never loses movement.
- The viewer sends an initial neutral state (`number 1`) when the session becomes ready and before any edge.
- Held keys and buttons are reconciled from a state only when its `edge_watermark` equals the last edge the host applied. A state in flight cannot undo a tap whose edge has not arrived yet.
- The viewer repeats the latest state every 100 ms while idle, and at most every 8 ms while active.
- Release-all: on session close, on neutralize (loss of input liveness, edge older than the 250 ms lifetime), or when the host stops receiving state for 250 ms, the host releases every key and button.
- Wheel and pan remainders under one notch are carried by the host injector.

## Host injection

`kminput.Sink` maps events to `remview-hid` reports: mouse report ID 1 (buttons, `i16 dx`, `i16 dy`, `i8 wheel`, `i8 pan`) and keyboard report ID 2 (modifiers, 15-byte bitmap). Large motion is split across several reports. The injector runs elevated (the driver's device interface is restricted to SYSTEM and Administrators); see Host below.

## Viewer capture

`remview node connect --km` opens a small control window (`kminput.Capture`). Click it, or press the chord, to grab input; Ctrl+Alt+Shift+F12 releases it. While grabbed, mouse motion comes from Raw Input (relative, so acceleration is the host's) and keys from a low-level keyboard hook that swallows them locally, so Win keys and Alt+Tab reach the remote machine. Modifiers held when the grab starts (the chord) are never sent, so their release stays local. Releasing the grab sends key-up and button-up for everything held. The viewer keeps the true held state, so a dropped edge is corrected by the next state packet. Ctrl+Alt+Del and the secure desktop cannot be captured.

`--km-selftest` replaces capture with a scripted sequence (sweep, A and left shift held 3 s, click, scroll) for qualification.

## Host

`remview node host --km` waits for approved controllers, opens the driver, and applies events with `kminput.Sink`. It must run elevated in the signed-in user's session: the driver accepts only SYSTEM and Administrators, and desktop capture needs the interactive session, so a SYSTEM service cannot do both. `scripts/install-host-node.ps1` registers it as a highest-privilege logon task (verified: it registers with RunLevel Highest, `Start-ScheduledTask` launches the process, and removal is clean; the launched host then exited because no node file existed at the default path). `-NodeFile` points the task at a specific `node.json` via `cmd /c set REMVIEW_NODE=...`. Verified 2026-12-02 with a register, start, check and remove cycle: the task-launched elevated host appeared online in the hub's list, and the task was removed afterwards. A full session through the task, and behaviour across a real logon, were not exercised.

## Verified (2026-12-02, one PC, hub on sw01)

Enrolled by pairing code, listed online, paired through the hub, 266 video frames and 72 input events delivered. A real cursor moved, A and left shift stayed down for the 3 s hold, the left click registered, and everything was released at the end. Live capture was also verified: the real `remview-capture.exe` (NVENC HEVC 4:4:4 on the RTX 4060, 3440x1440) ran as the elevated host with input, delivered 113 access units through the hub to the viewer (`--width 3440 --height 1440` must match the monitor), and ffprobe decodes the output as hevc 3440x1440 yuv444p. The hub audit log on sw01 recorded each `viewer_connect`. Killing the viewer process mid-hold released the key on the host in 187 ms (spec: 250 ms).

## Safety

- Control requires an approved pair in the hub; the hub refuses everything else.
- Release-all on close, on the 250 ms input timeout, and when the viewer releases the grab.
- Host indicator and kill: when a controller attaches, the host beeps, prints `REMOTE CONTROL ACTIVE`, and registers Ctrl+Alt+Shift+F11, which releases all input and closes the session (verified: chord injected on the host ended a live session mid-hold).
- Audit: the hub logs enrollments, denied requests and viewer connects ([node registry](node-registry.md#audit-log)).
- Consent: `remview node host --consent` shows a topmost Yes/No dialog when a viewer attaches. Input is discarded (`kminput.Gate`) until Yes; No ends the session; a dialog left open when the session ends is dismissed as No. Verified live: Yes let the scripted input move the cursor (1200 to 1480), hold A and click; No produced no input and closed the session. Without `--consent`, approval is only the hub's controller list.
- Hub on tcp 443 (2026-12-04): from the development PC with no tunnel, listing and a full pairing through `https://195.154.119.136` delivered 180 of 180 HEVC access units (direct transport). This also exposed a bug, fixed in the same commit: the persisted session identity certificate lasts 24 h, so a node file older than a day failed with "a valid local identity is required". `connect` now renews an identity with under an hour left.
- Still unreachable from the development PC: UDP 3478 (no STUN reply), so relay sessions from this PC remain untested; they pass between nodes on sw01.
- Not verified: games that reject virtual HID devices, UAC and the secure desktop, absolute pointer, hosts other than the development PC.

## Driver signing

The driver is verified on a test machine with a self-signed catalog whose certificate is in LocalMachine Root and TrustedPublisher. Other machines need attestation signing.
